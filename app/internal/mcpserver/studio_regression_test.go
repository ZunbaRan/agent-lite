package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/store"
)

type fakeModuleSkillCtrl struct {
	stubModuleCtrl
	enabled bool
}

func (f *fakeModuleSkillCtrl) IsArtifactStudioEnabled() bool { return f.enabled }

func (f *fakeModuleSkillCtrl) ModuleSkillCatalogSection() string {
	if !f.enabled {
		return ""
	}
	return "\nInstalled Modules:\n" + builtinArtifactStudioCatalogLine
}

func (f *fakeModuleSkillCtrl) ReadModuleSkill(id string) (string, string, bool) {
	if !f.enabled || id != "artifact-studio" {
		return "", "", false
	}
	return "artifact-studio", "# Studio Module Skill Content", true
}

func TestSkillReadAcceptsPluginModuleAndBareArtifactStudioAliases(t *testing.T) {
	tmp := t.TempDir()
	dir, err := store.Open(filepath.Join(tmp, "store"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	runChecks := func(name string, withModuleCtrl bool) {
		t.Run(name, func(t *testing.T) {
			srv := New(data, capability.New(), nil)
			srv.SetSkillRuntime(filepath.Join(tmp, "pi-agent"), filepath.Join(tmp, "plugins"), nil, nil)
			enabled := true
			if withModuleCtrl {
				ctrl := &fakeModuleSkillCtrl{enabled: true}
				srv.SetModuleController(ctrl)
				srv.SetArtifactStudioEnabled(func() bool {
					ctrl.enabled = enabled
					return enabled
				})
			} else {
				srv.SetArtifactStudioEnabled(func() bool { return enabled })
			}

			ctx := context.Background()
			ct, st := mcp.NewInMemoryTransports()
			if _, err := srv.CoreMCP().Connect(ctx, st, nil); err != nil {
				t.Fatalf("connect server: %v", err)
			}
			cli := mcp.NewClient(&mcp.Implementation{Name: "skill-alias-test", Version: "1.0"}, nil)
			sess, err := cli.Connect(ctx, ct, nil)
			if err != nil {
				t.Fatalf("connect client: %v", err)
			}
			defer sess.Close()

			for _, alias := range []string{
				"plugin:artifact-studio",
				"module:artifact-studio",
				"app:artifact-studio",
				"artifact-studio",
			} {
				res, err := sess.CallTool(ctx, &mcp.CallToolParams{
					Name:      "skill_read",
					Arguments: map[string]any{"id": alias},
				})
				if err != nil || res.IsError {
					t.Fatalf("skill_read(%q) failed: err=%v res=%+v", alias, err, res)
				}
				var txt string
				for _, c := range res.Content {
					if tc, ok := c.(*mcp.TextContent); ok {
						txt += tc.Text
					}
				}
				if !strings.Contains(txt, "Studio") {
					t.Fatalf("skill_read(%q) returned unexpected body: %q", alias, txt)
				}
			}

			enabled = false
			if withModuleCtrl {
				if ctrl, ok := srv.moduleCtrl.(*fakeModuleSkillCtrl); ok {
					ctrl.enabled = false
				}
			}
			resDis, err := sess.CallTool(ctx, &mcp.CallToolParams{
				Name:      "skill_read",
				Arguments: map[string]any{"id": "plugin:artifact-studio"},
			})
			if err != nil || !resDis.IsError {
				t.Fatalf("expected skill_read(plugin:artifact-studio) to fail when disabled, got err=%v res=%+v", err, resDis)
			}
		})
	}

	runChecks("headless_builtin_fallback", false)
	runChecks("shell_module_skill_provider", true)
}

func TestArtifactVisualQAResolvesStudioBlobsAndSymlinkedWorkspace(t *testing.T) {
	baseTmp := t.TempDir()
	realWS := filepath.Join(baseTmp, "real-ws")
	linkWS := filepath.Join(baseTmp, "symlink-ws")
	if err := os.MkdirAll(realWS, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realWS, linkWS); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	studioRoot := filepath.Join(linkWS, "saas-design")
	if err := os.MkdirAll(filepath.Join(studioRoot, "_blobs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(studioRoot, "project", "ds", "atelier"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(studioRoot, ".artifact.json"), []byte(`{"type":"design","title":"SaaS"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	const validBlob = "394b3d776212dbfb6a3ad031734a3683"
	if err := os.WriteFile(filepath.Join(studioRoot, "_blobs", validBlob+".png"), []byte("\x89PNG\r\n\x1a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(studioRoot, "project", "ds", "atelier", "tokens.css"), []byte(":root { --accent: #1B4FD8; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	validHTML := `<!doctype html><html><head><link rel="stylesheet" href="./ds/atelier/tokens.css"></head><body><h1>控制台</h1><img src="/_blob/` + validBlob + `" alt="Logo"></body></html>`
	validHTMLPath := filepath.Join(studioRoot, "project", "Main.html")
	if err := os.WriteFile(validHTMLPath, []byte(validHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	brokenHTML := `<!doctype html><html><body><h1>控制台</h1><img src="/_blob/deadbeefdeadbeefdeadbeefdeadbeef" alt="Missing"></body></html>`
	brokenHTMLPath := filepath.Join(studioRoot, "project", "Broken.html")
	if err := os.WriteFile(brokenHTMLPath, []byte(brokenHTML), 0o644); err != nil {
		t.Fatal(err)
	}

	dir, err := store.Open(filepath.Join(baseTmp, "store"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(data, capability.New(), nil)
	_, studioSrv, _ := srv.SessionServersForKind("s-qa", "workbench", linkWS)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := studioSrv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect studioSrv: %v", err)
	}
	cli := mcp.NewClient(&mcp.Implementation{Name: "qa-blob-test", Version: "1.0"}, nil)
	sess, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("connect cli: %v", err)
	}
	defer sess.Close()

	callQA := func(target string) VisualQAReport {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "artifact_visual_qa",
			Arguments: map[string]any{"path": target},
		})
		if err != nil || res.IsError {
			t.Fatalf("artifact_visual_qa(%q) error: err=%v res=%+v", target, err, res)
		}
		b, _ := json.Marshal(res.StructuredContent)
		var rep VisualQAReport
		if err := json.Unmarshal(b, &rep); err != nil {
			t.Fatalf("unmarshal VisualQAReport: %v (%s)", err, string(b))
		}
		return rep
	}

	repOK := callQA(validHTMLPath)
	if !repOK.Passed || len(repOK.Issues) != 0 {
		t.Fatalf("expected Studio Main.html with /_blob/ & ./ds/ to pass QA cleanly, got %+v", repOK)
	}

	repBad := callQA(brokenHTMLPath)
	if repBad.Passed || len(repBad.Issues) == 0 {
		t.Fatalf("expected missing /_blob/ reference to fail QA, got %+v", repBad)
	}
}
