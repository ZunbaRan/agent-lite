# Agent Lite app — notes for contributors

The plan is `../MVP_PLAN.md`; spike results are in `SPIKES.md`.

## Commands

`app/go.mod` resolves the local `pi-go` dependency via `replace pi-go => ../../pi-go`, so check out `ZunbaRan/pi-go` as a sibling directory next to `agent-lite/` (i.e. `../pi-go` from the repo root) before running build, vet, or test commands.

```sh
go tool mygo dev                      # run in dev mode
AGENT_LITE_FAKE=1 go tool mygo dev    # run the UI with a fake agent (no key, no Pi)
../scripts/build-artifact-studio.sh --verify  # verify 7 Studio editors < 900 KB & zero bloat (or ./scripts/build-artifact-studio.sh --verify from repo root)
go tool mygo vet .                    # stored build values, goroutine captures
CGO_ENABLED=0 go build ./...          # full native build
CGO_ENABLED=0 go test ./...           # all tests
CGO_ENABLED=0 go test -v -run TestCoreMCPSchemaBudget ./internal/mcpserver
CGO_ENABLED=0 go test ./internal/mcpserver ./internal/agent/... ./internal/botcoord/... ./internal/botpool/... ./internal/botroom/... ./internal/botroster/... ./internal/memory/... ./internal/modules/...  # Linux CI core package tests
CGO_ENABLED=0 go test -v -run "TestMachineIdentitySetupAnd3x3RoutingGuards|TestBoardMultiBotUIAndLiveControlBridgeParity" ./internal/shell  # macOS CI shell regression tests
go test -race ./internal/...          # race checks
go test ./internal/shell -count=5     # UI tests must be stable
PI_BIN=<path to pinned pi> go test ./internal/agent/pi   # real Pi against a fake model on 127.0.0.1
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...   # Windows amd64 cross-compile must succeed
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

## Product Modes & Session Personas

Agent Lite separates **3 top-level Shell window tiers** from **3 core conversation/execution modes** (plus domain **Modules**):

1. **3 Shell Window Tiers** (`unified_state.go`, stepped via `⌘E` while sharing one engine and live draft):
   - **`Lite` (`ModeLite`, L1)**: Edge floating ball, hover petal menu, single-line capsule input, and transient `<= 420px` reply cards.
   - **`Chat` (`ModeChat`, L2)**: Compact floating IM window with bottom skill chips.
   - **`Board` (`ModeBoard` / `Console`, L3)**: Full desktop workspace, complemented by torn-out **`400×640` Floating Cards** (all 19 Settings tabs, modules, notes, sessions, and artifact sub-blocks operate as standalone vertical mini-apps even when `Board` is closed, switching live at `768px` between compact drill-down / dedicated mobile shells and desktop split views).
2. **3 Core Conversation / Execution Modes**:
   - **`Muse` Mode (`main` + `side` / Side Task)**: Personal thinking partner, long-term memory companion, and selection-anchored side-chat (`BTW`) branching.
   - **`Bot` Mode (`Grok Bot` style: `main` + `bot` + `bot_group`)**: Persona-driven assistants and multi-bot rooms with sharded memory, animated mascot stage (`bot_mascot*.go`), buffered `"正在输入…"` IM bubble delivery, stickers, and Apple Messages spring-bubble scroll inertia (`imSpringScrollEngine`).
   - **Amphibious Main Chat (`main`)**: **Main Chat is simultaneously both `Bot` Mode and `Muse` Mode** — carrying the chief Bot's persona/IM bubble presence while serving as the user's global Muse companion with ambient capture and Side Task branching.
   - **`Workbench` Mode (`workbench`)**: Borderless prose-and-code execution workspace (collapsible thinking/tool timeline, right-pane Git Diff & deliverable preview, embedded PTY terminal, Local / Git Worktree / Cloud Sandbox Runner). Uses Alma-grade streaming (`wb_alma_stream.go`): adaptive inter-burst word/CJK pacing (`wbAdaptivePacer`), `300ms` GPU word fade, `500ms` `4px` calm structural block appear, live height floor anti-jitter (`wbHeightFloor`), zero-cut-off post-`TurnDone` tail settle (no elastic jelly bounce on Workbench prose), and `500ms` critically-damped `C^1` velocity-preserving smooth follow-scroll (`wbSmoothScroller`).
3. **Module Workspaces (Extra Domain-Optimal Modes)**:
   - `Artifacts Studio` (`Docs`, `Slides`, `Sheets`, `Design`, `Canvas`, `Whiteboard`), `Artifacts Builder` (`React + SQLite` micro-apps), `Intelligent UI` (`Readex` split `<Lab>` simulator + Q&A stack), `Projects`, `Feed`, `Calendar`, etc.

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
| `internal/shell` | Tray, ball and petals, shortcuts, panel (`panel.go`, chips in `chips.go`, suggestions in `suggest.go`), Lite capsule (`lite.go`), the card frame and bodies (`cardframe.go`, `fragviews.go`), the dock, shelf, groups, piles and Manage (`cards.go`, `layout.go`, `piles.go`, `manage.go`), the trace (`trace.go`, `tracecards.go`), the agent on the cards (`agentfx.go`), the hint (`hint.go`), the Bots' characters (`bot_mascot.go` poses, `bot_mascot_paint.go` drawings, `bot_mascot_stage.go` preview, picker and palette), motion (`anim.go`), scheduler, clipboard watcher |
| `internal/macos` | purego shims: pasteboard change count, front app, window level, window bounds |
| `internal/theme` | The prototype's "Pieces" look: tokens, tones per app, fonts (Inter, Bricolage Grotesque, OFL), the brand mark (the same geometry as `../scripts/gen-icon.swift`, which draws the app icon) |
| `spikes/` | `pimcp` (S3–S5) and `clipwatch` (S9, S10) |

## Rules

- **Mandatory macOS + Windows Dual-Platform Parity (CRITICAL).**
  Agent Lite Desktop Client and CLI support **macOS (`darwin/arm64`) and Windows (`windows/amd64`)** synchronously (`CGO_ENABLED=0` on both):
  1. Never hardcode `exec.Command("open", ...)`, `/bin/sh`, `/bin/zsh`, or `/usr/bin/sips` in shared packages — use `openExternalURL` / `openLocalPath` / `revealInFileManager` (`internal/shell/osopen.go`), pure-Go image codecs, and PowerShell/`cmd.exe` branches on Windows.
  2. Every `_darwin.go` / `_unix.go` platform capability (`internal/ptyterm`, `internal/macos`, `internal/sandboxrun`, `internal/modules/supervisor`, `internal/shell/disk_*`) must have a matching `_windows.go` implementation (`ConPTY`, Win32/GDI via `golang.org/x/sys/windows`, `taskkill /T /F`, `GetDiskFreeSpaceEx`).
  3. Always use `filepath.Join` for filesystem paths and run `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` alongside `go tool mygo vet .` before finishing any task.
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
- **Settings keeps the 18-page IA layout with Quiet-M3E visual style.** Settings pages (`settings_alma_shell.go`,
  `settings_alma_pages.go`, `settings_alma_kit.go`) keep the 2-column navigation + grouped card layout (`sGroup`, `sRow`, `sgCard`, `sgSection`), while all controls (`consolePrimaryBtn`, `consoleQuietBtn`, `consoleToggleSwitch`, `consoleSegmented`, `consoleInputStyle`, `mgBtn`, `sgSwitch`, `sgTabStrip`, `sgChip`) render Agent Lite's Quiet-M3E tokens (capsule `Radius(999)` pills/buttons/segments, MD3 Slate switches, `lk.ROuter` 16px cards, and borderless filled `lk.Field` inputs). The 扩展 view is retired: `openExtensionsTab` and `cViewExtensions` redirect to the matching Settings page.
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
- **No push-down creation forms.** A "+ 新…" / "+ 添加…" button never draws
  its form into the page's flow above the list. It opens a dialog card
  (`s.consoleModalDialog` in `modal_dialog.go`: scrim, ×, 取消, Esc, drawn with
  Quiet-M3E capsule buttons and filled `lk.Field` inputs) or the view's side inspector where it has one (the calendar's
  new event, the Bots detail pane). The button keeps its label while the form
  is open. A view's root is a host (`s.consoleModalRoot(key, root, body)`, with
  `modalHostStyle()`); a dialog asked for outside every host, as in a floating
  card's `lookDynamic` body, is drawn over the window. A new form's open flag
  goes in `creationModalFlags`, so that Esc and a view switch close it.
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

