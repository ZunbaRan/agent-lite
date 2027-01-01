# Agent Lite — Repository Rules & Cross-Platform Mandates

Detailed contributor architecture, UI motion rules, and command references live in [`app/AGENTS.md`](app/AGENTS.md).

## Mandatory Dual-Platform Parity Rule (macOS + Windows)

Agent Lite Desktop Client and CLI ship synchronously for **both macOS (`darwin/arm64`) and Windows (`windows/amd64`)** (plus Linux `linux/amd64` for `agent-lite serve` and CLI). **Every new feature, bugfix, and refactor MUST maintain 100% Windows + macOS parity at commit time:**

1. **Zero CGO (`CGO_ENABLED=0`) Across Desktop & CLI**:
   - All desktop UI (`MyGo`), SQLite (`modernc.org/sqlite`), PTY (`internal/ptyterm`: Unix PTY on macOS + ConPTY on Windows), and OS shims (`internal/macos`: AppKit/CoreGraphics via `purego` on macOS + Win32/GDI via `golang.org/x/sys/windows` on Windows) MUST build with `CGO_ENABLED=0`.
2. **Forbidden Unix-Only Hardcoding in Shared Packages**:
   - Never hardcode `exec.Command("open", ...)`, `/bin/sh`, `/bin/zsh`, or `/usr/bin/sips` in shared code.
   - Use `openExternalURL`, `openLocalPath`, and `revealInFileManager` (`app/internal/shell/osopen.go`) for launching browsers or revealing files in Finder / Windows Explorer.
   - Always use `filepath.Join` / `filepath.Clean` for local OS paths (and `path` or `filepath.ToSlash` only for wire/URL/archive keys).
   - Whenever adding a `_darwin.go` or `_unix.go` OS capability (process group management, terminal, window layering, hotkeys, disk usage, screenshots), always provide or update the matching `_windows.go` implementation in the same change.
3. **Mandatory Pre-Commit Build Gate**:
   - Before finishing any coding task, ALWAYS verify both platforms from `app/`:
     ```sh
     go tool mygo vet .
     CGO_ENABLED=0 go build ./...
     GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...
     ```
   - To package the Windows Desktop Client + CLI locally from macOS or Windows:
     ```sh
     ./scripts/build-windows.sh
     ```
