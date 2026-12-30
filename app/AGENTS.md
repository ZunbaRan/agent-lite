# Agent Lite app — notes for contributors

The plan is `../MVP_PLAN.md`; spike results are in `SPIKES.md`.

## Commands

```sh
go tool mygo dev                      # run in dev mode
AGENT_LITE_FAKE=1 go tool mygo dev    # run the UI with a fake agent (no key, no Pi)
go tool mygo vet .                    # stored build values, goroutine captures
CGO_ENABLED=0 go test ./...           # all tests
go test -race ./internal/...          # race checks
go test ./internal/shell -count=5     # UI tests must be stable
PI_BIN=<path to pinned pi> go test ./internal/agent/pi   # real Pi against a fake model on 127.0.0.1
GOOS=windows go build ./...           # Windows must compile
go tool mygo build                    # build/darwin-arm64: Agent Lite.app and a DMG
```

### In-Place App Update Rule (CRITICAL — macOS TCC Preservation)
- **NEVER** update `/Applications/Agent Lite.app` by deleting the bundle (`rm -rf "/Applications/Agent Lite.app" && cp -R ...`). Replacing the whole bundle resets LaunchServices/TCC state and forces re-granting permissions.
- For end-user updates, prefer the native `mygo.Updater` (`Check` → `Install` → `mygo.App.Relaunch()`) in-place updater.
- For local developer builds, update `/Applications/Agent Lite.app` **in-place** using `ditto "build/darwin-arm64/Agent Lite.app" "/Applications/Agent Lite.app"` (overlaying updated files inside the existing bundle) and relaunch cleanly.

Development overrides (environment):

- `AGENT_LITE_DATA=<dir>`: keep data, logs, Pi runtime and sessions in `<dir>` instead of `~/Library/Application Support/Agent Lite`.
- `AGENT_LITE_PI_BIN=<path>`: use this Pi binary instead of the app's own install. The version check still applies.
- `AGENT_LITE_FAKE=1`: the fake agent echoes prompts. It never reads the keychain.
- `AGENT_LITE_DEMO=cards|lite|stow|group|manage|agent`: opens three cards at launch in that state, to look at the real windows.
- `AL_SNAP=<dir> go test ./internal/shell -run TestSnapshots`: draws every surface to PNGs without windows, to compare with the prototype.

## Layout

| Package | What |
|---|---|
| `main.go` | Wiring: folders, keychain, the pinned Pi, the MCP server, `SYSTEM.md` and `mcp.json` |
| `internal/apps` | Todos, notes, reminders, timers, clipboard history, snippets, Today. Plain Go |
| `internal/quick` | Local answers: math, units, time zones, dates |
| `internal/capability` | The registry and the chip ranker |
| `internal/card` | Card schema v0 |
| `internal/bus` | Events and the context queue |
| `internal/agent` | The `Backend` interface and a fake; `agent/pi` is the Pi RPC client and supervisor |
| `internal/mcpserver` | The local MCP server and every tool |
| `internal/shell` | Tray, ball and petals, shortcuts, panel (`panel.go`, chips in `chips.go`, suggestions in `suggest.go`), Lite capsule (`lite.go`), the card frame and bodies (`cardframe.go`, `fragviews.go`), the dock, shelf, groups, piles and Manage (`cards.go`, `layout.go`, `piles.go`, `manage.go`), the trace (`trace.go`, `tracecards.go`), the agent on the cards (`agentfx.go`), the hint (`hint.go`), motion (`anim.go`), scheduler, clipboard watcher |
| `internal/macos` | purego shims: pasteboard change count, front app, window level, window bounds |
| `internal/theme` | The prototype's "Pieces" look: tokens, tones per app, fonts (Inter, Bricolage Grotesque, OFL), the four-dot mark |
| `spikes/` | `pimcp` (S3–S5) and `clipwatch` (S9, S10) |

## Rules

- **No reading the clipboard history.** The agent never gets a tool that
  reads it. Fragment summaries for the clipboard give counts only.
  `TestToolList` and `TestClipFragmentSummaryHasNoContent` guard this.
- **The API key** lives in the keychain only. It goes to Pi through the
  child's environment. It is never logged, written to a file, or shown.
- **Main thread.** Shell state is touched on the main thread only. From
  goroutines, use `s.onMain` or `win.Update`.
- **Keys.** A container whose siblings come and go needs a key (`c.Key(…)`),
  or the input after it loses focus. See the composer in `panel.go`.
- **Native calls from goroutines** go through `macos.pool`, which locks the
  OS thread until the autorelease pool drains (draining on another thread
  crashed the app within seconds). AppKit state such as the front app is
  read on the main thread (`mygo.RunOnMain`).
- **Look.** The prototype (`prototype/tags/`, and the live artifact) is
  the spec: sizes, colors and motion come from its CSS. Every view sets
  `theme.Pieces()`. Use the helpers in `shell/style.go`, one per prototype
  class (`btnEl`, `mini`, `iconBtn`, `field`, `tabs`, `seg`, `sw`, `kbd`,
  `lab`, `fine`, `cardBox`, `statusPill`), `toneOf(id)`, and the curves and
  poses in `anim.go` (`curveSpring` is the prototype's `--spring`), not
  stock widgets or ad-hoc colors.
- **Every tool goes through `BeforeTool`** (mcpserver). It names the card
  the tool touches (`toolInfo`), snapshots its items for Before → After,
  yields while the user's pointer is on that card, and marks the rows it
  wrote. A new app's tools need a case in `toolApp` and `snapshot`.
- **No screen calls without windows.** Tests run without an app; anything
  that asks `mygo.Screen` must check `s.panel == nil` first, or it blocks
  forever (see `cardArea`).
- **Idle views draw no frames.** Animate (`c.After`, `Loop`) only while
  something moves (a turn, a timer, the open capsule's ring); a view that
  always asks for frames also hangs `ui.Tester`, so the capsule's idle ring
  turns only with windows (`s.panel != nil`).
- **120Hz Alma-Grade Motion Standard (Lite / Chat / Workbench / Cards).**
  Every mode and interactive surface must deliver liquid 120fps desktop feel:
  1. **Zero full-window rebuilds during streaming or live steps.** Never call
     `s.invalidate()` or `s.onMain()` on `TextDelta`, `ThinkDelta`, silent
     `show_chips`, or 1s elapsed tickers — use `s.onMainNoInv()` + fine-grained
     per-message `ui.Signal`s driving native `markdown.Stream(textSig, doneSig, opts)`
     (`ByWord`, `CatchUp: 120ms`, `Fade: 220ms` live; `AtOnce`, `Fade: -1` when
     `s.panel == nil`).
  2. **Scroll rebuild immunity + velocity-preserving spring follow.** Persist
     `ui.ScrollState` with synchronous pre-mount `savedScrollY` /
     `restoringScroll` recovery (zero `y=0` flash on rebuild) and critically-damped
     spring `ScrollTo` (`300ms` on send / `240ms` on stream), yielding immediately
     on genuine upward user scroll, paired with soft top/bottom `ui.Mask` fades.
  3. **Tactile send & execution choreography.** Newly sent user bubbles use a
     one-shot 20° diagonal glossy shimmer sweep (`consoleRenderUserBubbleShimmer`,
     `200→720ms`, never replaying on history/rebuilds); active composers dim
     their static border and mount the 2-layer GPU orbiting glow ring
     (`consoleComposerSheen`, soft `Blur(5)` halo + jewel comet, `2.5s/rev`);
     Send↔Stop morphs in-place (`150ms EaseOut`).
  4. **Cushioned spring landings — never abrupt snaps.** Post-turn collapses,
     drawers, and step panels must pause briefly (`~380ms` breathing beat after
     `TurnDone`) and fold/settle with true spring physics (`style.Collapse(true)`
     + `ui.SpringOptions{Duration: ~540ms, Bounce: 0.18–0.22}` with no
     `ExitDuration`/`ExitEase` override) paired with graceful inner opacity/pose
     dissolve (`~240ms EaseInOut`).
  5. **Always verify live motion on real macOS recordings (`12–20fps` frames).**
     Headless `ui.Tester` cannot catch `s.panel != nil` rebuild leaks or feel;
     validate major motion changes with real screen captures before shipping.
- **Covered windows don't redraw.** Cards on the bottom layer under an app
  keep their last frame until they show again; screenshots of them are
  blank until then.
- **Windows that hide instead of closing** must let a quit through.
  `s.quitting` is set in `OnBeforeQuit`.
- **Testing.** Follow `../mygo-cloudmusic/AGENTS.md`: test behavior, not
  labels or defaults. Don't copy code from mygo-cloudmusic (AGPL).
- **Pins.** MyGo v1.0.0-beta.2, Pi 1.4.0, go-sdk v1.8.0. A new dependency version
  must be at least 7 days old.

## Release

macOS `arm64` releases are built, attested, and published by `.github/workflows/release.yml`.

### 1. Bump version
Update both files to the exact same semver (without a leading `v`) before tagging:
- `app/mygo.json` (`"version"`)
- `app/internal/control/protocol.go` (`AppVersion`)

The release workflow fails fast if these two files differ from each other or from the pushed `v*.*.*` tag.

### 2. Local build parity checks
Run from the repository root (with sibling `../pi-go` checked out so `replace pi-go => ../../pi-go` resolves):

```sh
./scripts/build-artifact-studio.sh --verify
./scripts/build-macos.sh
(cd app && go tool mygo vet . && CGO_ENABLED=0 go test ./... && go test -race ./internal/...)
```

To test an app bundle locally on macOS without resetting TCC permissions, use `./scripts/build-macos.sh --install` (which overlays `/Applications/Agent Lite.app` in-place via `ditto`).

### 3. Dry-run verification & cutting a release
- **Dry run before tagging:** Trigger **Actions → Release → Run workflow** (`workflow_dispatch`) to validate the `macos-latest` build, sibling `pi-go` checkout, DMG (`agent-lite-<version>-arm64.dmg`), CLI archive (`agent-lite-<version>-darwin-arm64.tar.gz`), and `checksums.txt` as downloadable workflow artifacts without creating a GitHub Release.
- **Publish a release:** Tag and push the release commit:
  ```sh
  git tag v0.10.2
  git push origin v0.10.2
  ```
- **Optional Developer ID signing:** Configure encrypted repository secrets `APPLE_SIGNING_CERT_P12_BASE64` and `APPLE_SIGNING_CERT_PASSWORD` (plus optional `APPLE_SIGNING_IDENTITY`). When omitted, CI falls back cleanly to ad-hoc signing.

### 4. Verify downloaded release assets
Download `agent-lite-<version>-arm64.dmg`, `agent-lite-<version>-darwin-arm64.tar.gz`, and `checksums.txt` into the same directory, then verify both SHA-256 integrity and SLSA build provenance:

```sh
shasum -a 256 -c checksums.txt
gh attestation verify agent-lite-<version>-arm64.dmg --repo ZunbaRan/agent-lite
gh attestation verify agent-lite-<version>-darwin-arm64.tar.gz --repo ZunbaRan/agent-lite
```

