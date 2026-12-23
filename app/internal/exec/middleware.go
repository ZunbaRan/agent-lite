package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

var mcpCallSeq atomic.Uint64

// Middleware returns an MCP receiving middleware for the servers of a synced
// thread: a call of a device-placed tool is answered by run instead of the
// server's own handler. Every other method, tools/list first of all, passes
// through untouched.
func Middleware(run func(ctx context.Context, callID, tool string, args map[string]any) (content string, isError bool)) gomcp.Middleware {
	return func(next gomcp.MethodHandler) gomcp.MethodHandler {
		return func(ctx context.Context, method string, req gomcp.Request) (gomcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			params, ok := req.GetParams().(*gomcp.CallToolParamsRaw)
			if !ok || params == nil || PlacementOf(params.Name) != PlacementDevice {
				return next(ctx, method, req)
			}
			args := map[string]any{}
			if len(params.Arguments) > 0 {
				if err := json.Unmarshal(params.Arguments, &args); err != nil {
					return mcpText("invalid arguments: "+err.Error(), true), nil
				}
			}
			callID := fmt.Sprintf("mcp-%d", mcpCallSeq.Add(1))
			content, isErr := run(ctx, callID, params.Name, args)
			return mcpText(content, isErr), nil
		}
	}
}

func mcpText(text string, isError bool) *gomcp.CallToolResult {
	return &gomcp.CallToolResult{Content: []gomcp.Content{&gomcp.TextContent{Text: text}}, IsError: isError}
}

// ErrNoSuchTool is returned by CallServerTool when no server has the tool.
var ErrNoSuchTool = errors.New("this device has no such tool")

// CallServerTool calls one tool of the first of servers that has it, over an
// in-memory connection.
func CallServerTool(ctx context.Context, servers []*gomcp.Server, tool string, args map[string]any) (content string, isError bool, err error) {
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		content, isError, err = callOn(ctx, srv, tool, args)
		if !errors.Is(err, ErrNoSuchTool) {
			return content, isError, err
		}
	}
	return "", true, ErrNoSuchTool
}

func callOn(ctx context.Context, srv *gomcp.Server, tool string, args map[string]any) (string, bool, error) {
	clientSide, serverSide := gomcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverSide, nil)
	if err != nil {
		return "", true, err
	}
	defer ss.Close()
	cs, err := gomcp.NewClient(&gomcp.Implementation{Name: "agent-lite-executor", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		return "", true, err
	}
	defer cs.Close()
	listed, err := cs.ListTools(ctx, &gomcp.ListToolsParams{})
	if err != nil {
		return "", true, err
	}
	found := false
	for _, t := range listed.Tools {
		if t.Name == tool {
			found = true
			break
		}
	}
	if !found {
		return "", true, ErrNoSuchTool
	}
	if args == nil {
		args = map[string]any{}
	}
	res, err := cs.CallTool(ctx, &gomcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", true, err
	}
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*gomcp.TextContent); ok {
			parts = append(parts, t.Text)
		} else {
			parts = append(parts, "(non-text output is not available in a synced session)")
		}
	}
	return strings.Join(parts, "\n"), res.IsError, nil
}
