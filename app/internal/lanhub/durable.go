package lanhub

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The durable room kernel.
//
// A Room is ephemeral by default: cursors, entity ticks and the last 64
// events live in memory and die with the room. A room with RoomSpec.Durable
// also keeps an operation log:
//
//   - every op gets the next sequence number, under one lock, in the order
//     it is written to the store and handed to the host (RoomSpec.OnOp);
//   - an op_id makes an op idempotent: sending it again answers with the
//     sequence number it already has and changes nothing;
//   - a peer that joins with ?since_seq=N, or asks with {"type":"op_sync"},
//     is replayed everything after N, from the checkpoint when N is older;
//   - a checkpoint is the host's state at a sequence number; saving one drops
//     the ops it covers from the log.
//
// The log has its own lock (Room.opMu). Cursors, entity states and game ticks
// never take it, so a slow disk delays ops and nothing else.
//
// Wire, peer to room:
//
//	{"type":"op","req_id":"r1","op":{"op_id":"..","kind":"..","target_id":"..","payload":{..}}}
//	{"type":"op_sync","since_seq":41}
//
// Room to peers:
//
//	{"type":"op_ack","req_id":"r1","op_id":"..","seq":42,"duplicate":false,"reply":{..}}
//	{"type":"op_ack","req_id":"r1","op_id":"..","error":".."}
//	{"type":"op","op":{"seq":42,..}}                       to every peer, the sender included
//	{"type":"op_replay","since_seq":41,"head_seq":57,"ops":[..],"more":false}
//	{"type":"op_replay","reset":true,"checkpoint":{..},..}  the peer's state is too old, or unknown here
//
// A peer applies an op only when its seq is the one after the last it
// applied; one further ahead means a gap, to be closed with op_sync.

const (
	opReplayChunk     = 200
	opReplayMaxChunks = 64
	opIDMemory        = 4096
	opMaxKindLen      = 64
	opMaxIDLen        = 128
	opMaxPayloadBytes = 512 << 10
	jsonlMaxLineBytes = 8 << 20
)

// ErrNotDurable is returned by the op API of a room that has no DurableStore.
var ErrNotDurable = errors.New("lanhub: this room keeps no operation log")

// Op is one durable operation of a room.
type Op struct {
	Seq          int64           `json:"seq"`
	OpID         string          `json:"op_id"`
	Kind         string          `json:"kind"`
	Scene        string          `json:"scene,omitempty"`
	TargetID     string          `json:"target_id,omitempty"`
	ActorID      string          `json:"actor_id,omitempty"`
	ActorName    string          `json:"actor_name,omitempty"`
	ActorKind    string          `json:"actor_kind,omitempty"` // "human" | "agent"
	ServerTimeMs int64           `json:"t"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

// OpRef names an op that a checkpoint covers, so that sending it again after
// the log was cut is still recognised.
type OpRef struct {
	OpID string `json:"op_id"`
	Seq  int64  `json:"seq"`
}

// Checkpoint is the host's state after the op Seq. Seq 0 with no state is
// "no checkpoint".
type Checkpoint struct {
	Seq       int64           `json:"seq"`
	SavedAtMs int64           `json:"saved_at_ms,omitempty"`
	State     json.RawMessage `json:"state,omitempty"`
	RecentOps []OpRef         `json:"recent_ops,omitempty"`
}

// OpResult is what became of a submitted op.
type OpResult struct {
	OpID      string
	Seq       int64
	Duplicate bool // the op_id was seen before; Seq is the one it got then
	Reply     map[string]any
}

// DurableStore keeps a room's checkpoint and the ops after it. A Room calls
// it from one goroutine at a time.
type DurableStore interface {
	// Load returns the checkpoint (zero when there is none) and the ops after
	// it, in sequence order.
	Load() (Checkpoint, []Op, error)
	// Append writes one op. When it returns nil the op survives a restart.
	Append(op Op) error
	// SaveCheckpoint stores cp and may drop the ops up to cp.Seq.
	SaveCheckpoint(cp Checkpoint) error
	Close() error
}

// ---------- JSONL store ----------

const (
	jsonlLogFile        = "oplog.jsonl"
	jsonlCheckpointFile = "checkpoint.json"
)

// JSONLOptions configures a JSONLStore.
type JSONLOptions struct {
	// NoSync skips the fsync after each op. An op then survives a crash of
	// the process, not a loss of power.
	NoSync bool
}

// JSONLStore is a DurableStore in a directory of its own: checkpoint.json
// and oplog.jsonl, one op per line. It uses the standard library only.
type JSONLStore struct {
	dir  string
	opts JSONLOptions

	mu     sync.Mutex
	f      *os.File
	closed bool
}

var _ DurableStore = (*JSONLStore)(nil)

// OpenJSONLStore opens (creating it when needed) the store in dir.
func OpenJSONLStore(dir string, opts JSONLOptions) (*JSONLStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("lanhub: a directory is required for a durable room")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &JSONLStore{dir: dir, opts: opts}
	if err := s.openLogLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *JSONLStore) logPath() string { return filepath.Join(s.dir, jsonlLogFile) }

func (s *JSONLStore) openLogLocked() error {
	f, err := os.OpenFile(s.logPath(), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	s.f = f
	return nil
}

// writeFileAtomic writes data through a temporary file of the same directory.
func writeFileAtomic(path string, data []byte, fsync bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if fsync {
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			_ = os.Remove(name)
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func (s *JSONLStore) readCheckpoint() (Checkpoint, error) {
	var cp Checkpoint
	raw, err := os.ReadFile(filepath.Join(s.dir, jsonlCheckpointFile))
	if errors.Is(err, os.ErrNotExist) {
		return cp, nil
	}
	if err != nil {
		return cp, err
	}
	if err := json.Unmarshal(raw, &cp); err != nil {
		return Checkpoint{}, fmt.Errorf("lanhub: %s is not readable: %w", jsonlCheckpointFile, err)
	}
	return cp, nil
}

// readLog returns the ops of the log after afterSeq. A last line that was cut
// short by a crash is removed from the file; anything else that does not
// parse is an error, never silently dropped.
func (s *JSONLStore) readLog(afterSeq int64) ([]Op, error) {
	if _, err := s.f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	br := bufio.NewReaderSize(s.f, 64<<10)
	var ops []Op
	var good int64 // the offset after the last complete line
	last := afterSeq
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > jsonlMaxLineBytes {
			return nil, fmt.Errorf("lanhub: %s has a line over %d bytes at offset %d", jsonlLogFile, jsonlMaxLineBytes, good)
		}
		complete := err == nil
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var op Op
			perr := json.Unmarshal(line, &op)
			switch {
			case perr != nil || op.Seq <= 0:
				if complete {
					if _, peekErr := br.Peek(1); peekErr == nil {
						return nil, fmt.Errorf("lanhub: %s is damaged at offset %d", jsonlLogFile, good)
					}
				}
				// The tail of an interrupted write: cut it off.
				if terr := s.f.Truncate(good); terr != nil {
					return nil, terr
				}
				return ops, nil
			case !complete:
				// Parsed, yet with no newline: the write was not finished.
				if terr := s.f.Truncate(good); terr != nil {
					return nil, terr
				}
				return ops, nil
			case op.Seq <= afterSeq:
				// Covered by the checkpoint; the log was not cut yet.
			case op.Seq != last+1 && len(ops) > 0:
				return nil, fmt.Errorf("lanhub: %s jumps from op %d to op %d", jsonlLogFile, last, op.Seq)
			default:
				ops = append(ops, op)
				last = op.Seq
			}
		}
		if !complete {
			return ops, nil
		}
		good += int64(len(line))
	}
}

func (s *JSONLStore) Load() (Checkpoint, []Op, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Checkpoint{}, nil, os.ErrClosed
	}
	cp, err := s.readCheckpoint()
	if err != nil {
		return Checkpoint{}, nil, err
	}
	ops, err := s.readLog(cp.Seq)
	if err != nil {
		return Checkpoint{}, nil, err
	}
	return cp, ops, nil
}

func (s *JSONLStore) Append(op Op) error {
	line, err := json.Marshal(op)
	if err != nil {
		return err
	}
	if len(line)+1 > jsonlMaxLineBytes {
		return fmt.Errorf("lanhub: op %d is too large for the log", op.Seq)
	}
	line = append(line, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	if _, err := s.f.Write(line); err != nil {
		return err
	}
	if s.opts.NoSync {
		return nil
	}
	return s.f.Sync()
}

// SaveCheckpoint writes the checkpoint, then rewrites the log without the
// ops it covers. A crash between the two leaves ops that Load skips.
func (s *JSONLStore) SaveCheckpoint(cp Checkpoint) error {
	raw, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	if err := writeFileAtomic(filepath.Join(s.dir, jsonlCheckpointFile), append(raw, '\n'), !s.opts.NoSync); err != nil {
		return err
	}
	rest, err := s.readLog(cp.Seq)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, op := range rest {
		line, err := json.Marshal(op)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	// Windows cannot rename over an open file.
	_ = s.f.Close()
	s.f = nil
	werr := writeFileAtomic(s.logPath(), buf.Bytes(), !s.opts.NoSync)
	if oerr := s.openLogLocked(); oerr != nil {
		s.closed = true
		return oerr
	}
	return werr
}

func (s *JSONLStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.f == nil {
		return nil
	}
	return s.f.Close()
}

// ---------- The room's op log ----------

// loadDurable reads the room's log when it has a store. CreateRoom calls it
// before the room is reachable.
func (r *Room) loadDurable() error {
	if r.spec.Durable == nil {
		return nil
	}
	cp, ops, err := r.spec.Durable.Load()
	if err != nil {
		return err
	}
	r.opMu.Lock()
	defer r.opMu.Unlock()
	r.opCheckpoint = cp
	r.opSeq = cp.Seq
	r.opIDs = map[string]int64{}
	for _, ref := range cp.RecentOps {
		r.rememberOpIDLocked(ref.OpID, ref.Seq)
	}
	for _, op := range ops {
		if op.Seq != r.opSeq+1 {
			return fmt.Errorf("the op log jumps from op %d to op %d", r.opSeq, op.Seq)
		}
		r.opSeq = op.Seq
		r.opLog = append(r.opLog, op)
		r.rememberOpIDLocked(op.OpID, op.Seq)
	}
	r.opsSinceCkpt = len(ops)
	return nil
}

func (r *Room) closeDurable() {
	if r.spec.Durable == nil {
		return
	}
	r.opMu.Lock()
	if !r.opClosed {
		r.opClosed = true
		_ = r.spec.Durable.Close()
	}
	r.opMu.Unlock()
}

func (r *Room) rememberOpIDLocked(id string, seq int64) {
	if id == "" {
		return
	}
	if _, ok := r.opIDs[id]; !ok {
		r.opIDOrder = append(r.opIDOrder, id)
		if len(r.opIDOrder) > opIDMemory {
			drop := len(r.opIDOrder) - opIDMemory
			for _, old := range r.opIDOrder[:drop] {
				delete(r.opIDs, old)
			}
			r.opIDOrder = append([]string(nil), r.opIDOrder[drop:]...)
		}
	}
	r.opIDs[id] = seq
}

// Durable reports whether the room keeps an operation log.
func (r *Room) Durable() bool { return r.spec.Durable != nil }

// OpSeq returns the sequence number of the room's last op.
func (r *Room) OpSeq() int64 {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	return r.opSeq
}

// OpsSince returns what a peer that applied everything up to sinceSeq is
// missing: the ops after it, or, when reset is set, the checkpoint to start
// again from and every op after that. head is the room's last sequence
// number.
func (r *Room) OpsSince(sinceSeq int64) (cp Checkpoint, ops []Op, head int64, reset bool) {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	return r.opsSinceLocked(sinceSeq)
}

func (r *Room) opsSinceLocked(sinceSeq int64) (cp Checkpoint, ops []Op, head int64, reset bool) {
	head = r.opSeq
	if sinceSeq < 0 {
		sinceSeq = 0
	}
	// Older than the checkpoint, or ahead of anything this room ever had (a
	// log that was lost, or another room's number): start again.
	if sinceSeq < r.opCheckpoint.Seq || sinceSeq > head {
		return r.opCheckpoint, append([]Op(nil), r.opLog...), head, true
	}
	for i, op := range r.opLog {
		if op.Seq > sinceSeq {
			return Checkpoint{}, append([]Op(nil), r.opLog[i:]...), head, false
		}
	}
	return Checkpoint{}, nil, head, false
}

// sendOpReplayLocked queues the replay after sinceSeq on one peer. opMu is
// held, so no op is broadcast in between.
func (r *Room) sendOpReplayLocked(pc *roomPeerConn, sinceSeq int64) {
	cp, ops, head, reset := r.opsSinceLocked(sinceSeq)
	from := max(sinceSeq, 0)
	if reset {
		from = cp.Seq
	}
	for chunk := 0; ; chunk++ {
		n := min(len(ops), opReplayChunk)
		part := ops[:n]
		ops = ops[n:]
		more := len(ops) > 0
		msg := map[string]any{
			"type":      "op_replay",
			"since_seq": from,
			"head_seq":  head,
			"ops":       part,
			"more":      more,
		}
		if part == nil {
			msg["ops"] = []Op{}
		}
		if chunk == 0 && reset {
			msg["reset"] = true
			msg["checkpoint"] = cp
		}
		if more && chunk+1 >= opReplayMaxChunks {
			// The rest would overflow the peer's queue: it asks again with
			// op_sync from where this stops.
			msg["more"] = false
			msg["truncated"] = true
			_ = pc.ws.SendReliable(msg)
			return
		}
		if pc.ws.SendReliable(msg) != nil || !more {
			return
		}
		from = part[len(part)-1].Seq
	}
}

func cleanOp(op Op) (Op, error) {
	op.OpID = strings.TrimSpace(op.OpID)
	op.Kind = strings.TrimSpace(op.Kind)
	if op.Kind == "" || len(op.Kind) > opMaxKindLen {
		return op, fmt.Errorf("an op needs a kind of at most %d characters", opMaxKindLen)
	}
	if len(op.OpID) > opMaxIDLen || len(op.TargetID) > 512 || len(op.Scene) > 512 {
		return op, errors.New("the op's op_id, target_id or scene is too long")
	}
	if len(op.Payload) > opMaxPayloadBytes {
		return op, fmt.Errorf("the op's payload is over %d bytes", opMaxPayloadBytes)
	}
	if len(op.Payload) > 0 && !json.Valid(op.Payload) {
		return op, errors.New("the op's payload is not JSON")
	}
	if op.OpID == "" {
		op.OpID = "op_" + randomHex(10)
	}
	return op, nil
}

// SubmitOp appends an op to the room's log on behalf of actor: the host's own
// changes, an agent's, or a peer's (handlePeerOp). The op gets the next
// sequence number, is written to the store, handed to OnOp and broadcast, in
// that order and under one lock. An op_id that was seen before changes
// nothing and answers with the sequence number it got then.
func (r *Room) SubmitOp(actor Participant, op Op) (OpResult, error) {
	if r.spec.Durable == nil {
		return OpResult{}, ErrNotDurable
	}
	op, err := cleanOp(op)
	if err != nil {
		return OpResult{}, err
	}
	if op.ActorID == "" {
		op.ActorID = actor.ID
	}
	if op.ActorName == "" {
		op.ActorName = actor.Name
	}
	if op.ActorKind == "" {
		op.ActorKind = actor.Kind
	}

	r.opMu.Lock()
	defer r.opMu.Unlock()
	if r.opClosed {
		return OpResult{}, errors.New("lanhub: the room is closed")
	}
	if seq, seen := r.opIDs[op.OpID]; seen {
		return OpResult{OpID: op.OpID, Seq: seq, Duplicate: true}, nil
	}
	op.Seq = r.opSeq + 1
	op.ServerTimeMs = time.Now().UnixMilli()
	if r.spec.ValidateOp != nil {
		if err := r.spec.ValidateOp(actor, op); err != nil {
			return OpResult{}, err
		}
	}
	if err := r.spec.Durable.Append(op); err != nil {
		return OpResult{}, fmt.Errorf("lanhub: the op could not be stored: %w", err)
	}
	r.opSeq = op.Seq
	r.opLog = append(r.opLog, op)
	r.rememberOpIDLocked(op.OpID, op.Seq)
	r.opsSinceCkpt++

	var reply map[string]any
	if r.spec.OnOp != nil {
		reply = r.spec.OnOp(actor, op)
	}
	// Queued while the log is locked: every peer gets the ops in order.
	r.broadcastReliableExcept("", map[string]any{"type": "op", "op": op})

	if r.spec.CheckpointEvery > 0 && r.spec.Snapshot != nil && r.opsSinceCkpt >= r.spec.CheckpointEvery {
		if state, serr := r.spec.Snapshot(); serr == nil {
			_ = r.saveCheckpointLocked(state, op.Seq)
		}
	}
	return OpResult{OpID: op.OpID, Seq: op.Seq, Reply: reply}, nil
}

// handlePeerOp is SubmitOp for an op that came over a peer's connection. The
// actor is the connection's, whatever the op claims.
func (r *Room) handlePeerOp(pc *roomPeerConn, reqID string, op Op) {
	ack := map[string]any{"type": "op_ack", "req_id": reqID, "op_id": op.OpID}
	r.mu.RLock()
	actor := pc.info
	r.mu.RUnlock()
	op.Seq, op.ServerTimeMs = 0, 0
	op.ActorID, op.ActorName, op.ActorKind = actor.ID, actor.Name, actor.Kind
	res, err := r.SubmitOp(actor, op)
	if err != nil {
		ack["error"] = err.Error()
	} else {
		ack["op_id"], ack["seq"], ack["duplicate"] = res.OpID, res.Seq, res.Duplicate
		if res.Reply != nil {
			ack["reply"] = res.Reply
		}
	}
	_ = pc.ws.SendReliable(ack)
}

// SaveCheckpoint stores state as the host's state after the op throughSeq and
// drops the ops it covers. throughSeq must be the room's last sequence
// number when state was taken. It locks the op log, so it must not be called
// from ValidateOp, OnOp or Snapshot: there, set CheckpointEvery and let the
// room take the checkpoint itself.
func (r *Room) SaveCheckpoint(state json.RawMessage, throughSeq int64) error {
	if r.spec.Durable == nil {
		return ErrNotDurable
	}
	r.opMu.Lock()
	defer r.opMu.Unlock()
	return r.saveCheckpointLocked(state, throughSeq)
}

func (r *Room) saveCheckpointLocked(state json.RawMessage, throughSeq int64) error {
	if r.opClosed {
		return errors.New("lanhub: the room is closed")
	}
	if throughSeq < r.opCheckpoint.Seq || throughSeq > r.opSeq {
		return fmt.Errorf("lanhub: a checkpoint at op %d is outside %d..%d", throughSeq, r.opCheckpoint.Seq, r.opSeq)
	}
	if len(state) > 0 && !json.Valid(state) {
		return errors.New("lanhub: the checkpoint's state is not JSON")
	}
	cp := Checkpoint{Seq: throughSeq, SavedAtMs: time.Now().UnixMilli(), State: append(json.RawMessage(nil), state...)}
	// Keep the op_ids of what the checkpoint covers, newest last.
	for _, id := range r.opIDOrder {
		if seq := r.opIDs[id]; seq > 0 && seq <= throughSeq {
			cp.RecentOps = append(cp.RecentOps, OpRef{OpID: id, Seq: seq})
		}
	}
	if len(cp.RecentOps) > 1024 {
		cp.RecentOps = cp.RecentOps[len(cp.RecentOps)-1024:]
	}
	if err := r.spec.Durable.SaveCheckpoint(cp); err != nil {
		return err
	}
	r.opCheckpoint = cp
	kept := r.opLog[:0:0]
	for _, op := range r.opLog {
		if op.Seq > throughSeq {
			kept = append(kept, op)
		}
	}
	r.opLog = kept
	r.opsSinceCkpt = len(kept)
	return nil
}
