package strictoffice

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/lanhub"
)

func TestWorkspaceGroupingProjectTomlAndOptionBLANIsolation(t *testing.T) {
	hub := lanhub.NewHub()
	defer hub.Close()
	store, err := NewStore(t.TempDir(), hub, "Host")
	if err != nil {
		t.Fatal(err)
	}

	// Case A with Lawrence-style project.toml
	caseA := filepath.Join(t.TempDir(), "demo-workspace")
	_ = os.MkdirAll(caseA, 0o755)
	_ = os.WriteFile(filepath.Join(caseA, "project.toml"), []byte("[project]\nname = \"合同审阅 · 虚构演示\"\n"), 0o644)
	docA, _ := NewBlankDOCX("CaseA")
	pathA := filepath.Join(caseA, "a.docx")
	_ = os.WriteFile(pathA, docA, 0o644)
	recA, err := store.MountLocalPath(pathA, caseA, "", "Agent")
	if err != nil {
		t.Fatal(err)
	}
	if recA.WorkspaceName != "合同审阅 · 虚构演示" {
		t.Fatalf("expected project.toml name, got %q", recA.WorkspaceName)
	}

	// Case B without project.toml -> falls back to folder name
	caseB := filepath.Join(t.TempDir(), "case-beta")
	_ = os.MkdirAll(caseB, 0o755)
	docB, _ := NewBlankDOCX("CaseB")
	pathB := filepath.Join(caseB, "b.docx")
	_ = os.WriteFile(pathB, docB, 0o644)
	recB, err := store.MountLocalPath(pathB, caseB, "", "Agent")
	if err != nil {
		t.Fatal(err)
	}
	if recB.WorkspaceName != "case-beta" || recB.WorkspaceID == recA.WorkspaceID {
		t.Fatalf("unexpected CaseB workspace info: %+v", recB)
	}

	svc := NewService(store, t.TempDir(), "")
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	// 1. Loopback host sees BOTH cases
	reqHost := httptest.NewRequest(http.MethodGet, "/api/office/files", nil)
	reqHost.RemoteAddr = "127.0.0.1:54321"
	rrHost := httptest.NewRecorder()
	mux.ServeHTTP(rrHost, reqHost)
	var hostBody struct {
		Files         []FileRecord `json:"files"`
		LANRestricted bool         `json:"lan_restricted"`
	}
	_ = json.Unmarshal(rrHost.Body.Bytes(), &hostBody)
	if hostBody.LANRestricted || len(hostBody.Files) != 2 {
		t.Fatalf("host expected 2 files unrestricted, got %+v", hostBody)
	}

	// 2. Bare LAN request (no ?ws=&t=) -> Option B restricted, ZERO files leaked
	reqLANBare := httptest.NewRequest(http.MethodGet, "/api/office/files", nil)
	reqLANBare.RemoteAddr = "192.168.31.88:54321"
	rrLANBare := httptest.NewRecorder()
	mux.ServeHTTP(rrLANBare, reqLANBare)
	var bareBody struct {
		Files         []FileRecord `json:"files"`
		LANRestricted bool         `json:"lan_restricted"`
	}
	_ = json.Unmarshal(rrLANBare.Body.Bytes(), &bareBody)
	if !bareBody.LANRestricted || len(bareBody.Files) != 0 {
		t.Fatalf("bare LAN request MUST be restricted with 0 files, got %+v", bareBody)
	}

	// 3. LAN request with valid Case A token -> sees ONLY Case A, NEVER Case B
	tokA := store.EnsureWorkspaceToken(recA.WorkspaceID)
	reqLANA := httptest.NewRequest(http.MethodGet, "/api/office/files?ws="+recA.WorkspaceID+"&t="+tokA, nil)
	reqLANA.RemoteAddr = "192.168.31.88:54321"
	rrLANA := httptest.NewRecorder()
	mux.ServeHTTP(rrLANA, reqLANA)
	var lanABody struct {
		Files         []FileRecord `json:"files"`
		LANRestricted bool         `json:"lan_restricted"`
	}
	_ = json.Unmarshal(rrLANA.Body.Bytes(), &lanABody)
	if lanABody.LANRestricted || len(lanABody.Files) != 1 || lanABody.Files[0].ID != recA.ID {
		t.Fatalf("authorized LAN guest should see ONLY Case A, got %+v", lanABody)
	}

	// 4. LAN request with WRONG token -> still restricted, 0 files
	reqBad := httptest.NewRequest(http.MethodGet, "/api/office/files?ws="+recA.WorkspaceID+"&t=wrongtoken", nil)
	reqBad.RemoteAddr = "192.168.31.88:54321"
	rrBad := httptest.NewRecorder()
	mux.ServeHTTP(rrBad, reqBad)
	var badBody struct {
		Files         []FileRecord `json:"files"`
		LANRestricted bool         `json:"lan_restricted"`
	}
	_ = json.Unmarshal(rrBad.Body.Bytes(), &badBody)
	if !badBody.LANRestricted || len(badBody.Files) != 0 {
		t.Fatalf("wrong token MUST remain restricted, got %+v", badBody)
	}
}
