# Agent Lite — MVP Plan

> Status: planner-owned baseline, ready to build. Product and technical plan for
> the first buildable version. Builds on `OPENLOOP_DESIGN.md` (architecture
> ideas) and uses `mygo-cloudmusic/` only as a reference for how a MyGo app is
> written. The owner asked the planner to make the product calls at this early
> stage; every decision below is revisited at the M6 review, using test data.
> Implementation starts from `HANDOFF.md`.
>
> 2026-11-10: feature set widened with everyday features (§5.8): clipboard
> history, better todos, timers and focus, snippets, quick answers, Today, and
> more text actions. Contract review and the other prototype-only features are
> not in the MVP.

---

## 1. Decisions

### 1.1 Given by the owner

| Topic | Decision |
|---|---|
| Desktop framework | MyGo (Go, native UI drawn by MyGo; web views only where needed later) |
| Entry points | Menu-bar / tray icon and a floating window. An installer and a main window will exist eventually; the main window is not designed now |
| Core interaction | Floating chat panel; capabilities shown as floating chips; chips open floating fragments ("a page broken into pieces") |
| Model | DeepSeek official API |
| Agent foundation | Chosen between Pi and DeepSeek Harness → Pi (see 1.2) |
| MVP features (2026-11-10) | Todos and clipboard history are in; contract review is out; the planner picks the other everyday features |

### 1.2 Made by the planner

| Topic | Decision | Why |
|---|---|---|
| Agent foundation | Pi (`@earendil-works/pi-coding-agent`, pinned 1.4.0), child process in RPC mode | Streams token deltas (DSH's ACP does not), stable 1.x, small surface. DSH is in developer preview |
| Model defaults | `deepseek` provider, `deepseek-v4-flash`, thinking `low`; `deepseek-v4-pro` selectable | Flash for speed; `low` rather than `off` to keep tool calls (`show_chips`) reliable. Re-check after spike S5 |
| Agent ↔ UI contract | The Go app hosts a local MCP server (Go MCP SDK, pinned v1.8.0); the agent drives chips and fragments through MCP tools | Tools run in Go next to the UI; works with Pi now and DSH/ACP later |
| Swappability | Agent behind a Go `agent.Backend` interface | A DeepSeek Harness (ACP) adapter can be added without UI changes |
| MVP capabilities | Local personal apps: todos, notes, reminders, text tools, plus the everyday set in §5.8 (clipboard history, timers and focus, snippets, quick answers, Today) | Tests the interaction model without integration cost (§2), and gives testers a reason to open it every day (H4) |
| Clipboard and the model | The history stays on the Mac. The agent sees an item only when the user attaches it; it has no tool to read the history | Same rule as the clipboard chips; reading the history from the agent waits for the owner's answer on sending content off the machine (v3 design §1.6) |
| Browser and desktop use | After the MVP (M7), not in it | Needs spikes S6–S8 and the owner's answer on page and app content (v3 design §1.6) |
| Fragments (2026-11-10, S1) | MyGo panels placed beside the chat panel, not `NewFlyout`s | A focusable flyout closes when the panel is clicked; a non-focusable one can't take text. Panels can do both without activating the app |
| Chips (2026-11-10, S2) | A rail inside the card, above the input | The fallback; removes click-through polling from the MVP. Revisit after the user test |
| Prototype v3/v4 shell | **Changed 2026-11-10 (owner):** the MVP ships Lite mode, the dock (Tidy, Stack, By group, Manage, Stow/Restore, Close all), the shelf, groups and up to 12 cards, as PROTOTYPE_V3/V4 list for the MVP. Cards stay when the panel closes. Also in (owner, later the same day): the ball opens the capsule on top and puts the cards out on the bottom layer (desktop icon level + 1), with Tidy making room around app windows; the dock, the shelf and the ball's petals stay on top. **2026-11-10 (owner: "develop the app completely according to the prototype"):** the shell now follows the prototype's markup and CSS: the panel (header with trace, new chat and settings icons; "Morning." greeting; status line; suggestions with ghost completion over the composer), chips floating under the panel, the Lite capsule and cards, the card frame (grip, id line, round close, resize grip, 3D hinge), the cards' bodies (tabs with counts, tomato checkboxes, trash on hover, notes, reminders with Snooze/Cancel), Settings as setting rows, the trace (Trace, Tools & hooks, Detail, Before → After, from Pi's thinking, tool arguments and results), the agent on the cards (ring, badge, its own pointer, lime and tomato rows, yield while the pointer is on the card, `before_tool · yield` in the trace), Manage as a sheet with lanes, drag between groups, renaming and new groups, pile labels with Next and Spread, auto By group at 8 cards, Stack tape, the hint pill, the ball's wobble and waves. Still out: contract review (9–10), building apps (11) and the browser and desktop hands (15–16), which need the owner's decision on sending documents, pages and app contents to DeepSeek; the petals show Today and Clipboard in their place. Also still later: free-placement homes and piles making room around apps | The owner found the build missing what the prototype shows |
| UI language | English strings first; Chinese strings before the M6 user test | The agent already replies in the user's language |
| App identifier | `dev.agentlite.app` | Working name; change before any public release |
| Working name | "Agent Lite" | Matches the folder; rename later |
| Platform | macOS first. Windows only has to compile | The owner's machine and the fastest test loop; Windows tray/flyout behavior differs and is not what the MVP tests |
| Floating ball | On by default, can be turned off from the tray menu | H1 needs a visible entry point; the usage log shows whether people use it |
| Global shortcut | `Alt+Shift+Space` (Option-Shift-Space), configurable | `Ctrl+Space` and `Ctrl+Option+Space` switch input sources on macOS (important for Chinese input); `Option+Space` is taken by other launchers |
| UI language | Follows the system locale: Simplified Chinese and English. The agent replies in the user's language | Likely testers are Chinese speakers; MyGo has i18n support; the MVP has few strings |
| First B2B integration (after the MVP) | Feishu (approvals + tasks) | The owner already works in Feishu, and its OpenAPI covers approval and task flows |

---

## 2. What the MVP must prove

The MVP is an experiment. It is done when these three hypotheses are answered,
whether the answer is yes or no.

| # | Hypothesis | How we know |
|---|---|---|
| H1 | A small entry with chips beats a blank chat box: users start tasks from chips without being told what the agent can do | Share of sessions started from a chip; first-input observations in user tests |
| H2 | Floating fragments feel like usable "pieces of an app", not clutter | Fragment open → action rate; manual closes; user feedback |
| H3 | The stack is viable: MyGo panels + Pi RPC + DeepSeek + MCP UI tools are fast and stable enough | Panel show time, time to first token, tool error rate, crash/restart count |
| H4 | Small everyday features bring people back on most days, and the agent makes them better than the plain versions | Active days per tester in the test week; which features they used; share of uses that went through the agent |

### Why personal, local capabilities first

The long-term target includes B2B systems (CRM, approvals). The MVP uses small
local apps (todos, notes, reminders, text tools) instead, because they:

- need no third-party integration or credentials, so all effort goes into the interaction model;
- still cover every pattern the B2B case needs: a list to look at, a write
  action, a destructive action that needs confirmation, and a proactive push.

The first real B2B integration is the step after the MVP (see §13).

---

## 3. Scope

### In scope

- macOS as the only tested platform; the Windows build must compile.
- UI strings in Simplified Chinese and English (system locale).
- Tray icon with badge, floating ball, global shortcut.
- Floating chat panel with streaming replies (Markdown), stop, new chat.
- Capability registry and chips (from a local ranker and from the agent).
- Fragments as floating windows attached to the chat panel (max 2 open).
- Inline cards in the chat (results, confirmations, setup).
- Builtin apps: Catalog, Todos, Notes, Reminders with timers, Clipboard history,
  Snippets, Text tools, Today; plus Settings as a fragment.
- Quick answers (math, units, time zones, dates) computed locally, without the model.
- Watching the clipboard locally for the history (§5.8), with pause and an app exclude list.
- Host-side confirmation for destructive agent actions.
- Local reminders that push (notification + badge + chip).
- Local, content-free usage log for the metrics in §11.

### Out of scope (explicitly)

- The main window / workbench boards (OpenLoop §9).
- Third-party packs, MCP Apps, sandboxed web view lane, agent-generated HTML.
- Linux; running or testing on Windows (it only has to compile).
- Cloud sync, accounts, multi-user, telemetry upload.
- Voice input, screen/context capture (OCR included), reading other apps'
  content. The one exception is the clipboard history: what the user copies, kept locally.
- Browser and desktop use (agent-browser, agent-desktop): M7, after the MVP.
- Calendar, file search, currency conversion (needs live rates).
- Pinning fragments as standalone windows (stretch goal, see §6.5).
- Bundling Node and Pi into an installer (MVP targets internal testers with Pi installed; see §10).

---

## 4. Users and core scenarios

**Primary user (MVP):** a knowledge worker on a Mac who keeps light personal
tasks, notes and reminders, and often rewrites short texts.

**Scenarios the MVP must handle end to end:**

1. **First open, no instructions.** The user clicks the tray icon. Chips are
   already visible. The user clicks one and gets a useful result without typing.
2. **"hello".** The agent replies with one short line and adds chips for
   capabilities it did not mention.
3. **Look and act.** "What do I have to do today?" → a Todos fragment slides out
   next to the panel; the user ticks items off in the fragment; the agent knows
   about it on the next turn.
4. **Destructive action.** "Delete all finished todos" → a confirm card in the
   chat shows exactly what will be deleted; nothing happens until the user
   confirms.
5. **Proactive push.** A reminder fires → system notification, tray badge,
   ball pulse; next panel open shows the reminder as the first chip.
6. **Text tool.** User copies a paragraph, clicks the chip "Rewrite clipboard
   text" → result card with a Copy button.
7. **Copy, then act.** User copies a meeting summary in any app and opens the
   panel. The first chip is "Make todos from copied text (5 lines)". One click
   → 5 todos, one result card with Undo all.
8. **Find it again.** "Where's the tracking number I copied this morning?" →
   the Clipboard fragment opens already searched ("3 matches"); the user clicks
   one to copy it. The agent never sees the items.
9. **Focus.** "25 minutes on the report" → a countdown card and a ring on the
   ball; when it ends, a notification and the chip "Log what you did".
10. **Quick answer.** User types "3pm Tokyo in Beijing" in the Lite input; the
    answer shows before Enter, and Enter copies it.

---

## 5. Product specification

### 5.1 Entry points

| Entry | Behavior |
|---|---|
| Tray icon | Click toggles the chat panel under the icon. Right-click: menu (New chat, Settings, Floating ball on/off, Quit). Badge = due reminders + overdue todos (macOS: tray title text; Windows: icon variant with a dot) |
| Floating ball | Small round window, always on top, on every Space, draggable, remembers position. Click opens the panel next to the ball. Shows the same badge. Pulses once when a reminder fires. On by default, can be turned off |
| Global shortcut | Default `Alt+Shift+Space` (configurable; tell the user when registration fails). Toggles the panel on the display under the pointer |

The app runs without a Dock icon (accessory app) and once only (single instance).

### 5.2 Chat panel

- Size about 400 × 560, frameless, rounded, system material (vibrancy).
- Layout, top to bottom:
  1. Header: agent status (ready / thinking / offline), New chat, Settings.
  2. Message list: user messages, streamed agent replies (Markdown), inline cards.
  3. Chip rail (see 5.3).
  4. Input with Send / Stop.
- Opens instantly (window is created hidden at launch and only shown/hidden).
- Hides on Escape, on the shortcut, on a tray click, and when focus leaves
  the app entirely. It must **not** hide when focus moves to one of its own
  fragments (spike S1).
- Never takes activation from the app the user was in (MyGo panel behavior).

### 5.3 Chips

**Two sources, one registry:**

| Source | When | Latency |
|---|---|---|
| Ranker (Go, deterministic) | Every time the panel opens, and after each turn | Instant, on first frame |
| Agent (`show_chips` tool) | During a reply | After the tool call arrives |

Agent chips replace ranker chips for that turn. If the agent sends none, the
ranker's chips stay. Chips can never be empty or invalid.

**Ranker order (max 4 chips):**

1. Due/overdue items (reminders due, overdue todos): "2 overdue todos".
2. Time of day: morning "Plan my day", evening "Review today".
3. Recently used capabilities.
4. One discovery slot: a capability this user has never used. This slot is
   what teaches the product.

**Chip rules:**

- Labels describe a task with parameters filled in ("Review 3 open todos"), not a feature name ("Todos").
- Two kinds, visually different:
  - **open**: opens a fragment directly, without a model round trip;
  - **ask**: sends a prepared prompt to the agent.
- Chips appear with a short staggered emerge animation (about 150–200 ms total)
  and fade when the conversation moves on. Respect the system "reduce motion" setting.
- Keyboard: Tab reaches chips, Enter activates.

**Where chips render (spike S2):**

- Target: in a transparent margin around the chat card, so they visibly
  "float out" of it. The panel window is larger than the card; transparent
  areas pass clicks through, using the pointer-polling approach that
  `mygo-cloudmusic/internal/app/ui_notch.go` uses.
- Fallback if S2 fails: a chip rail inside the card, above the input.

### 5.4 Fragments

A fragment is a small floating window that shows one object and one job.

| Fragment | ID | Shows | Actions |
|---|---|---|---|
| Catalog | `builtin:catalog` | All capabilities grouped by app, searchable | Click → open or ask |
| Todos | `todo:list` | Open / today / done filters | Tick, add (one-line input), delete (with undo toast) |
| Notes | `note:list` | Recent notes, search results | Open note, copy, delete (undo toast) |
| Reminders | `reminder:list` | Upcoming reminders | Cancel (undo toast), snooze |
| Clipboard | `clip:history` | Copied items, newest first; search; All / Text / Links / Images / Files / Pinned | Click copies; Pin, Save as note, Save as snippet, Ask, Delete (undo toast); Clear history (confirm) |
| Timers | `timer:list` | Running timers and focus sessions with time left | Pause, +5 min, Stop |
| Snippets | `snippet:list` | Saved texts, searchable | Click copies (fills placeholders first), add, edit, delete (undo toast) |
| Today | `today:brief` | Overdue and due-today todos, today's reminders, running timers, carried over from yesterday | Plan my day (ask), Focus on the first one, move open items to tomorrow |
| Settings | `builtin:settings` | API key status, model, shortcut, floating ball, launch at login, clipboard history (pause, exclude list, clear), Today on/off | Edit |

Rules:

- Small panels beside the chat panel's right edge, flipping to the left when
  there is no room. They follow the panel when it moves and hide with it
  (spike S1: panels, not flyouts).
- At most 2 open; opening a third closes the oldest.
- One level of drill-down at most (list → item). Anything deeper is out of scope.
- Every fragment action is applied directly by the host (no model round trip)
  and recorded as an event the agent sees on its next turn (§7.6).
- A broken fragment shows an error placeholder with Retry; it never closes the panel.

### 5.5 Inline cards

Cards are rendered in the message list from a small declarative schema (§7.4):

- **Result card**: e.g. rewritten text with Copy, a created todo with Undo.
- **Confirm card**: lists exactly what an agent action will change; Confirm / Cancel.
- **Setup card**: first run (no API key, Pi missing), agent offline with Restart.

### 5.6 First run

1. No API key → setup card with a secure input; key stored in the OS keychain.
2. Pi not found on PATH or wrong version → setup card with the install command.
3. After setup, the ranker shows starter chips: "What can you do?", "Add a todo",
   "Remind me in 10 minutes", "Clipboard history".

### 5.7 States to design

Empty, agent thinking (before first token), streaming, tool running (subtle
status line: "Opening Todos…"), error (provider/network), agent offline
(process died), no API key, rate limited.

### 5.8 Everyday features

Small features on top of the core apps, each useful on most days. They work
without the network except where the agent is involved, and reuse the patterns
above (fragment, card, chip, confirm, push).

#### Clipboard history (`clip:*`)

- **Capture.** The host checks the pasteboard change count every 500 ms and
  saves each new item: plain text, links, images (longest side capped at
  2048 px) and file references (paths only, not the files).
- **Never saved:**
  - items marked concealed, transient or auto-generated (the `org.nspasteboard.*` types password managers set);
  - anything copied while the front app is on the exclude list (default: password managers and Keychain Access; editable in Settings);
  - anything while history is paused (tray menu → Pause clipboard history: 1 hour or until resumed).
- **Limits.** 500 items or 30 days, whichever comes first. Pinned items are
  kept. Copying something already in the history moves it to the top instead
  of adding a duplicate.
- **Fragment.** See §5.4. Clicking an item copies it again.
- **Copy, then act.** When something was copied in the last 2 minutes and the
  panel opens, the ranker's first chip acts on it. The host reads the item
  locally to pick the label:
  - several lines → "Make todos from copied text (5 lines)"
  - a link → "Save copied link as note"
  - another language → "Translate copied text"
  - anything else → "Rewrite copied text"
- **What the agent sees.** Only items the user attaches (Ask, drag into the
  chat, or a chip on that item). It can open the fragment with a search; the
  host searches locally and tells the agent only the count ("3 matches"). It
  can put text on the clipboard (`clip_copy`). There is no tool to read the
  history; that waits for the owner's answer on sending content off the
  machine (v3 design §1.6).
- Windows: compiles with a stub watcher.

#### Todos, more useful

- Due dates and times in quick add, parsed locally for common forms
  ("tomorrow 4pm", "周五", "in 2 hours"). Anything else goes to the agent.
- **Make todos from this**, on any text: a clipboard item, a note, or typed
  text. The agent splits it and calls `todo_add` once with every item. One
  result card with Undo all.
- **Reschedule** with `todo_update` ("move everything overdue to tomorrow").
  It isn't destructive, so there is no confirm, but the result card has Undo.
- Today filter: overdue, then due today, then no date.

#### Timers and focus (`timer:*`, part of Reminders)

- "10 minutes", "25-minute focus on the report", "tea in 4 minutes". A small
  countdown card opens and the floating ball shows a progress ring.
- Focus sessions default to 25 minutes, then offer a 5-minute break. When one
  ends: a notification, a ball pulse, and the chip "Log what you did", which
  saves a note named after the timer.
- The card has Pause, +5 min and Stop. Several timers can run; the ball shows
  the one ending first.
- Timers survive an app restart (the end time is stored).

#### Snippets (`snippet:*`)

- Saved texts you paste often: address, bank details, signature, standard
  replies. Click to copy.
- Made by hand, from a clipboard item ("Save as snippet"), or by the agent
  (`snippet_add`).
- Placeholders in braces (`Hi {name}, …`). Clicking asks for each value
  inline before copying. The agent fills them when asked ("reply to Wang
  with the delivery snippet").

#### Quick answers (no model)

- While the user types in the panel or the Lite input, a local parser looks for:
  - math and percentages (`1280*0.85`, `15% of 340`);
  - units: length, weight, temperature, volume, area, speed, data size (`5 ft in cm`, `72F`);
  - time zones (`3pm Tokyo in Beijing`, `伦敦现在几点`);
  - dates (`days until Dec 25`, `today + 45 days`, `what day is 2027-03-01`).
- A match shows the answer above the input before Enter. Enter copies it;
  Tab sends the text to the agent instead.
- Nothing leaves the machine. Currency is left out because it needs live rates.
- The same parser is the `quick_calc` tool, so the agent never does math in its head.

#### Today (`today:*`)

- **Brief.** The first panel open after 6:00 shows the Today card: overdue
  and due-today todos, today's reminders, running timers, and what carried
  over from yesterday. It is built locally, so it appears at once. Buttons:
  "Plan my day" (asks the agent) and "Focus on the first one" (a 25-minute
  timer named after that todo).
- **Review.** After 18:00 the ranker offers "Review today": what got done,
  what is still open, and one tap to move the open items to tomorrow.
- Either one can be turned off in Settings.

#### More text actions

The same flow as "Rewrite clipboard text" (source → prompt → result card with
Copy), with more actions: Rewrite, Shorter, More formal, Friendlier, Fix
spelling and grammar, Translate (Chinese ↔ English by default), Summarize,
Draft a reply, Make todos. The source is a clipboard item, a note, or typed
text. Result cards add "Save as note" and, for lists, "Add as todos".

**Cut order if the schedule slips:** snippet placeholders → Today review →
images in clipboard history → time zones and dates in quick answers → snippets.


---

## 6. Technical architecture

### 6.1 Processes

```
┌──────────────────────────── Agent Lite (MyGo, Go) ────────────────────────────┐
│  shell: tray · ball · shortcut · chat panel · chip layer · fragment windows     │
│  chat model ── capability registry + ranker ── apps (todo, notes, reminders…)   │
│  event bus ── store (JSON files)                                                │
│  agent.Backend (pi adapter) ── MCP server (HTTP, 127.0.0.1:<random>, token)    │
└───────────────┬──────────────────────────────────────────▲──────────────────────┘
       stdin/stdout JSONL (RPC)                      MCP tool calls (HTTP)
                ▼                                           │
        ┌──────────────── pi --mode rpc (Node child process) ──────────────┐
        │  agent loop · session files · MCP client ──────────────────────────┘
        │  DeepSeek provider ───────────► api.deepseek.com
        └────────────────────────────────────────────────────────────────────┘
```

- One long-lived Pi process, started at app launch so the first prompt is warm.
- A supervisor restarts it on crash with backoff and shows "Agent offline" in
  the panel header when it is down.
- The MCP server lives inside the Go process. Pi connects to it as a normal
  streamable-HTTP MCP server, so tools run in Go with direct access to the UI.

### 6.2 Pi launch

The app owns a private Pi agent directory so the user's own Pi setup
(`~/.pi/agent`, `AGENTS.md` files, skills, MCP servers) never leaks in.

```
env:
  PI_CODING_AGENT_DIR = <userData>/pi-agent       # SYSTEM.md, mcp.json, settings.json
  DEEPSEEK_API_KEY    = <from OS keychain>        # passed to the child only, never logged
  LITE_MCP_TOKEN      = <random per launch>

pi --mode rpc
   --provider deepseek --model deepseek-v4-flash --thinking low
   --no-builtin-tools          # no read/bash/edit/write; MCP tools stay
   --no-context-files --no-skills --no-prompt-templates --no-themes
   --session-dir <userData>/sessions
   --offline                   # no startup network work (catalog refresh)
```

Notes:

- Do **not** pass `--no-extensions`: Pi's MCP support is a built-in extension
  (verify in spike S3).
- `<userData>/pi-agent/mcp.json` is written by the app at every launch:

```json
{
  "autoEnableCodemode": false,
  "mcpServers": {
    "lite": {
      "url": "http://127.0.0.1:<port>/mcp",
      "headers": { "Authorization": "Bearer ${LITE_MCP_TOKEN}" },
      "exposure": "direct",
      "timeout": 300,
      "description": "Agent Lite UI and personal apps"
    }
  }
}
```

  `exposure: direct` declares the tools to the model like built-ins (no tool
  search). The long `timeout` covers tools that wait for a user confirmation.
  The token is only expanded from the environment, so it is never written to disk.
- `<userData>/pi-agent/SYSTEM.md` replaces Pi's coding-agent prompt (draft in Appendix A).
- Pin the Pi version (1.4.0) and check it at startup.
- **App-owned Pi install.** The app runs its own copy, never the global `pi`:
  `npm install --prefix <userData>/pi-runtime @earendil-works/pi-coding-agent@1.4.0`
  (done by the setup card on first run; the MVP still needs Node on PATH).
  It launches `<userData>/pi-runtime/node_modules/.bin/pi`. Reason: the global
  install had already moved to 1.5.1 (released 2026-11-09, too new for the
  7-day rule), so a global `pi` breaks the version check whenever the owner
  upgrades. After the MVP this folder moves into the app bundle (§10).
- **Working directory.** Start Pi with its working directory set to an empty
  app-owned folder (`<userData>/pi-cwd`). A `.pi/SYSTEM.md` in the working
  directory would otherwise take precedence over ours.
- **Fallback.** If S5 shows Pi's start time or size is a problem, a small Go
  agent loop calling DeepSeek directly can sit behind `agent.Backend` (§6.4).
  It would lose Pi's sessions and compaction. Not planned for the MVP.

### 6.3 RPC client (Go)

| Need | Pi RPC |
|---|---|
| Send a message | `prompt` (when idle); `follow_up` while a run is active |
| Stop | `abort` |
| New chat | `new_session` |
| Model switch | `set_model`, `set_thinking_level` |
| Streaming text | `message_update` → `assistantMessageEvent.type == "text_delta"` |
| Tool activity | `tool_execution_start` / `tool_execution_end` (status line) |
| Turn finished | `agent_settled` (not `agent_end`, which can be followed by retries) |
| Extension dialogs | `extension_ui_request` / `extension_ui_response` (not needed in MVP; reserved) |

Implementation rules:

- Split stdout **only on `\n`**; JSON strings may contain U+2028/U+2029. Use
  `bufio.Reader.ReadBytes('\n')` (not `bufio.Scanner` with its default 64 KB limit).
- Read stdout continuously in its own goroutine; publish to the UI with
  `Window.Update`. Treat stderr as diagnostics only.
- Correlate responses by `id`; events have no id.
- Shutdown: close stdin, wait, then signal; handle unexpected exit.

### 6.4 `agent.Backend` interface

```go
type Backend interface {
    Start(ctx context.Context) error
    Prompt(text string) error          // queues as follow-up when busy
    Abort() error
    NewSession() error
    SetModel(provider, model string) error
    Events() <-chan Event               // TextDelta, ToolStart, ToolEnd, Settled, Error, Exited
    Close() error
}
```

The UI depends only on this. Tests use a fake backend. A DeepSeek Harness/ACP
adapter can be added later without touching the UI.

### 6.5 Windows and focus (MyGo)

| Element | MyGo construct |
|---|---|
| App mode | `ActivationPolicyAccessory`, `LSUIElement`, `RequestSingleInstanceLock`, `OnWindowAllClosed(func(){})` |
| Tray | `mygo.NewTray`; `Tray.Bounds()` to place the panel under it; `SetTitle` for the badge on macOS |
| Chat panel | `NewWindow{Panel, Hidden, Frameless, Transparent, Vibrancy, CornerRadius, Content: ui.View(...)}`; show/hide, never close |
| Chip layer | Transparent margin of the panel window + `SetIgnoreMouseEvents` toggled by pointer hit-testing (spike S2) |
| Fragment | `NewFlyout{Parent: chatPanel, Anchor: <card edge>, Placement: right-start}`; non-focusable unless the fragment has text input (spike S1) |
| Floating ball | Frameless, transparent, `AlwaysOnTop`, `SetVisibleOnAllWorkspaces(true)`, `StateKey: "ball"` |
| Shortcut | `mygo.GlobalShortcut.Register` |
| Notifications | `mygo.NewNotification(...).Show()` |
| Secrets | `mygo.Secrets.Set/Get` for the DeepSeek key |
| Clipboard | `mygo.Clipboard.Read` / `AvailableFormats` (raw macOS type names, so concealed items can be skipped) |
| Native gaps | `internal/macos`, using `purego` (no cgo), called through `mygo.RunOnMain`: window level via `win.NativeHandle()` (bottom-layer cards), `NSPasteboard.changeCount`, front app bundle ID (`NSWorkspace`), other apps' window bounds (`CGWindowListCopyWindowInfo`, bounds only). Stubs on other platforms so the Windows build compiles. Spikes S9 and S10 |

Pinning a fragment (stretch): recreate it as a standalone panel window with a
`StateKey`, so it survives the chat panel hiding.

### 6.6 Repository layout

```
agent-lite/
  MVP_PLAN.md
  OPENLOOP_DESIGN.md
  mygo-cloudmusic/            reference only, not a dependency
  app/
    go.mod                    module agentlite
    main.go
    mygo.json
    pi/                       SYSTEM.md, settings.json (copied into <userData>/pi-agent)
    internal/
      shell/                  tray, ball, shortcut, chat panel, chip layer, fragment manager
      chat/                   conversation model, message list, cards, input
      agent/                  Backend interface, events
      agent/pi/               process supervisor, JSONL framing, RPC client
      mcpserver/              HTTP MCP server, auth, UI tools, app tools
      capability/             registry, ranker
      bus/                    typed events, context queue
      store/                  JSON file store (facade)
      apps/                   catalog, todo, notes, reminders (+ timers), clipboard,
                              snippets, today, text, quick (local answers), settings
      clipwatch/              pasteboard watcher (macOS; stub on Windows)
      macos/                  purego shims: window level, change count, front app, window bounds
```

---

## 7. Contracts

### 7.1 Capability registry

```go
type Kind int // Open (opens a fragment) | Ask (sends a prompt)

type Capability struct {
    ID       string            // "todo:list" — namespace:name, unique (OpenLoop P2)
    App      string            // "todo"
    Label    func(Ctx) string  // "Review 3 open todos"
    Kind     Kind
    Prompt   string            // for Ask chips; may include {params}
    Fragment string            // for Open chips: fragment ID
    Badge    func(Ctx) int     // due/overdue count → ranker priority + tray badge
    When     string            // one line for the model: when to suggest this
}
```

Registration rejects duplicate IDs and IDs outside the app's namespace.

### 7.2 MVP capabilities

| ID | Kind | Label example |
|---|---|---|
| `builtin:catalog` | open | "What can you do?" |
| `todo:list` | open | "Review 3 open todos" |
| `todo:add` | ask | "Add a todo" |
| `todo:plan-day` | ask | "Plan my day" |
| `note:capture` | ask | "Save a quick note" |
| `note:list` | open | "Recent notes" |
| `reminder:set` | ask | "Remind me in 10 minutes" |
| `reminder:list` | open | "Upcoming reminders" |
| `text:rewrite-clipboard` | ask | "Rewrite clipboard text" |
| `text:translate-clipboard` | ask | "Translate clipboard text" |
| `text:act` | ask | "Summarize copied text" (the action and the source are params) |
| `todo:from-text` | ask | "Make todos from this" |
| `clip:history` | open | "Clipboard history" |
| `clip:act-latest` | ask | "Make todos from copied text (5 lines)" (label follows the copied item) |
| `timer:start` | ask | "Focus for 25 minutes" |
| `timer:list` | open | "2 timers running" |
| `snippet:list` | open | "Snippets" |
| `snippet:add` | ask | "Save as snippet" |
| `today:brief` | open | "Today" |
| `today:review` | open | "Review today" |
| `builtin:settings` | open | "Settings" |

The clipboard chips read the clipboard **when the user clicks the chip** and put
the text into the prompt. There is no tool that lets the agent read the
clipboard or the clipboard history on its own. The same goes for a history
item: its text goes into the prompt only when the user attaches it (Ask, drag
into the chat, or a chip on that item).

### 7.3 MCP tools (server `lite`, seen by the model as `mcp__lite__<name>`)

UI tools:

| Tool | Input | Result |
|---|---|---|
| `show_chips` | `{chips: [{id, params?}]}` (1–4) | OK, or an error listing valid IDs |
| `open_fragment` | `{id, params?}` | `{instance, summary}` |
| `update_fragment` | `{instance, params}` | `{summary}` |
| `close_fragment` | `{instance}` | OK |
| `show_card` | `{card}` (schema §7.4) | OK |

App tools:

| Tool | Needs confirmation |
|---|---|
| `todo_list {filter}` / `todo_add {items: [{title, due?}]}` (1–20) / `todo_complete {ids}` / `todo_update {ids, title?, due?}` | no |
| `todo_delete {ids}` | **yes** |
| `note_add {text, tags?}` / `note_search {query}` | no |
| `note_delete {ids}` | **yes** |
| `reminder_set {text, at}` / `reminder_list` | no |
| `reminder_cancel {ids}` | **yes** |
| `timer_start {minutes, label?, kind?: timer\|focus}` / `timer_list` / `timer_cancel {ids}` | no (undo toast) |
| `snippet_list {query?}` / `snippet_add {title, text}` | no |
| `snippet_delete {ids}` | **yes** |
| `clip_copy {text}` (puts text on the clipboard; it joins the history) | no |
| `quick_calc {expr}` (the local parser from §5.8: math, units, time zones, dates) | no |
| `catalog_list` | no |

Rules (from OpenLoop P3):

- Validation errors are written for the model: expected shape, actual value, valid options.
- "Needs confirmation" tools render a confirm card and **block inside the MCP
  handler** until the user answers. Cancel or a 120 s timeout returns
  "rejected by user", and nothing changes.
- Results return short text plus `structuredContent` so the UI can render cards
  from them.
- `open_fragment clip:history {query?, kind?}` searches locally. Its summary
  gives counts only ("3 matches"), never item text.
- `todo_update` and multi-item `todo_add` are not destructive, so they don't
  confirm, but their result card has Undo.

### 7.4 Card schema v0

```json
{
  "title": "Rewritten text",
  "blocks": [
    { "type": "markdown", "text": "..." },
    { "type": "list", "items": [{ "id": "t1", "title": "Buy milk", "meta": "today" }] },
    { "type": "kv", "pairs": [["Due", "18:00"]] }
  ],
  "actions": [
    { "id": "copy", "label": "Copy", "kind": "copy", "value": "..." },
    { "id": "open", "label": "Open Todos", "kind": "open", "target": "todo:list" }
  ]
}
```

Block types: `markdown`, `list`, `kv`. Action kinds: `copy`, `open`, `ask`.
Anything else fails validation with a model-readable error. The schema grows
only when a real case needs it.

### 7.5 Fragment interface

```go
type Fragment interface {
    ID() string                 // capability/fragment ID
    View(c *ui.Context)
    Summary() string            // short state text for the agent: "3 open, 1 overdue"
    SetParams(p Params) error
}
```

### 7.6 Event bus and agent context

- Events are named `app:entity:action` (OpenLoop §10), e.g. `todo:item:completed`.
- Fragment actions and chip clicks publish events.
- The chat keeps a **context queue**. Before the next user prompt is sent, the
  queue is prepended as one compact block:

```
[context]
- user opened todo:list (3 open, 1 overdue)
- user completed todo "Send invoice"
[/context]
```

This costs no extra model turns. It also keeps the system prompt and tool list
stable, so DeepSeek's prompt cache keeps working.

### 7.7 Store

JSON files under `<userData>/data/` (`todos.json`, `notes.json`,
`reminders.json`, `timers.json`, `snippets.json`, `clipboard.json` with
images in `clips/`, `usage.jsonl`). Plain, diffable files behind a small facade
(OpenLoop §12). Writes go to a temp file first and are then renamed over the
real one, so a crash never leaves a half-written file. Pi keeps its own session
files in `<userData>/sessions`.

---

## 8. Key flows

**Open panel**

```
tray click → position panel under Tray.Bounds() → ranker computes chips → show (first frame has chips)
```

**User types "hello"**

```
chat → Backend.Prompt([context]+"hello")
pi → DeepSeek → text_delta… → chat streams text
pi → mcp__lite__show_chips{[todo:list, reminder:set, text:rewrite-clipboard]}
Go MCP handler → validate against registry → chip layer animates in → OK
pi → agent_settled → chat marks turn done
```

**Open chip "Review 3 open todos"**

```
chip click → fragment manager opens todo:list flyout (no model call)
→ bus: todo:list:opened → context queue
```

**"Delete all finished todos"**

```
pi → mcp__lite__todo_delete{ids:[…]}
Go handler → confirm card in chat (lists items) → waits
user Confirm → store deletes → handler returns "deleted 4" → agent replies
user Cancel / 120 s → handler returns "rejected by user" → agent acknowledges
```

**Copy, then act**

```
clipwatch: change count moved → skip if concealed/transient or front app excluded → store item
panel opens within 2 min → ranker reads the item locally → first chip "Make todos from copied text (5 lines)"
chip click → item text goes into the prompt → pi → todo_add{items:[…5]} → result card with Undo all
```

**"Where's the tracking number I copied?"**

```
pi → open_fragment{id:"clip:history", params:{query:"tracking"}}
Go: local search → fragment opens filtered → result "3 matches" (no item text)
user clicks an item → copied → bus: clip:item:reused → context queue
```

**Reminder fires**

```
scheduler (Go timer) → notification + tray badge + ball pulse
next panel open → ranker puts "Reminder: <text>" first
```

---

## 9. Milestones

No dates; each milestone ends with its acceptance check.

### M0 — Spikes (answer before building on them)

| Spike | Question | Pass |
|---|---|---|
| S1 Focus | Can the panel hide on "focus left the app" but stay when a fragment flyout is clicked? Can a fragment take text input without closing? | Both behave on macOS |
| S2 Chip layer | Can a transparent margin pass clicks through while chips stay clickable, without lag? | Clicks reach the app behind; chips clickable; no visible lag |
| S3 Pi + MCP | Does `pi --mode rpc --no-builtin-tools` with an app-owned agent dir see only `mcp__lite__*` direct tools from a localhost HTTP MCP server? | `get_state` / a test prompt lists exactly those tools |
| S4 Blocking confirm | Does an MCP tool that waits on the user (up to 120 s) work end to end without Pi timing out? | Confirm and cancel paths both return correctly |
| S5 Latency | Time to first token for `deepseek-v4-flash` via Pi RPC | Measured and recorded; sets the target in §11 |
| S10 Clipboard watch | Can the Go host read the pasteboard change count, its types (including `org.nspasteboard.ConcealedType`) and the front app's bundle ID every 500 ms, from MyGo or a small cgo shim? | Items copied from a password manager are skipped; idle CPU stays under 1% |

### M1 — Shell

Tray, floating ball, global shortcut, chat panel show/hide, placement on the
right display, fake backend echoing text. **Check:** panel shows in under 100 ms
from a click, does not steal activation, Escape hides it.

### M2 — Agent

Pi supervisor + RPC client, streaming Markdown, stop, new chat, model setting,
API key setup card, offline state with restart. **Check:** a real DeepSeek
conversation streams; killing Pi shows offline and restart recovers.

### M3 — Registry, chips, MCP

Capability registry, ranker, MCP server with UI tools, agent chips with
validation, `SYSTEM.md`. **Check:** scenario 2 ("hello") works; invalid chip IDs
are rejected with a readable error and the agent recovers.

### M4 — Apps and fragments

Todos, Notes, Reminders, Text tools, Catalog, Settings; fragments attached to
the panel; cards; confirm flow; context queue. **Check:** scenarios 1, 3, 4, 6.

### M4b — Everyday features

Clipboard history (watcher, fragment, copy-then-act chip, attach to chat),
timers and focus, snippets, quick answers and `quick_calc`, Today brief and
review, todo due dates / make-from-text / `todo_update`, more text actions.
**Check:** scenarios 7–10; a concealed item is never stored; quick answers
never call the model.

### M5 — Proactive and polish

Reminder and timer scheduler, badges, ball pulse and timer ring, discovery slot, reduce motion,
keyboard navigation, usage log. **Check:** scenario 5; usage log contains the
metrics in §11.

### Build status (2026-11-10)

M0–M5 and M4b are implemented in `app/`. Spike results are in `app/SPIKES.md`.

- **Tested:** every package has tests (logic, MCP tools, UI views with
  `ui.NewTester`, the real Pi against a fake model), plus race checks and
  `mygo vet`.
- **Built:** `go tool mygo build` produces `Agent Lite.app` and a DMG
  (ad-hoc signed, arm64).
- **Smoke runs of the built app (fake agent):**
  - The panel and ball render.
  - The panel shows without taking activation and hides on blur.
  - Copies are kept; concealed copies are not.
  - The "copy, then act" chip appears.
  - SIGTERM and Quit exit cleanly.
- **Open:**
  - S5 and the live DeepSeek run (need the key).
  - The manual focus checks in S1.
  - Chinese strings.
  - Developer ID signing and notarization (needs the owner's certificate; until then
    testers open the app with right-click → Open).

### M6 — Internal test

Build for testers (with Pi pre-installed), run the user test in §11.2,
go/no-go review against §11.3.

---

## 10. Packaging

- **MVP:** internal testers only. The app requires Node and Pi (pinned version)
  on PATH and shows a setup card when they are missing.
- **After the MVP:** ship Node and a pinned Pi package inside the app
  resources and launch them from there. The installer grows from a few MB
  (MyGo alone) to roughly the size of a Node runtime; this is accepted.
- MyGo handles the app bundle, DMG, Windows installer, signing and updates (`mygo.json`).

---

## 11. Measurement

### 11.1 Local usage log (no content, no upload)

| Event | Fields |
|---|---|
| `panel_open` | source: tray / ball / shortcut / notification |
| `chip_shown` | id, source: ranker / agent, rank |
| `chip_click` | id, kind |
| `prompt_sent` | origin: typed / chip |
| `fragment_open` / `fragment_close` | id, by: chip / agent / user / limit |
| `fragment_action` | id, action |
| `turn` | ttft_ms, total_ms, tool_calls, tool_errors |
| `agent_exit` | code, restart_count |
| `clip_saved` | kind (text / link / image / file) |
| `clip_reuse` | how: copy / ask / chip / note / snippet |
| `timer` | kind, minutes, completed |
| `quick_answer` | type (math / unit / zone / date), copied |
| `today_card` | which (brief / review), action |

### 11.2 User test

Five target users, no explanation of the product. Tasks:

1. "Open it and do something useful."
2. "Make sure you don't forget to call the bank at 4 pm."
3. "Clean up the things you've already done."
4. "Keep this address so you can paste it again next week."
5. "Give yourself 25 minutes to read this article."

Then a diary week: testers keep the app running for five workdays. The usage
log gives active days and feature use (H4); a short call at the end asks what
they missed and what they turned off.

Record each user's first action, which tasks were completed without typing,
any moment of confusion, and any focus or window problems.

### 11.3 Go / no-go criteria (provisional, revisit after S5)

- At least half of test sessions start from a chip.
- Each user completes at least 2 of the 3 tasks, at least one of them without typing.
- No case of the panel or a fragment taking focus from another app.
- Panel shows in under 100 ms; time to first token is acceptable to testers.
- Tool error rate under 5% of turns; zero invalid chips shown.
- In the diary week, at least 3 of 5 testers use it on 4 or more days.

### 11.4 Automated tests

Follow the testing rules in `mygo-cloudmusic/AGENTS.md` (behavior, not labels):

- `ui.NewTester` with the fake backend: chip click opens the fragment; Escape
  hides the panel; a third fragment closes the oldest; confirm card Cancel
  changes nothing.
- Logic: ranker ordering, registry validation errors, card schema validation,
  context queue formatting.
- RPC framing: records containing U+2028 / U+2029 and records over 64 KB.
- MCP: each tool's validation errors; blocking confirm returns on confirm,
  cancel and timeout.
- Live DeepSeek tests skip unless `LIVE` is set.
- Run `go tool mygo vet .` and `go test ./...`.

---

## 12. Risks

| Risk | Mitigation |
|---|---|
| Focus between panel and fragments (S1) | Spike first; fallback: fragments as panel-owned overlays inside a wider panel window |
| Click-through chip layer (S2) | Spike first; fallback: chips inside the card |
| Model forgets to call `show_chips` or calls it badly | Ranker chips always present; registry validation with readable errors; prompt examples |
| Pi changes its RPC/MCP behavior | Pin the version; app-owned install (§6.2); startup version check; RPC client covered by tests; `agent.Backend` allows switching |
| Node/Pi dependency on testers' machines | Setup card; bundle in post-MVP installer |
| DeepSeek latency or rate limits | Warm process; flash model by default; visible thinking state; retry message |
| Prompt cache misses raise cost | Stable `SYSTEM.md` and tool list; dynamic context only in user messages |
| Privacy (clipboard, notes) | The history is local; concealed/transient items and excluded apps are never stored; pause in the tray menu; clear all; an item reaches the model only when the user attaches it; usage log has no content |
| Clipboard history cost | 500 items / 30 days, images capped at 2048 px; spike S10 checks CPU |
| Too many features dilute the chip test (H1) | Every feature is reached through the same chips and fragments; cut order in §5.8 |
| MyGo 0.x API changes | Pin version; follow `mygo migrate-ui` on upgrades |
| Desktop clutter | Max 2 fragments; attached to panel; close with panel |

---

## 13. After the MVP (not planned in detail)

1. Browser and desktop use through agent-browser and agent-desktop (M7,
   `PROTOTYPE_V3_DESIGN.md` §1), after spikes S6–S8 and the owner's answer on
   sending page and app content to DeepSeek. Clipboard items then pair with
   them ("paste this into the form").
2. First B2B integration: Feishu approvals + tasks, as an app pack
   (capabilities + fragments + tools, same contracts). Pending approvals feed
   the tray badge and the first chip, as reminders do in the MVP.
3. Pinned fragments → workbench boards → the main window (OpenLoop §9).
4. Sandboxed web view lane for generated or third-party UI (OpenLoop §5).
5. DeepSeek Harness adapter over ACP once it streams over ACP and leaves preview.
6. Installer with bundled Node + Pi; Windows polish; Linux.

---

## 14. Questions the MVP answers (not the owner)

These are left open on purpose. The usage log and user test decide them at the M6 review.

1. Do people use the floating ball, or only the tray and the shortcut? (`panel_open.source`)
2. Is thinking `low` worth its latency, or is `off` good enough for tool calls? (S5 + `turn.tool_errors`)
3. Do agent chips beat ranker chips? (`chip_click` by source)
4. Is the 2-fragment limit right? (`fragment_close.by = limit`)
5. Do chips need to float outside the card, or is a rail inside the card enough? (S2 result + user feedback)
6. Which everyday feature brings people back, and do they use it through the agent or directly? (`clip_reuse`, `timer`, `quick_answer`, `today_card`)

Things only the owner can provide: a DeepSeek API key for testing (entered in
the app's setup card, never in chat or files), and five testers for §11.2.

---

## Appendix A — `SYSTEM.md` draft

```markdown
You are Agent Lite, a personal assistant that lives in a small floating chat
panel on the user's desktop.

How to answer:
- Keep replies short: one to three sentences unless the user asks for more.
- Prefer showing over telling. When a list or an object is involved, open the
  matching fragment with open_fragment instead of describing it in text.
- After each reply, call show_chips with 1–4 capability IDs that are useful
  next. Include at least one capability you did not mention in the text.
  Use only IDs returned by catalog_list or listed below.
- Never describe your capabilities as a list in text. Show chips instead.
- For anything that deletes or cancels, call the tool; the app asks the user
  to confirm. If the result says "rejected by user", accept it and do not retry.
- Use quick_calc for any arithmetic, unit, time zone or date question. Never
  compute in your head.
- You cannot see the clipboard history. To help the user find something they
  copied, open clip:history with a query; the user picks the item.
- When the user gives you a list of things to do, add them with one todo_add call.

Context:
- Messages may start with a [context] block describing what the user did in
  the app since the last message. Use it; do not repeat it back.

Capabilities:
<generated from the registry at launch: ID — When>
```

## Appendix B — RPC exchange example

```json
→ {"id":"p1","type":"prompt","message":"[context]\n- user opened todo:list (3 open)\n[/context]\nhello"}
← {"id":"p1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}
← {"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Hi! "}}
← {"type":"tool_execution_start","toolName":"mcp__lite__show_chips", "...": "..."}
← {"type":"tool_execution_end","toolName":"mcp__lite__show_chips", "...": "..."}
← {"type":"agent_settled", "...": "..."}
```

(Field details beyond `type`, `id`, and `text_delta` are to be confirmed against
Pi's `rpc-types.ts` during spike S3.)
