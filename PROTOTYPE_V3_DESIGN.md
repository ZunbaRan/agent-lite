# Agent Lite — Prototype v3 design

> Status: planner proposal, 2026-11-10. Extends `MVP_PLAN.md` and
> `PROTOTYPE_V2_DESIGN.md`. Applies the PiP contract in `PIP_DESIGN.md` to
> Agent Lite. Prototype: https://claude.ai/artifact/VoAkpFwyjwxrtaAhCawNUH.
> The previous state is tagged in `prototype/tags/v2-suggestions-contract-builder/`.

Three additions:

1. Browser and computer use, through agent-browser and agent-desktop, watched in a PiP mirror
2. Stack by group
3. Lite mode

---

## 1. Browser and computer use

### 1.1 The engines

| | agent-browser | agent-desktop |
|---|---|---|
| Repo | github.com/vercel-labs/agent-browser | github.com/vercel-labs/agent-desktop |
| License | Apache-2.0 (fine to depend on; unlike mygo-cloudmusic, no AGPL limits) | Apache-2.0 |
| What it is | Rust CLI and daemon that drives Chrome over CDP | Rust CLI and C library that reads and acts on the OS accessibility tree (AX on macOS) |
| The loop | `snapshot -i` → refs like `@e5` → `click @e5` → read again to check | `snapshot --app Mail -i` → refs like `@s4k2m9:e7` → `set-value` / `click` → read again |
| Agent surface | CLI, `mcp` (stdio), skills | CLI, `mcp` (stdio), C library, skills |
| Latest release seen | v0.42.0 (released 2026-11-10), v0.41.2 (2026-11-03) | v1.2.0 (2026-11-05) |

Both move fast (weekly releases), so the spike pins one exact version of each
and logs it in `MVP_PLAN.md` §1.2. Candidates: agent-browser 0.41.2 and
agent-desktop 1.2.0. Neither has a model inside; Pi stays the brain.

### 1.2 How they plug in: wrapped by the host, not added to Pi directly

Both ship an MCP server, so the quick path is to list them in Pi's `mcp.json`.
**Don't.** Pi keeps seeing only `mcp__lite__*`. The Go host exposes
`browser_*` and `desktop_*` tools and runs the CLIs itself (one JSON envelope
per call). Reasons:

- **Confirmation stays in one place.** The host's `confirm_gate` (plan §7.3,
  the same card as `todo_delete`) can block before the CLI runs.
  agent-browser's own `--confirm-actions` auto-denies after 60 s and needs a
  TTY or an orchestrator; ours waits 120 s in a card.
- **One policy hook.** `before_tool · action_policy` checks the domain
  allowlist for the browser, and headless-only input for the desktop, before
  anything runs.
- **PiP needs to know.** The host opens the mirror, moves the virtual cursor
  and plays the click ripple from each call's ref and result.
- **The trace stays whole.** Every step shows up in the Trace window like any
  other tool.
- **Secrets stay out of the model.** Logins use agent-browser's auth vault
  (`auth login <profile>`); the host never puts a password in a tool argument.

| Tool (server `lite`) | Runs | Needs confirmation |
|---|---|---|
| `browser_open {url, session}` | `agent-browser --session lite-web open` | No (domain must be allowed) |
| `browser_auth_login {profile}` | `agent-browser auth login` | No (profile set up by the user) |
| `browser_snapshot {interactive}` | `agent-browser snapshot -i` | No |
| `browser_click {ref}` / `browser_fill` | `click` / `fill` | When the policy says so: payments, subscriptions, send/submit/post, delete, downloads, uploads |
| `browser_get {what}` | `get text|url|value` | No |
| `desktop_launch {app, open?}` | `agent-desktop launch` | No |
| `desktop_snapshot {app, window_id?}` | `agent-desktop snapshot -i` | No |
| `desktop_set_value {ref, value}` | `set-value --stdin` | No |
| `desktop_click {ref}` | `click` | When the target sends, deletes or pays; always for any `--headed` step |

Flags the host always sets: agent-browser `--allowed-domains`,
`--content-boundaries` (page text is marked as untrusted in the model's
context), `--max-output`, and `--action-policy` denying `eval`.
agent-desktop runs headless (accessibility actions only; the user's cursor
and focus never move). `--headed` is a per-step permission the user grants
in a card; following agent-desktop's own guidance, the agent never switches
to headed to recover from a failed headless action.

### 1.3 PiP for these engines

`PIP_DESIGN.md` is the contract. How each engine feeds it:

| PIP_DESIGN rule | Browser (agent-browser) | Desktop (agent-desktop) |
|---|---|---|
| Trigger (§4) | The agent's browser runs in the background, so it is never watched: the mirror opens with the first `browser_*` call | The mirror opens when the agent works on a window the user isn't looking at |
| Frames (§6) | The session's stream WebSocket (`stream status` → port; JPEG frames with `seq` and capture time). The Go host is the client, so the localhost-origin rule doesn't matter | agent-desktop has `screenshot` but no live stream. Use native window capture keyed by the `window_id` it returns; fall back to polling `screenshot` at about 2 fps |
| View-only (§3.1) | The stream also accepts input. The host never sends any | Nothing to forward |
| Cursor inside the mirror only (§3.4) | Cursor and ripple come from the clicked ref's box in the last snapshot | Same. agent-desktop's `cursor-overlay` draws on the real screen, so it stays off |
| One mirror per surface (§3.5) | Item id `browser:<session>` | Item id `computer:<window_id>` |
| Stack (§5.2) | Both kinds share one floater with chip switching, as §14.2 proposes | |
| Completion (§9) | When the task ends: "Done", then the close-out effect, then retire | Same |

Placement in Agent Lite: bottom-left. In Tidy, the left column stops above the
mirror instead of being covered by it. Focusing another group never hides it.

### 1.4 What the prototype shows

- Scenario 15: "Turn off auto-renew for Lumen hosting". Opens the site, signs
  in from the vault (the password never enters the model), takes a snapshot
  (refs appear on the page), then waits at the switch with a pulsing cursor
  until you allow the click in a card. Then it checks the page and the mirror
  retires.
- Scenario 16: "Send the redlines to Northwind in Mail". Opens a draft with the
  file attached, fills To, Subject and the message headless, then asks before
  Send. Cancelling leaves the draft and the trace shows `desktop_click` as not
  delivered.
- Both scenarios work in Lite mode, where the confirm card pops up above the
  input box.
- The engines are mocked. The page and Mail frames are drawn, not captured.

### 1.5 Spikes (before building on them)

| Spike | Question | Pass when |
|---|---|---|
| S6 Browser wrapper | Can the Go host run the agent-browser daemon per session, read JSON results, and show its stream in a MyGo PiP panel? | A scripted open → snapshot → click runs with frames in the mirror under 500 ms old |
| S7 Desktop permission | Does agent-desktop launched by the Agent Lite app get Accessibility permission under the app's name (the "responsible process" problem in PIP_DESIGN §11)? | `agent-desktop status` reports granted, with one prompt naming Agent Lite |
| S8 Desktop frames | Is native capture by `window_id` enough for a live mirror, or do we poll `screenshot`? | Covered and minimized windows show frames |

### 1.6 Owner decision needed

Snapshots, page text and accessibility trees go to DeepSeek as tool results.
That sends the content of websites and desktop apps off this machine, which
the handoff reserves for the owner. Options: allow it per site/app with a
first-use card, or only for an allowlist. Until then, these tools stay off by
default.

---

## 2. Stack by group

A fourth arrangement next to Tidy, Stack and Manage: **By group**.

- One pile per group, laid out on a grid left of the panel.
- The front card is whole. Up to three cards behind it collapse to their
  colored headers, each a little narrower, like a deck. Further cards hide
  behind those.
- A label above each pile shows the group, the count, **Next** (bring the
  bottom card forward) and **Spread** (Tidy just that group).
- Clicking a collapsed header brings that window forward. A press only becomes
  a drag after 5 px, so clicks don't break the layout (this also fixes Stack).
- **Move a whole pile:** drag its label (it has a grip). All its cards move
  together, and the pile keeps that spot.
- **Move one card:** drag it by its header. Dropping it on another pile moves
  it to that group. Dropping it on empty space leaves it there, out of the pile
  but still in its group. Dropping it back on its own pile puts it back.
  "By group" in the dock gathers every loose card back into its pile.
- New windows fly into their group's pile.
- **Automatic:** the first time 8 or more windows are open in Tidy, Agent Lite
  switches to By group once and says so. Tidy brings the columns back.

---

## 3. Lite mode

A second way to open Agent Lite, closer to Siri: one input box, answers pop up
as cards.

| | Panel mode (MVP) | Lite mode |
|---|---|---|
| Opens as | Chat panel (400 × 560) with history, chips and a composer | A capsule input next to the ball |
| Replies | Messages in the chat | Cards that pop up above the capsule; the newest is whole, up to two older ones shrink to one line |
| Cards | Result, action with undo, confirm, plan | The same cards, so confirmations work the same way |
| Windows | Float next to the panel | Float on their own and **stay** when the capsule closes |
| Suggestions | Above the composer | Above the capsule while it is empty or while typing (they replace the cards while you type) |
| Follow-up chips | Row under the panel | Small chips under the cards |
| History | Always visible | Each opening starts empty; ⤢ switches to Panel mode with the full history |

- Setting: Settings → Mode (Panel / Lite) decides what the ball and tray
  open. Suggested shortcuts work in either mode: ⌥ Space for Lite, ⌥ ⇧ Space
  for Panel.
- The capsule's ring shows the state: faint and slow when ready, spinning in
  app colors while the agent works, amber while it waits for you.
- Esc closes suggestions first, then the capsule. A click outside closes it;
  windows and the PiP mirror stay.
- MyGo build note: the capsule is a small non-activating panel like the chat
  panel (plan §6.5). The cards live in the same window, which grows upward;
  no extra window per card.

---

## 4. Effect on the MVP plan

| Item | MVP | Later |
|---|---|---|
| Lite mode | Yes. It reuses the chat engine and cards; one extra panel layout | — |
| Stack by group | — (Tidy only in the MVP, see v2) | With the manager |
| agent-browser + PiP | — | First "hands" feature after contract review; needs S6 and the owner's answer in §1.6 |
| agent-desktop + PiP | — | After the browser; needs S7 and S8 |

These decisions should be logged in `MVP_PLAN.md` §1.2 when the build starts.
