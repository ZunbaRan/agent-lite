package shell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPluginModelExternalManifest(t *testing.T) {
	host := newEnv(t).s
	dir := filepath.Join(host.plugins.Dir(), "brew")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`{"id":"brew","name":"Brew","primary_view":"brew:main","tone":"moss","llm_prompt":"serve tea"}`)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
	host.plugins.Reload()
	calls := 0
	host.wikiLLM = func(ctx context.Context, system, input string, tokens int) (string, error) {
		calls++
		return system + " " + input, nil
	}
	answer, err := host.CallAppLLM(context.Background(), "brew", "now")
	if err != nil || answer != "serve tea now" {
		t.Fatalf("manifest prompt not used: %v %s", err, answer)
	}
	host.settings.update(func(settings *Settings) { settings.DisabledApps = []string{"brew:main"} })
	if _, err = host.CallAppLLM(context.Background(), "brew", "later"); err == nil || calls != 1 {
		t.Fatal("disabled app called model")
	}
}

func TestPluginModelHost(t *testing.T) {
	env := newEnv(t)
	shell := env.s
	mod := AgentLiteModule{ID: "tea-room", Enabled: true, Name: "Tea", Actions: []ModuleActionSpec{{Name: "suggest", LLMPrompt: "recommend tea"}}}
	shell.RegisterModule(mod)
	calls := 0
	shell.wikiLLM = func(ctx context.Context, system, input string, limit int) (string, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok || system != "recommend tea" || input != "oolong" || limit > 1024 {
			t.Error("wrong model context")
		}
		return "warm", nil
	}
	args := map[string]any{"text": "oolong", "system": "override", "secret": "private"}
	out, err := shell.InvokeModuleAction(context.Background(), mod.ID, "suggest", args)
	if err != nil || out.Message != "warm" {
		t.Fatalf("model action: %v %+v", err, out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = shell.CallPluginLLM(ctx, mod.ID, "system", "question", 100); !errors.Is(err, context.Canceled) {
		t.Error("ignored cancellation")
	}
	shell.moduleRegistry().SetEnabled(mod.ID, false)
	if _, err = shell.CallPluginLLM(context.Background(), mod.ID, "system", "question", 100); err == nil || calls != 1 {
		t.Error("disabled plugin invoked model")
	}
}
