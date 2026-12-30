package exec

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	piagent "pi-go/pkg/agent"
	"pi-go/pkg/ai"
	"pi-go/pkg/tools"
)

// RoutedCodingTools returns read, bash, edit and write exactly as pi-go
// defines them, except that running one calls run. The model is therefore
// shown the same bytes whether a tool runs here or on another machine.
func RoutedCodingTools(cwd string, run func(ctx context.Context, callID, tool string, args map[string]any) (content string, isError bool, err error)) []piagent.Tool {
	out := tools.DefaultCodingTools(cwd)
	for i := range out {
		name := out[i].Name
		out[i].Execute = func(ctx context.Context, callID string, params map[string]any, _ piagent.ToolUpdateCallback, _ *piagent.ToolCallContext) (piagent.ToolResult, error) {
			content, isErr, err := run(ctx, callID, name, params)
			if err != nil {
				return textResult(err.Error(), true), nil
			}
			return textResult(content, isErr), nil
		}
	}
	return out
}

// GuardedCodingTools returns the coding tools running in cwd on this machine,
// each call checked by guard first. The check is part of the tool, so it also
// holds in a forked subagent, which inherits the tools but no extensions.
func GuardedCodingTools(cwd string, guard func(tool string, args map[string]any) (block bool, reason string)) []piagent.Tool {
	out := tools.DefaultCodingTools(cwd)
	if guard == nil {
		return out
	}
	for i := range out {
		name, run := out[i].Name, out[i].Execute
		out[i].Execute = func(ctx context.Context, callID string, params map[string]any, onUpdate piagent.ToolUpdateCallback, callCtx *piagent.ToolCallContext) (piagent.ToolResult, error) {
			if block, reason := guard(name, params); block {
				return textResult(reason, true), nil
			}
			return run(ctx, callID, params, onUpdate, callCtx)
		}
	}
	return out
}

// SandboxedBashFunc executes a bash command inside an OS-native server sandbox.
type SandboxedBashFunc func(ctx context.Context, command string, timeoutSec int) (output string, isError bool, err error)

// SandboxedCodingTools returns read, bash, edit and write with identical schemas
// to DefaultCodingTools, checking guard on every call and executing bash strictly
// through runBash inside the OS sandbox (never unsandboxed in-process exec).
func SandboxedCodingTools(cwd string, guard func(tool string, args map[string]any) (block bool, reason string), runBash SandboxedBashFunc) []piagent.Tool {
	out := GuardedCodingTools(cwd, guard)
	if runBash == nil {
		return out
	}
	for i := range out {
		if out[i].Name != "bash" {
			continue
		}
		prep := out[i].PrepareArguments
		out[i].Execute = func(ctx context.Context, _ string, params map[string]any, _ piagent.ToolUpdateCallback, _ *piagent.ToolCallContext) (piagent.ToolResult, error) {
			if prep != nil {
				params = prep(params)
			}
			if guard != nil {
				if block, reason := guard("bash", params); block {
					return textResult(reason, true), nil
				}
			}
			cmdStr, _ := params["command"].(string)
			timeoutSec := 0
			switch tv := params["timeout"].(type) {
			case float64:
				timeoutSec = int(tv)
			case int:
				timeoutSec = tv
			}
			content, isErr, err := runBash(ctx, cmdStr, timeoutSec)
			if err != nil {
				return textResult(err.Error(), true), nil
			}
			return textResult(content, isErr), nil
		}
	}
	return out
}

func textResult(text string, isError bool) piagent.ToolResult {
	return piagent.ToolResult{Content: []ai.ContentBlock{ai.TextBlock(text)}, IsError: isError}
}

// ToolHash identifies the coding tool schemas of this build.
func ToolHash() string {
	type schema struct {
		Name, Label, Description string
		Parameters               map[string]any
	}
	var all []schema
	for _, t := range tools.DefaultCodingTools("") {
		all = append(all, schema{t.Name, t.Label, t.Description, t.Parameters})
	}
	raw, _ := json.Marshal(all)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}
