# Agent Lite — Handoff

> **最新进度提示（2026-12-02）**：MVP 已完工并进入 V5 演进阶段，请直接阅读最新交接文档 **[HANDOFF_V5.md](./HANDOFF_V5.md)** 与 **[ROADMAP_V5.md](./ROADMAP_V5.md)**。以下内容为历史 MVP 启动基线留档。

> For the engineer or agent who builds the MVP. Read this first, then
> `MVP_PLAN.md`. Nothing has been built yet: this folder holds documents and a
> reference project only.

---

## 1. What this is, in five sentences

Agent Lite is a personal desktop agent with no main window. It lives in the
menu bar, a floating ball and a global shortcut, and opens a small floating chat
panel. Instead of listing its abilities in text, it shows **chips** (floating
buttons); chips open **fragments** (small floating windows, each one piece of
a future full app). It is built with MyGo (Go), uses Pi as the agent loop in a
child process, and calls the DeepSeek official API. The Go app runs a local MCP
server, and those MCP tools are how the agent shows chips and opens fragments.

## 2. Reading order

| File | What it is | Read |
|---|---|---|
| `HANDOFF.md` | This file: context, environment, first steps, rules | Fully |
| `MVP_PLAN.md` | Product + technical plan, contracts, milestones, metrics | Fully before writing code |
| `OPENLOOP_DESIGN.md` | Earlier framework-neutral architecture; the plan borrows its IDs, registry, surfaces, events, error style | §2, §3, §4, §10, §11 |
| `mygo-cloudmusic/` | A real MyGo app (music client). **Reference only** | See §5 |

## 3. Background and owner preferences

What the owner said, in their words where possible, and what follows from it:

- Traditional (especially B2B) apps need users to be "taught". Menus still give
  a feeling of "I can do this". A bare dialog box loses that: users don't know
  what to ask. → Chips and fragments exist to bring that feeling back without
  a full UI.
- Wants a very small entry: Mac status bar, Windows tray, a small floating
  window, opening a chat. An installer and a main interface will exist, but the
  main interface is **not designed now**.
- Capabilities should appear as floating button effects, including ones the
  agent's reply did not mention. Clicking one brings up its own floating
  window: "the multiple UIs from an entire page broken apart, only one or a few
  parts shown".
- Framework: MyGo. `mygo-cloudmusic` is given "as a concrete example to learn
  MyGo from", not as a template.
- Model: DeepSeek official.
- Agent foundation: asked to choose between DeepSeek Harness and Pi. Pi was
  chosen (reasons in `MVP_PLAN.md` §1.2).
- **The owner is at an early exploration stage, finds it hard to state
  requirements, and asked the planner to make the decisions.** Don't send back
  open product questions. Make a reasonable call, write it down in the plan's
  decision table with a one-line reason, and move on. Escalate only for the
  items in §10.

## 4. Environment (checked on the owner's machine, 2026-11-09)

| Item | Value |
|---|---|
| OS | macOS 27.0.1, Apple Silicon (arm64) |
| Go | 1.27.3 (MyGo needs 1.27.3+) |
| MyGo | v0.7.4 in the module cache: `/Users/lu/go/pkg/mod/github.com/egoist/mygo@v0.7.4` |
| Node | v24.21.0 via nvm |
| Pi | 1.4.0, global npm install, `pi` on PATH (`/Users/lu/.nvm/versions/node/v24.21.0/bin/pi`) |
| Pi docs (offline) | `$(npm root -g)/@earendil-works/pi-coding-agent/docs/` (`rpc.md`, `rpc-commands.md`, `json.md`, `mcp.md`, `configuration.md`, `extensions.md`) |
| Pi DeepSeek models | `deepseek/deepseek-v4-flash`, `deepseek/deepseek-v4-pro` (from `pi --list-models deepseek`) |
| Go MCP SDK | `github.com/modelcontextprotocol/go-sdk` — plan pins **v1.8.0** (released 2026-09-14). Not in the module cache yet |

**The owner uses Pi personally** (`~/.pi/agent` has their settings and
credentials). Never read from or write to `~/.pi`. Agent Lite always starts Pi
with `PI_CODING_AGENT_DIR` pointing at its own folder (plan §6.2).

## 5. Learning MyGo quickly

Start with the project's own skill and the framework docs. Then read the
reference app for real-world patterns.

1. **Skill:** `mygo-cloudmusic/.agents/skills/mygo-maintenance/SKILL.md`. Its
   rules apply to all native UI code here. In short:
   - Never store `*ui.Context` or elements in app state; store data and `ui.Handle`.
   - Give stateful widgets stable keys (`c.Key`).
   - Do slow work off the UI thread and publish with `Window.Update`.
   - No side effects in view code; views rebuild several times per event.
2. **MyGo docs:** `<mygo>/docs/`
   - `windows.md` → "Panels", "Flyouts", options table (`Transparent`, `AlwaysOnTop`, `SetIgnoreMouseEvents`, `SetVisibleOnAllWorkspaces`)
   - `launchers.md`: accessory app, single instance, panel, global shortcut
   - `menus.md`: tray icons
   - `ui/README.md`, `ui/layout.md`, `ui/motion.md`, `ui/markdown.md`, `ui/list.md`, `ui/testing.md`
   - `i18n.md`
3. **MyGo examples** (MIT, safe to copy from): `<mygo>/examples/`
   - `launcher/`: panel + global shortcut + accessory app
   - `menubar-flyout/`: tray icon opening a flyout
   - `markdown-chat/`: streaming Markdown chat list
   - `frameless/`, `vibrancy/`, `flyout/`
4. **Reference app** `mygo-cloudmusic/internal/app/`:
   - `tray.go`: tray icon, activation policy (Dock vs menu bar)
   - `desktop_lyrics.go`: transparent always-on-top window on all Spaces
   - `ui_notch.go`: a panel that passes clicks through except where the pointer is (pointer polling + `SetIgnoreMouseEvents`). This is the pattern for the chip layer (spike S2)
   - `helpers_test.go`, `*_test.go`: how UI tests are written with `ui.NewTester`
   - `AGENTS.md`: testing rules; adopt them for this project

**License rule:** `mygo-cloudmusic` is AGPL-3.0. Read it to learn, but do not
copy code from it. MyGo and its examples are MIT and can be copied.

## 6. First steps

### 6.1 Scaffold

```sh
cd /Users/lu/Documents/data/local/agent-lite
go run github.com/egoist/mygo/cmd/mygo@v0.7.4 init -template native app
cd app
# set module name to `agentlite` in go.mod if the template chose another
go tool mygo dev
```

Then:
- Create the folder layout from plan §6.6.
- Add `app/AGENTS.md` with the build/test commands (§8) and the testing rules
  adapted from `mygo-cloudmusic/AGENTS.md`.

### 6.2 Spikes (milestone M0): do these before building features

Run them in this order: cheapest first, and each one de-risks the next.
Record each result in `app/SPIKES.md`: question, what you did, result,
decision, and any change to `MVP_PLAN.md`.

**S3 — Pi + MCP (no UI needed)**

1. A tiny Go program starts an MCP server with `go-sdk` v1.8.0 over
   streamable HTTP on `127.0.0.1:<random port>`. It checks a bearer token and
   exposes one tool, `show_chips`, which logs its input.
2. Write a temporary agent dir with `mcp.json` (plan §6.2, `exposure: direct`)
   and a minimal `SYSTEM.md`.
3. Start `pi --mode rpc` with the flags from plan §6.2 and
   `PI_CODING_AGENT_DIR=<tmp>`. Send `get_state`, then a `prompt` asking it to
   show chips.
4. Pass if the model sees only `mcp__lite__show_chips` (no read/bash/edit/write)
   and calls it.
   - If MCP tools disappear with `--no-builtin-tools`, try
     `--tools 'mcp__lite__*'` instead.
   - If Pi fails to connect, try the SDK's stateless mode or the stateful
     default. Note which protocol version Pi negotiates.

**S5 — Latency.** With the S3 setup, measure the time from `prompt` to the first
`text_delta` and to `agent_settled`, over 10 runs, for thinking `low` and
`off`. Record the median and the worst run.

**S4 — Blocking confirm.** Add a tool that waits for stdin input (stand-in for
a confirm card) up to 120 s. Check that Pi waits, then gets "confirmed" or
"rejected by user". Check that `abort` during the wait cancels cleanly.

**S1 — Focus (MyGo UI).**
- Build a panel (`Panel: true`) with one button that opens a flyout
  (`NewFlyout{Parent: panel}`).
- Questions:
  1. Clicking the flyout must not hide the panel. Find a way to hide on
     "focus left the app" only, e.g. check in `OnBlur` whether any app window
     is focused.
  2. Can a flyout have a text input without closing (`Focusable`)?
  3. Does the app the user was in keep activation?
- Fallback if not: render fragments inside a wider panel window.

**S2 — Chip layer.**
- Make the panel window larger than its visible card, with a transparent
  margin. Draw 4 chips in the margin.
- Pass clicks through outside the chips, using the pointer-polling +
  `SetIgnoreMouseEvents` approach from `ui_notch.go`. Learn the approach; don't
  copy its code.
- Pass if a click in the margin reaches the app behind and chips respond
  without visible lag.
- Fallback: chips inside the card.

After M0, update `MVP_PLAN.md` where a spike changed something, then continue
with M1–M6 (plan §9). Each milestone has its own acceptance check.

## 7. Rules for the implementation

- **Contracts first.** Registry, MCP tools, card schema, `Fragment`, and
  `agent.Backend` are defined in plan §6.4 and §7. If one must change, change
  the plan in the same commit.
- **Chips come only from the registry.** The agent passes IDs; unknown IDs
  return an error the model can read and act on (expected shape, actual value,
  valid options).
- **Destructive agent actions block in the MCP handler** until the user
  confirms in a card. Cancel or timeout means nothing changes.
- **User actions in fragments never wait for the model.** Apply them directly,
  publish a bus event, and add it to the context queue (plan §7.6).
- **Keep the system prompt and tool list stable during a session**, so
  DeepSeek's prompt cache keeps hitting. Dynamic context goes into user
  messages.
- **RPC framing:** split Pi's stdout only on `\n`. Use
  `bufio.Reader.ReadBytes('\n')`; `bufio.Scanner`'s 64 KB default breaks on
  large records. Stderr is diagnostics only.
- **Secrets:** DeepSeek key in `mygo.Secrets` only. Pass it to Pi through the
  child's environment. Never log it, put it in a file, or show it in chat. The
  MCP token is random per launch and goes through the environment too.
- **Dependencies:** pin exact versions (MyGo v0.7.4, Pi 1.4.0, go-sdk v1.8.0).
  Any new dependency version must have been published at least 7 days earlier.
- **Tests:** follow `mygo-cloudmusic/AGENTS.md` (test behavior, not labels or
  defaults). UI tests use `ui.NewTester` with a fake `agent.Backend`. Live
  DeepSeek tests skip unless `LIVE` is set.
- **Don't modify** `mygo-cloudmusic/`, `OPENLOOP_DESIGN.md`, or anything in `~/.pi`.
- **Git:** `agent-lite/` is not a git repository yet (only `mygo-cloudmusic/`
  is). Initialize `app/` as its own repo when scaffolding. Don't push anywhere
  without the owner's approval.

## 8. Commands

```sh
cd /Users/lu/Documents/data/local/agent-lite/app
go tool mygo dev                 # run in dev mode
go tool mygo vet .               # stored build values, goroutine captures
CGO_ENABLED=0 go test ./...      # all tests
go test ./internal/... -count=5  # new UI tests must be stable
LIVE=1 go test ./internal/agent/...   # live DeepSeek tests (needs key in env for tests only)
GOOS=windows go build ./...      # Windows must compile
go tool mygo build               # package into build/
```

## 9. Known unknowns and traps

| Item | Status |
|---|---|
| Panel blur vs. own flyouts | Unknown → S1 |
| Click-through margin performance | Unknown → S2 |
| Pi `--no-builtin-tools` keeps MCP tools | Expected from `pi --help` ("keep extension/custom tools"); verify in S3. Don't pass `--no-extensions`: MCP support is a built-in extension |
| Go SDK v1.8 protocol vs. Pi's MCP client | Unknown → S3. The SDK negotiates down to `2025-11-25` in stateful mode |
| MCP timeout for confirm waits | `mcp.json` `timeout: 300` (seconds); progress notifications reset it. Verify in S4 |
| `extension_ui_request` dialogs | Not used in the MVP. Pi prints these only if an extension asks; the client should reply `cancelled: true` to any it doesn't expect, or Pi waits |
| Exact RPC event fields | Confirm against `rpc-types.ts` / `json.md` before writing the parser |
| `Tray.SetTitle` badge | macOS shows text next to the icon; keep it short (a number) |
| Global shortcut taken | `Register` returns an error; show it in Settings and offer another |

## 10. When to ask the owner

Ask only for:

- a DeepSeek API key, entered by the owner in the app's setup card;
- anything that sends data off the machine other than DeepSeek API calls;
- pushing code to a remote, or sharing builds outside the owner;
- recruiting the five testers for the M6 user test.

Make every other call yourself and log it in the plan's decision table
(`MVP_PLAN.md` §1.2) with a one-line reason.

## 11. Definition of done for the MVP

- Milestones M0–M5 pass their acceptance checks (plan §9).
- `go tool mygo vet .`, `CGO_ENABLED=0 go test ./...` and `GOOS=windows go build ./...` pass.
- `app/SPIKES.md` holds all five spike results, and `MVP_PLAN.md` is updated to match what was built.
- An internal build runs on a clean macOS user account with Node + Pi 1.4.0
  installed. It shows the setup card on first run and works after a key is entered.
- The M6 test kit is ready: the tester script (plan §11.2) and a way to export
  `usage.jsonl` from a tester's machine.
