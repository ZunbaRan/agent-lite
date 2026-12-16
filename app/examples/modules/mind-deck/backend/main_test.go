package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSM2(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 30, 0, 0, time.FixedZone("UTC+8", 8*3600))
	c := card{EaseFactor: 2.5}
	for _, step := range []struct {
		quality, reps, days int
		ease                float64
	}{
		{5, 1, 1, 2.6}, {4, 2, 6, 2.6}, {3, 3, 16, 2.46},
		{2, 0, 1, 2.14}, {1, 0, 1, 1.6}, {0, 0, 1, 1.3}, {5, 1, 1, 1.4},
	} {
		err := c.review(step.quality, now)
		due := time.Date(2026, 12, 31+step.days, 0, 0, 0, 0, now.Location())
		if err != nil || c.Repetitions != step.reps || c.IntervalDays != step.days || c.EaseFactor != step.ease ||
			!c.DueAt.Equal(due) || c.Mastered != (step.reps >= 3) {
			t.Fatalf("step %+v: %+v (%v)", step, c, err)
		}
	}
	for _, q := range []int{-1, 6} {
		if c.review(q, now) == nil || c.EaseFactor != 1.4 {
			t.Errorf("bad quality %d affected schedule", q)
		}
	}
}

func instance(t *testing.T, dir string) *server {
	t.Helper()
	s, err := newServer(config{DataDir: dir, ReverseToken: "reverse", ModuleToken: "module", HostURL: "http://127.0.0.1:12345"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type result struct {
	OK      bool
	Message string
	Data    struct {
		Card     card
		Cards    []card
		Total    int
		DueToday int `json:"due_today"`
		Count    int
		Next     int `json:"next_offset"`
	}
}

func call(t *testing.T, s *server, name, body string, wantOK bool) result {
	t.Helper()
	r := httptest.NewRequest("POST", "/actions/"+name, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer reverse")
	w := httptest.NewRecorder()
	s.handler(func() { t.Error("unexpected shutdown") }).ServeHTTP(w, r)
	var res result
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &res) != nil || res.OK != wantOK || !res.OK && res.Message == "" {
		t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
	}
	return res
}

func TestCRUDPersistence(t *testing.T) {
	dir := t.TempDir()
	s := instance(t, dir)
	first := call(t, s, "list_cards", "null", true).Data
	if first.Total != 2 || first.DueToday != 2 {
		t.Fatal(first)
	}
	call(t, s, "add_card", `{"front":" " ,"back":"答"}`, false)
	added := call(t, s, "add_card", `{"front":" 问 ","back":"答","deck":"课本","tags":[" 甲","甲","乙"]}`, true).Data.Card
	if added.ID == "" || added.Front != "问" || added.Deck != "课本" || strings.Join(added.Tags, ",") != "甲,乙" {
		t.Fatal(added)
	}
	payload := fmt.Sprintf(`{"card_id":%q}`, added.ID)
	call(t, s, "review_card", payload, false)
	call(t, s, "review_card", fmt.Sprintf(`{"card_id":%q,"quality":6}`, added.ID), false)
	graded := call(t, s, "review_card", fmt.Sprintf(`{"card_id":%q,"quality":0}`, added.ID), true).Data.Card
	if graded.EaseFactor != 1.7 || graded.IntervalDays != 1 {
		t.Fatal(graded)
	}
	s = instance(t, dir)
	after := call(t, s, "list_cards", "{}", true).Data
	if after.Total != 3 || after.DueToday != 2 || !after.Cards[2].DueAt.Equal(graded.DueAt) {
		t.Fatal(after)
	}
	for _, c := range after.Cards {
		call(t, s, "delete_card", fmt.Sprintf(`{"card_id":%q}`, c.ID), true)
	}
	call(t, s, "delete_card", payload, false)
	empty := call(t, instance(t, dir), "list_cards", "{}", true).Data
	if empty.Total != 0 || empty.Cards == nil {
		t.Fatal(empty)
	}
}

func TestFailedSaveKeepsSnapshot(t *testing.T) {
	dir := t.TempDir()
	s := instance(t, dir)
	s.db.path = filepath.Join(dir, "missing", "cards.json")
	call(t, s, "add_card", `{"front":"Q","back":"A"}`, false)
	if len(s.db.cards) != 2 || len(instance(t, dir).db.cards) != 2 {
		t.Fatal("published failed write")
	}
	if err := os.WriteFile(filepath.Join(dir, "cards.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(dir); err == nil {
		t.Fatal("corrupt collection silently replaced")
	}
}

func TestConcurrentActions(t *testing.T) {
	dir := t.TempDir()
	s := instance(t, dir)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			call(t, s, "add_card", `{"front":"Q","back":"A"}`, true)
			call(t, s, "list_cards", "{}", true)
		}()
	}
	wg.Wait()
	if len(instance(t, dir).db.cards) != 14 {
		t.Fatal("lost updates")
	}
}

func TestReverseAuth(t *testing.T) {
	s := instance(t, t.TempDir())
	h := s.handler(func() { t.Error("unauthorized shutdown") })
	for _, path := range []string{"/healthz", "/shutdown", "/actions/list_cards"} {
		method := "POST"
		if path == "/healthz" {
			method = "GET"
		}
		for _, auth := range []string{"", "Bearer module", "reverse", "Bearer reverse"} {
			if auth == "Bearer reverse" && path != "/healthz" {
				continue
			}
			r := httptest.NewRequest(method, path, nil)
			r.Header.Set("Authorization", auth)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if auth == "Bearer reverse" {
				if w.Code != 200 || !strings.Contains(w.Body.String(), `"module":"mind-deck"`) {
					t.Fatal(w)
				}
			} else if w.Code != 401 {
				t.Fatal(path, auth, w.Code)
			}
		}
	}
}

// Run a real HTTP server and client over net.Pipe, including in sandboxes
// without permission to bind ports.
type pipeListener struct {
	connections chan net.Conn
	done        chan struct{}
}

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345} }
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.connections:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error { close(l.done); return nil }
func pipeHTTP(t *testing.T) (*pipeListener, *http.Transport) {
	l := &pipeListener{make(chan net.Conn), make(chan struct{})}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		client, peer := net.Pipe()
		select {
		case l.connections <- peer:
			return client, nil
		case <-ctx.Done():
			client.Close()
			peer.Close()
			return nil, ctx.Err()
		}
	}}
	t.Cleanup(tr.CloseIdleConnections)
	return l, tr
}

func TestLaunchAndShutdown(t *testing.T) {
	t.Setenv("AGENTLITE_DATA_DIR", "")
	cfg, err := readConfig(strings.NewReader(`{"module_id":"mind-deck","data_dir":"test","host_url":"host","module_token":"mod","reverse_token":"rev"}`))
	if err != nil || cfg != (config{"test", "host", "mod", "rev"}) {
		t.Fatal(cfg, err)
	}
	t.Setenv("AGENTLITE_DATA_DIR", t.TempDir())
	t.Setenv("AGENTLITE_REVERSE_TOKEN", "env")
	cfg, err = readConfig(nil)
	if err != nil || cfg.ReverseToken != "env" {
		t.Fatal(err)
	}
	s, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	l, tr := pipeHTTP(t)
	r, w := io.Pipe()
	defer r.Close()
	done := make(chan error, 1)
	go func() { done <- s.serve(l, w) }()
	line, err := bufio.NewReader(r).ReadString('\n')
	var frame struct {
		Ready    bool
		Port     int
		Protocol string
	}
	if err != nil || json.Unmarshal([]byte(line), &frame) != nil || !frame.Ready || frame.Port != 12345 || frame.Protocol != "http-v1" {
		t.Fatal(line, err)
	}
	req, _ := http.NewRequest("POST", "http://"+l.Addr().String()+"/shutdown", nil)
	req.Header.Set("Authorization", "Bearer env")
	client := http.Client{Transport: tr, Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown timed out")
	}
}

func TestGenerateCardsViaGateway(t *testing.T) {
	dir := t.TempDir()
	s := instance(t, dir)
	l, tr := pipeHTTP(t)
	s.client.Transport = tr
	host := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tier     string
			Format   struct{ Type string } `json:"response_format"`
			Max      int                   `json:"max_output_tokens"`
			Messages []struct{ Role, Content string }
		}
		if r.URL.Path != "/v1/llm/chat" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer module" ||
			json.NewDecoder(r.Body).Decode(&req) != nil || req.Tier != "default" || req.Format.Type != "json_object" || req.Max != 1024 ||
			len(req.Messages) != 1 || req.Messages[0].Role != "user" {
			t.Errorf("unexpected request %+v", req)
			w.WriteHeader(400)
			return
		}
		switch req.Messages[0].Content {
		case "网络\nTCP":
			respond(w, 200, data{"text": `{"cards":[{"front":"Q1","back":"A1","deck":"网络"},{"front":"Q2","back":"A2"},{"front":"Q3","back":"A3"}]}`})
		case "数组":
			respond(w, 200, data{"text": `[{"front":"Q1","back":"A1"},{"front":"Q2","back":"A2"},{"front":"Q3","back":"A3"},{"front":"Q4","back":"A4"}]`})
		case "坏卡":
			respond(w, 200, data{"text": `{"cards":[{"front":"Q","back":"A"},{},{}]}`})
		case "少卡":
			respond(w, 200, data{"text": `{"cards":[]}`})
		case "超额":
			w.WriteHeader(429)
		default:
			t.Error("unexpected prompt")
		}
	})}
	go host.Serve(l)
	defer host.Close()
	res := call(t, s, "generate_cards", `{"topic":"网络","notes":"TCP","count":3}`, true).Data
	if res.Count != 3 || len(res.Cards) != 3 || res.Cards[0].Deck != "网络" {
		t.Fatal(res)
	}
	for _, bad := range []string{`{"notes":"坏卡"}`, `{"topic":"少卡"}`, `{"topic":"超额"}`, `{"topic":"x","count":6}`, `{}`} {
		call(t, s, "generate_cards", bad, false)
	}
	all := call(t, instance(t, dir), "list_cards", "{}", true).Data
	if all.Total != 5 || all.DueToday != 5 || all.Cards[4].ID != res.Cards[2].ID {
		t.Fatal(all)
	}
	four := call(t, s, "generate_cards", `{"notes":"数组","count":4}`, true).Data
	if len(four.Cards) != 4 || four.Cards[3].Front != "Q4" {
		t.Fatal(four)
	}
}

func TestListFitsSupervisorResponseLimit(t *testing.T) {
	s := instance(t, t.TempDir())
	for i := 0; i < 100; i++ {
		c, err := newCard(content{Front: fmt.Sprint(i), Back: strings.Repeat("字", 4000)}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		s.db.cards = append(s.db.cards, c)
	}
	total := len(s.db.cards)
	seen := map[string]bool{}
	offset := 0
	for {
		page := call(t, s, "list_cards", fmt.Sprintf(`{"offset":%d}`, offset), true).Data
		raw, err := json.Marshal(page)
		if err != nil || len(raw) >= 1<<20 || page.Total != total || page.DueToday != total {
			t.Fatalf("invalid page: %d bytes, %v", len(raw), err)
		}
		for _, c := range page.Cards {
			if seen[c.ID] {
				t.Fatal("duplicate card")
			}
			seen[c.ID] = true
		}
		if page.Next == 0 {
			break
		}
		if page.Next <= offset {
			t.Fatal("pagination stalled")
		}
		offset = page.Next
	}
	if len(seen) != total || offset == 0 {
		t.Fatalf("read %d of %d, offset %d", len(seen), total, offset)
	}
}
