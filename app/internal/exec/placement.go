// Package exec decides where a tool of a synced thread runs, and runs it
// there. A synced thread's agent lives on the team server. Its personal-data
// tools run in the server-side tenant; tools that need a screen, a clipboard
// or the user's files run on the one device the thread is bound to, which
// answers over the /v2/ws connection it already holds.
//
// The placement of a tool is a constant of this build. A device that comes or
// goes never changes the tools a model is shown: a tool that cannot run
// answers with an ordinary error result instead.
package exec

import "strings"

// Placement is the side a tool runs on.
type Placement string

const (
	PlacementServer Placement = "server"
	PlacementDevice Placement = "device"
)

// deviceTools are the MCP tools that act on the machine the user sits at.
var deviceTools = map[string]bool{
	"app_control":     true,
	"clip_copy":       true,
	"close_fragment":  true,
	"image_ocr":       true,
	"module_control":  true,
	"open_fragment":   true,
	"ui_control":      true,
	"update_fragment": true,
	"use_pack":        true,
	"drop_pack":       true,
}

var devicePrefixes = []string{"clipboard_", "macos_", "screen_", "ui_", "desktop_"}

// BaseToolName strips the MCP namespace a model sees from a tool name.
func BaseToolName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if _, tool, found := strings.Cut(rest, "__"); found {
			return tool
		}
	}
	return name
}

// PlacementOf returns the side an MCP tool of a synced thread runs on. The
// built-in coding tools are not covered: they follow the thread's sync mode
// (see RoutedCodingTools and GuardedCodingTools).
func PlacementOf(toolName string) Placement {
	name := BaseToolName(toolName)
	if deviceTools[name] {
		return PlacementDevice
	}
	for _, p := range devicePrefixes {
		if strings.HasPrefix(name, p) {
			return PlacementDevice
		}
	}
	return PlacementServer
}

// IsCodingTool reports whether name is one of the built-in coding tools a
// device-synced thread routes to its device.
func IsCodingTool(name string) bool {
	switch name {
	case "read", "bash", "edit", "write":
		return true
	}
	return false
}
