package shell

import "agentlite/internal/botroster"

// ResolveMachineAgentName returns the cached local machine agent display name
// (<1ms steady-state via sync.Once; macOS scutil LocalHostName -> ComputerName ->
// os.Hostname() with .local/.lan/.home.arpa stripping, invisible character
// scrubbing, 32-rune cap, and "Agent Lite" fallback).
func ResolveMachineAgentName() string {
	return botroster.ResolveMachineAgentName()
}

// CleanMachineAgentName normalizes a raw machine host name into a safe agent name.
func CleanMachineAgentName(raw string) string {
	return botroster.CleanMachineAgentName(raw)
}
