//go:build e2e

package main

// The automation plugin lets another process drive the app's windows over a
// socket, for end-to-end tests: mygo-automation is its command line. It is
// built in only with the e2e tag, and listens only when MYGO_AUTOMATION
// names the socket:
//
//	go build -tags e2e -o agent-lite-e2e .
//	MYGO_AUTOMATION=/tmp/agent-lite.sock AGENT_LITE_FAKE=1 ./agent-lite-e2e
//	mygo-automation open --socket /tmp/agent-lite.sock
//
// Release builds of `mygo build` leave the inspector out, and the plugin
// with it, unless -debug or MYGO_INSPECTOR=1 keeps it.
import _ "github.com/egoist/mygo/plugins/automation"
