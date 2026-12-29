package lanhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/passport"
)

// readFrame reads frames from ws until one of type want arrives. It fails the
// test rather than hang when none does.
func readFrame(t *testing.T, ws *WSConn, want string) map[string]any {
	t.Helper()
	type frame struct {
		m   map[string]any
		err error
	}
	deadline := time.After(4 * time.Second)
	for {
		ch := make(chan frame, 1)
		go func() {
			raw, err := ws.ReadMessage()
			var m map[string]any
			if err == nil {
				_ = json.Unmarshal(raw, &m)
			}
			ch <- frame{m, err}
		}()
		select {
		case f := <-ch:
			if f.err != nil {
				t.Fatalf("waiting for a %q frame: %v", want, f.err)
			}
			if f.m["type"] == want {
				return f.m
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a %q frame", want)
		}
	}
}

func num(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func opSeqs(v any) []int64 {
	list, _ := v.([]any)
	out := make([]int64, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, num(m["seq"]))
		}
	}
	return out
}

func mustOp(seq int64) Op {
	return Op{Seq: seq, OpID: "op-" + strconv.FormatInt(seq, 10), Kind: "shape.add", Payload: json.RawMessage(`{"n":` + strconv.FormatInt(seq, 10) + `}`)}
}

func TestJSONLStoreSurvivesRestartTornTailAndCheckpoint(t *testing.T) {
	dir := t.TempDir()
	open := func() *JSONLStore {
		t.Helper()
		s, err := OpenJSONLStore(dir, JSONLOptions{})
		if err != nil {
			t.Fatalf("OpenJSONLStore: %v", err)
		}
		return s
	}
	s := open()
	if cp, ops, err := s.Load(); err != nil || cp.Seq != 0 || len(ops) != 0 {
		t.Fatalf("a new store is empty: %v %+v %+v", err, cp, ops)
	}
	for i := int64(1); i <= 5; i++ {
		if err := s.Append(mustOp(i)); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	_ = s.Close()
	if err := s.Append(mustOp(6)); err == nil {
		t.Fatalf("a closed store must refuse ops")
	}

	logPath := filepath.Join(dir, jsonlLogFile)
	before, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	// A crash in the middle of a write leaves half a line.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"seq":6,"op_id":"op-6","kind":"shape.a`)
	_ = f.Close()

	s = open()
	_, ops, err := s.Load()
	if err != nil || len(ops) != 5 || ops[4].Seq != 5 || string(ops[2].Payload) != `{"n":3}` {
		t.Fatalf("the complete ops must survive a torn tail: %v %+v", err, ops)
	}
	if after, _ := os.Stat(logPath); after.Size() != before.Size() {
		t.Fatalf("the torn tail was not cut off: %d != %d", after.Size(), before.Size())
	}
	// The next op lands on a clean line.
	if err := s.Append(mustOp(6)); err != nil {
		t.Fatalf("Append after a torn tail: %v", err)
	}

	if err := s.SaveCheckpoint(Checkpoint{Seq: 4, State: json.RawMessage(`{"shapes":4}`), RecentOps: []OpRef{{OpID: "op-1", Seq: 1}}}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	if err := s.Append(mustOp(7)); err != nil {
		t.Fatalf("Append after a checkpoint: %v", err)
	}
	_ = s.Close()
	s = open()
	cp, ops, err := s.Load()
	if err != nil || cp.Seq != 4 || string(cp.State) != `{"shapes":4}` || len(cp.RecentOps) != 1 {
		t.Fatalf("the checkpoint must be stored: %v %+v", err, cp)
	}
	if len(ops) != 3 || ops[0].Seq != 5 || ops[2].Seq != 7 {
		t.Fatalf("only the ops after the checkpoint remain: %+v", ops)
	}
	raw, _ := os.ReadFile(logPath)
	if strings.Contains(string(raw), `"op-3"`) {
		t.Fatalf("the checkpoint must cut the ops it covers from the log: %s", raw)
	}
	_ = s.Close()

	// Damage in the middle is an error, never a silent loss.
	if err := os.WriteFile(logPath, []byte("not json\n"+`{"seq":5,"op_id":"x","kind":"k","t":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = open()
	if _, _, err := s.Load(); err == nil {
		t.Fatalf("a damaged log must not load")
	}
	_ = s.Close()
}

type durableRig struct {
	t   *testing.T
	dir string
	hub *Hub
	rm  *Room
	srv *httptest.Server

	mu      sync.Mutex
	applied []int64
}

func (d *durableRig) appliedSeqs() []int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]int64(nil), d.applied...)
}

// start opens the room of dir on a new hub. The test server lets a client
// pick its role with ?as=, the way a host that vouches for it would.
func (d *durableRig) start(spec RoomSpec) {
	d.t.Helper()
	store, err := OpenJSONLStore(d.dir, JSONLOptions{NoSync: true})
	if err != nil {
		d.t.Fatalf("OpenJSONLStore: %v", err)
	}
	spec.RoomID, spec.Kind, spec.Durable = "durable-room", "collab", store
	spec.ValidateOp = func(_ Participant, op Op) error {
		if op.Kind == "bad" {
			return errors.New("this kind of op is not known here")
		}
		return nil
	}
	spec.OnOp = func(_ Participant, op Op) map[string]any {
		d.mu.Lock()
		d.applied = append(d.applied, op.Seq)
		d.mu.Unlock()
		return map[string]any{"applied": op.Seq}
	}
	d.hub = NewHub()
	if d.rm, err = d.hub.CreateRoom(spec, false); err != nil {
		d.t.Fatalf("CreateRoom: %v", err)
	}
	rm := d.rm
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rm.ServeWS(w, r, r.URL.Query().Get("as"))
	}))
}

func (d *durableRig) stop() {
	d.srv.Close()
	_ = d.hub.Close()
}

func (d *durableRig) dial(query string) *WSConn {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, err := DialWS(ctx, "ws"+strings.TrimPrefix(d.srv.URL, "http")+"/?"+query, nil)
	if err != nil {
		d.t.Fatalf("DialWS(%s): %v", query, err)
	}
	return ws
}

func TestDurableRoomSeqIdempotencyReplayAndRestart(t *testing.T) {
	d := &durableRig{t: t, dir: t.TempDir()}
	d.start(RoomSpec{})

	ws := d.dial("as=editor&peer_id=e1&name=Ed")
	hello := readFrame(t, ws, "hello")
	if hello["durable"] != true || num(hello["op_seq"]) != 0 {
		t.Fatalf("the hello of a durable room must say so: %+v", hello)
	}
	if rep := readFrame(t, ws, "op_replay"); len(opSeqs(rep["ops"])) != 0 || num(rep["head_seq"]) != 0 || rep["more"] != false {
		t.Fatalf("an empty room replays nothing: %+v", rep)
	}

	send := func(reqID, opID, kind string) map[string]any {
		t.Helper()
		if err := ws.SendReliable(map[string]any{"type": "op", "req_id": reqID, "op": map[string]any{
			"op_id": opID, "kind": kind, "target_id": "shape-1", "payload": map[string]any{"x": 1},
			// What a client claims about itself or the order is ignored.
			"seq": 999, "actor_id": "somebody-else", "actor_name": "Mallory",
		}}); err != nil {
			t.Fatalf("send op: %v", err)
		}
		for {
			if ack := readFrame(t, ws, "op_ack"); ack["req_id"] == reqID {
				return ack
			}
		}
	}

	ack := send("r1", "a1", "shape.add")
	if num(ack["seq"]) != 1 || ack["duplicate"] != false || ack["error"] != nil {
		t.Fatalf("the first op gets seq 1: %+v", ack)
	}
	if reply, _ := ack["reply"].(map[string]any); num(reply["applied"]) != 1 {
		t.Fatalf("the ack carries the host's reply: %+v", ack)
	}
	// Sent again (a retry after a lost ack): same seq, applied once.
	ack = send("r2", "a1", "shape.add")
	if num(ack["seq"]) != 1 || ack["duplicate"] != true {
		t.Fatalf("a repeated op_id must answer with its first seq: %+v", ack)
	}
	// A refused op uses no sequence number.
	if ack = send("r3", "a2", "bad"); ack["error"] == nil || ack["seq"] != nil {
		t.Fatalf("a refused op must be an error: %+v", ack)
	}
	if ack = send("r4", "a2", "shape.move"); num(ack["seq"]) != 2 || ack["duplicate"] != false {
		t.Fatalf("the op after a refused one gets the next seq, and a refused op_id is free again: %+v", ack)
	}
	if got := d.appliedSeqs(); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("the host must have applied ops 1 and 2 once each: %v", got)
	}

	// Many writers at once: every op gets its own seq, and the host sees
	// them in that order.
	const writers, each = 8, 25
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if _, err := d.rm.SubmitOp(Participant{ID: "host", Name: "Host"}, Op{OpID: fmt.Sprintf("w%d-%d", w, i), Kind: "shape.add"}); err != nil {
					t.Errorf("SubmitOp: %v", err)
				}
			}
		}(w)
	}
	wg.Wait()
	head := int64(2 + writers*each)
	if d.rm.OpSeq() != head {
		t.Fatalf("OpSeq = %d, want %d", d.rm.OpSeq(), head)
	}
	for i, seq := range d.appliedSeqs() {
		if seq != int64(i+1) {
			t.Fatalf("the host applied op %d at position %d: the order is broken", seq, i+1)
		}
	}

	// A peer that has everything up to 1 is replayed the rest, in chunks.
	late := d.dial("as=viewer&peer_id=v1&since_seq=1")
	readFrame(t, late, "hello")
	var got []int64
	for {
		rep := readFrame(t, late, "op_replay")
		if rep["reset"] == true {
			t.Fatalf("a peer inside the log must not be reset: %+v", rep)
		}
		got = append(got, opSeqs(rep["ops"])...)
		if rep["more"] != true {
			break
		}
	}
	if int64(len(got)) != head-1 || got[0] != 2 || got[len(got)-1] != head {
		t.Fatalf("replay after 1 must be 2..%d, got %d ops (%v..)", head, len(got), got[:min(3, len(got))])
	}
	for i := 1; i < len(got); i++ {
		if got[i] != got[i-1]+1 {
			t.Fatalf("the replay has a hole after %d", got[i-1])
		}
	}
	// It then follows live ops, and a later catch-up asks only for the gap.
	if _, err := d.rm.SubmitOp(Participant{ID: "host"}, Op{OpID: "live-1", Kind: "shape.add"}); err != nil {
		t.Fatal(err)
	}
	if live := readFrame(t, late, "op"); num(live["op"].(map[string]any)["seq"]) != head+1 {
		t.Fatalf("a live op must follow the replay: %+v", live)
	}
	_ = late.SendReliable(map[string]any{"type": "op_sync", "since_seq": head})
	if rep := readFrame(t, late, "op_replay"); fmt.Sprint(opSeqs(rep["ops"])) != fmt.Sprint([]int64{head + 1}) {
		t.Fatalf("op_sync after %d must give op %d: %+v", head, head+1, rep)
	}
	// The viewer reads the log and writes nothing to it.
	_ = late.SendReliable(map[string]any{"type": "op", "req_id": "v", "op": map[string]any{"op_id": "viewer-op", "kind": "shape.add"}})
	if ack := readFrame(t, late, "op_ack"); ack["error"] == nil {
		t.Fatalf("a viewer's op must be refused: %+v", ack)
	}
	if d.rm.OpSeq() != head+1 {
		t.Fatalf("a refused op changed the log")
	}
	_ = late.Close()
	_ = ws.Close()
	head++

	// Restart: the log is still there, and so is what it knows about op_ids.
	d.stop()
	d.applied = nil
	d.start(RoomSpec{})
	defer func() { d.stop() }()
	if d.rm.OpSeq() != head {
		t.Fatalf("after a restart OpSeq = %d, want %d", d.rm.OpSeq(), head)
	}
	if res, err := d.rm.SubmitOp(Participant{ID: "host"}, Op{OpID: "a1", Kind: "shape.add"}); err != nil || !res.Duplicate || res.Seq != 1 {
		t.Fatalf("an op_id from before the restart is still known: %v %+v", err, res)
	}
	if _, ops, h, reset := d.rm.OpsSince(0); reset || h != head || int64(len(ops)) != head {
		t.Fatalf("OpsSince(0) after a restart: %d ops, head %d, reset %v", len(ops), h, reset)
	}

	// A checkpoint replaces the ops it covers.
	if err := d.rm.SaveCheckpoint(json.RawMessage(`{"shapes":"all"}`), head+1); err == nil {
		t.Fatalf("a checkpoint beyond the last op must be refused")
	}
	if err := d.rm.SaveCheckpoint(json.RawMessage(`{"shapes":"all"}`), head); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	res, err := d.rm.SubmitOp(Participant{ID: "host"}, Op{OpID: "after-ckpt", Kind: "shape.add"})
	if err != nil || res.Seq != head+1 {
		t.Fatalf("an op after the checkpoint: %v %+v", err, res)
	}
	fresh := d.dial("as=editor&peer_id=e2&since_seq=3")
	readFrame(t, fresh, "hello")
	rep := readFrame(t, fresh, "op_replay")
	cp, _ := rep["checkpoint"].(map[string]any)
	if rep["reset"] != true || num(cp["seq"]) != head || fmt.Sprint(opSeqs(rep["ops"])) != fmt.Sprint([]int64{head + 1}) {
		t.Fatalf("a peer older than the checkpoint starts from it: %+v", rep)
	}
	_ = fresh.Close()

	// And once more through a restart: checkpoint, ops after it, and op_ids.
	d.stop()
	d.start(RoomSpec{})
	if d.rm.OpSeq() != head+1 {
		t.Fatalf("after the second restart OpSeq = %d, want %d", d.rm.OpSeq(), head+1)
	}
	if res, err := d.rm.SubmitOp(Participant{ID: "host"}, Op{OpID: "live-1", Kind: "shape.add"}); err != nil || !res.Duplicate {
		t.Fatalf("an op_id the checkpoint covers is still known: %v %+v", err, res)
	}
	if cp, ops, _, reset := d.rm.OpsSince(0); !reset || cp.Seq != head || len(ops) != 1 || string(cp.State) != `{"shapes":"all"}` {
		t.Fatalf("OpsSince(0) after a checkpoint: %+v %+v %v", cp, ops, reset)
	}
}

func TestDurableRoomChecksOpsAndTakesItsOwnCheckpoints(t *testing.T) {
	d := &durableRig{t: t, dir: t.TempDir()}
	snaps := 0
	d.start(RoomSpec{CheckpointEvery: 3, Snapshot: func() (json.RawMessage, error) {
		snaps++
		return json.RawMessage(`{"snap":` + strconv.Itoa(snaps) + `}`), nil
	}})
	defer d.stop()
	host := Participant{ID: "host"}
	for name, op := range map[string]Op{
		"no kind":     {OpID: "x"},
		"bad payload": {Kind: "k", Payload: json.RawMessage(`{not json`)},
		"long kind":   {Kind: strings.Repeat("k", opMaxKindLen+1)},
	} {
		if _, err := d.rm.SubmitOp(host, op); err == nil {
			t.Fatalf("%s: SubmitOp must refuse %+v", name, op)
		}
	}
	for i := 0; i < 7; i++ {
		// No op_id: the room makes one, and every op is its own.
		if res, err := d.rm.SubmitOp(host, Op{Kind: "k"}); err != nil || res.Seq != int64(i+1) || res.OpID == "" {
			t.Fatalf("SubmitOp %d: %v %+v", i, err, res)
		}
	}
	cp, ops, head, _ := d.rm.OpsSince(0)
	if snaps != 2 || cp.Seq != 6 || head != 7 || len(ops) != 1 || string(cp.State) != `{"snap":2}` {
		t.Fatalf("a checkpoint every 3 ops: snaps=%d cp=%+v head=%d ops=%d", snaps, cp, head, len(ops))
	}

	// A room without a store has no op API and ignores the op frames.
	hub := NewHub()
	defer hub.Close()
	plain, err := hub.CreateRoom(RoomSpec{RoomID: "plain", Kind: "collab"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.SubmitOp(host, Op{Kind: "k"}); !errors.Is(err, ErrNotDurable) {
		t.Fatalf("an ephemeral room: want ErrNotDurable, got %v", err)
	}
	if plain.Durable() || plain.SaveCheckpoint(nil, 0) == nil {
		t.Fatalf("an ephemeral room must not claim to be durable")
	}
}

func TestRolesViewerReadOnlyAndCommenterAllowlist(t *testing.T) {
	for _, enforce := range []bool{false, true} {
		hub := NewHub()
		rm, err := hub.CreateRoom(RoomSpec{RoomID: "roles", Kind: "collab", EnforceCommenterAllowlist: enforce}, false)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rm.ServeWS(w, r, r.URL.Query().Get("as"))
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		dial := func(role string) *WSConn {
			ws, err := DialWS(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/?as="+role+"&peer_id="+role, nil)
			if err != nil {
				t.Fatalf("dial %s: %v", role, err)
			}
			readFrame(t, ws, "hello")
			return ws
		}
		// call sends an event and reports whether the room took it.
		call := func(ws *WSConn, kind string) bool {
			reqID := "q-" + kind + "-" + randomHex(3)
			_ = ws.SendReliable(map[string]any{"type": "event", "req_id": reqID, "event": map[string]any{"kind": kind}})
			for {
				ack := readFrame(t, ws, "event_ack")
				if ack["req_id"] != reqID {
					continue
				}
				reply, _ := ack["reply"].(map[string]any)
				return reply["error"] == nil && num(ack["seq"]) > 0
			}
		}
		viewer, commenter, editor := dial("viewer"), dial("commenter"), dial("editor")

		if call(viewer, "shape.move") || call(viewer, "comment") {
			t.Fatalf("enforce=%v: a viewer changed the room", enforce)
		}
		if !call(editor, "shape.move") || !call(editor, "comment") {
			t.Fatalf("enforce=%v: an editor was refused", enforce)
		}
		if !call(commenter, "comment") || !call(commenter, "comment.resolve") {
			t.Fatalf("enforce=%v: a commenter could not comment", enforce)
		}
		if got := call(commenter, "shape.move"); got == enforce {
			t.Fatalf("enforce=%v: a commenter moving a shape: allowed=%v", enforce, got)
		}
		// Entity states and agent activity of a viewer go nowhere.
		before := len(rm.Peers())
		_ = viewer.SendReliable(map[string]any{"type": "agent_act", "activity": map[string]any{"summary": "viewer was here", "phase": "act"}})
		_ = editor.SendReliable(map[string]any{"type": "agent_act", "activity": map[string]any{"summary": "editor was here", "phase": "act"}})
		act := readFrame(t, commenter, "agent_act")
		if a, _ := act["activity"].(map[string]any); a["summary"] != "editor was here" {
			t.Fatalf("enforce=%v: a viewer's agent activity was broadcast: %+v", enforce, act)
		}
		if len(rm.Peers()) != before {
			t.Fatalf("enforce=%v: a refused message dropped a peer", enforce)
		}
		cancel()
		srv.Close()
		_ = hub.Close()
	}
}

func TestShareTokenStaysOutOfDiscoveryAndHello(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	closed, err := hub.CreateRoom(RoomSpec{RoomID: "closed-room", ModuleID: "m", Kind: "collab"}, false)
	if err != nil {
		t.Fatal(err)
	}
	open, err := hub.CreateRoom(RoomSpec{RoomID: "open-room", ModuleID: "m", Kind: "game", OpenJoin: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	port, err := hub.EnsureLANListener()
	if err != nil {
		t.Fatalf("EnsureLANListener: %v", err)
	}
	closedTok, openTok := closed.ShareToken(), open.ShareToken()

	// In-process callers still get the invite URL.
	if sum := closed.Summary(); !strings.Contains(sum.InviteURL, closedTok) {
		t.Fatalf("Summary must keep the invite URL: %+v", sum)
	}
	ann := closed.AnnounceSummary()
	if strings.Contains(ann.WSURL+ann.InviteURL, closedTok) || strings.Contains(ann.WSURL+ann.InviteURL, "token=") {
		t.Fatalf("AnnounceSummary leaks the token: %+v", ann)
	}
	if ann.HostAddr == "" || !strings.Contains(ann.WSURL, "/rooms/closed-room/ws") {
		t.Fatalf("discovery must still say where the room is: %+v", ann)
	}
	if !strings.Contains(open.AnnounceSummary().WSURL, openTok) {
		t.Fatalf("an OpenJoin room announces its token")
	}

	// What the UDP responder answers to anybody on the subnet.
	hub.mu.RLock()
	udpPort := hub.udpPort
	hub.mu.RUnlock()
	if udpPort > 0 {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.WriteToUDP([]byte(beaconDiscoverMagic), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: udpPort}); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		seen := map[string]bool{}
		buf := make([]byte, 8192)
		for len(seen) < 2 {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				t.Fatalf("no UDP discovery reply (%d of 2 rooms): %v", len(seen), err)
			}
			line := string(buf[:n])
			if strings.Contains(line, closedTok) {
				t.Fatalf("the UDP reply leaks a share token: %s", line)
			}
			var sum RoomSummary
			if json.Unmarshal([]byte(strings.TrimPrefix(line, beaconAnnouncePrefix)), &sum) != nil {
				t.Fatalf("unreadable UDP reply: %s", line)
			}
			if sum.RoomID == "open-room" && !strings.Contains(sum.WSURL, openTok) {
				t.Fatalf("an OpenJoin room's reply carries its token: %s", line)
			}
			seen[sum.RoomID] = true
		}
	}

	// The hello frame: a peer that was let in learns no token to come back with.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	wsURL := "ws://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/rooms/closed-room/ws?token=" + url.QueryEscape(closedTok)
	ws, err := DialWS(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer ws.Close()
	raw, err := ws.ReadMessage()
	if err != nil || !strings.Contains(string(raw), `"hello"`) {
		t.Fatalf("hello: %v %s", err, raw)
	}
	if strings.Contains(string(raw), closedTok) || strings.Contains(string(raw), "token=") {
		t.Fatalf("the hello frame leaks the share token: %s", raw)
	}
	if !strings.Contains(string(raw), `"room_id":"closed-room"`) {
		t.Fatalf("the hello frame must still describe the room: %s", raw)
	}
}

func TestDialWSOverPinnedTLSOnTheSamePort(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	rm, err := hub.CreateRoom(RoomSpec{RoomID: "tls-room", Kind: "collab"}, false)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, fp, err := passport.LoadOrCreateTLSCert(filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"), "test")
	if err != nil {
		t.Fatalf("certificate: %v", err)
	}
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: hub.Handler()}
	go func() { _ = srv.Serve(passport.WrapTLSListener(raw, cert)) }()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	path := raw.Addr().String() + "/rooms/tls-room/ws?token=" + url.QueryEscape(rm.ShareToken())

	secure, err := DialWSWithTLS(ctx, "wss://"+path+"&peer_id=tls", passport.PinnedTLSConfig(fp))
	if err != nil {
		t.Fatalf("DialWSWithTLS with the right pin: %v", err)
	}
	defer secure.Close()
	readFrame(t, secure, "hello")

	plain, err := DialWS(ctx, "ws://"+path+"&peer_id=plain", nil)
	if err != nil {
		t.Fatalf("plain ws on the same port: %v", err)
	}
	defer plain.Close()
	readFrame(t, plain, "hello")

	// The two are in one room: an event of one reaches the other.
	_ = plain.SendReliable(map[string]any{"type": "event", "event": map[string]any{"kind": "ping", "text": "over tls"}})
	if ev := readFrame(t, secure, "event"); ev["event"].(map[string]any)["text"] != "over tls" {
		t.Fatalf("unexpected event: %+v", ev)
	}

	wrong := "sha256:" + strings.Repeat("0", 64)
	if c, err := DialWSWithTLS(ctx, "wss://"+path, passport.PinnedTLSConfig(wrong)); err == nil {
		c.Close()
		t.Fatalf("a wrong pin must refuse the server")
	}
	if c, err := DialWS(ctx, "wss://"+path, nil); err == nil {
		c.Close()
		t.Fatalf("a self-signed server must not pass DialWS without a pin")
	}
	if _, err := DialWS(ctx, "ftp://"+path, nil); err == nil {
		t.Fatalf("an ftp url is not a websocket")
	}
}
