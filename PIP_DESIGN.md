# Picture-in-Picture — Design

> Scope: the PiP surfaces of `minami-browser` and `minami-computer-use` —
> what PiP is, what it is for, and the rules that hold across both. This is a
> design contract, not an implementation document: mechanisms (SCStream, CDP
> screencast, AX observers, NSPanel/BrowserWindow internals) are named only
> where they carry a design decision. Evidence for each behavior lives in the
> two repositories — `src/main/pip-stack.js`,
> `src/main/injected/pip-stack-page.html.js`, `src/main/iab-controller.js`
> (browser) and `Sources/minami-computer-use/PIP.swift`, `README.md`,
> `AGENTS.md` (computer-use).

---

## 1. What PiP is for

An agent that works on the user's machine has a visibility problem: the work
it does is real and consequential, but it may happen in a background window,
on another Space, behind other apps — or the source UI may not be visible to
the user at all (a hidden browser session, a minimized app).

PiP's answer: **the agent's surfaces can always be watched, wherever they
actually live.** A PiP mirror is a small floating window that shows a live
view of one work surface. The user can glance at it to supervise the agent —
or ignore it entirely, because it never demands attention.

PiP is deliberately *not* a remote control. It is a mirror layer that sits
beside the agent engines. The same act of showing it communicates three things:

1. "The agent is working here" — presence.
2. "This is what it's doing right now" — the live video.
3. "Go look at the real thing" — the one escape hatch, a focus affordance.

## 2. The objects

### 2.1 Presentation — the thing being mirrored

A **presentation** is one mirrorable unit of work. It has:

| Field | Meaning |
|---|---|
| `id` | Stable identity. Same id presented twice = update, not a second mirror |
| `kind` | `browser` or `computer`. Kind decides the frame source and the idle message |
| `label` | Short name on the item's chip (page title, window title, task name) |
| `owner` | Where the real surface lives: a browser workspace, or a `pid + CGWindowID` pair |
| `state` | Live → completing → gone |

Two presentation families exist today:

- **Browser presentation** — id `browser:<workspace>`, produced by the
  browser host. Its frames are the agent's page.
- **Computer presentation** — keyed by `CGWindowID`, produced by the
  computer-use daemon. Its frames are a real macOS window.

The stack's item model is built to hold both in one place; `computer:` is a
reserved kind in the browser-side stack ("Waiting for the first desktop
frame"). A unified item across both subsystems is designed-for but not
shipped (§14).

### 2.2 Mirror session — a live stream

A **session** is a presentation plus a live frame source. Frames start when
they are needed and stop when they are not: the browser stream starts on the
first frame request and stops when the item drops; a desktop session captures
only while its floater exists. A session that produces no frames is not an
error — the mirror shows its waiting state (§8).

### 2.3 Arm — a deferred mirror

An **arm** is an intent, not a session: "when this surface leaves the user's
view, open a mirror". Two flavors (§4.3):

- **Implicit** (browser): every managed window is armed at birth — the
  mirror's presence is derived continuously from whether the user can see
  the surface.
- **Explicit** (computer-use): `pip_arm` is a one-shot, edge-triggered arm
  on a specific window; it fires on the minimize transition and then
  disarms.

## 3. Invariants

The rules the whole design reduces to. New PiP features should be rejected
if they break one.

1. **Mirrors are view-only.** No click, key or scroll ever reaches the source
   through a mirror. A user who needs to act goes to the real surface — the
   expand control exists for that.
2. **Mirrors never take focus.** Opening, updating or closing a mirror must
   not activate the app, steal key focus, or move the frontmost app. The
   mirror is a non-activating, always-on-top floater on every Space and over
   full-screen apps.
3. **Watched surfaces are not mirrored.** A mirror exists only while the
   source is unseen. The exact "unseen" rule is a trigger decision (§4), but
   a mirror of a window the user is looking at is redundant chrome and is
   dropped.
4. **The agent's activity is shown inside the panel, never on the desktop.**
   The virtual cursor, click pulses and action badges live inside the mirror.
   A pointer drawn over the user's real screen reads as the agent seizing
   their mouse; inside the mirror it reads as information.
5. **One mirror owns one surface.** A session is bound to a stable source id
   (workspace or CGWindowID). Activity is routed by owner identity (pid +
   window id), never by screen position alone — an overlapping window from
   another app must not receive the agent's camera or cursor.
6. **Degrade in place.** No frames → "Waiting…". No permission → a state the
   user can fix, not a crash. A dead source closes only its own mirror.
7. **Cleanup is complete.** Closing a mirror stops its stream, its
   observers and its timers. Nothing keeps running for a panel that is gone.

## 4. When a mirror appears — the three triggers

### 4.1 The watch rule (browser, automatic)

> A managed browser window is watched while the user can see it. When they
> can't, it becomes a mirror.

Watched → no mirror: window focused, shown, restored.
Unwatched → mirror: window blurred, minimized, hidden.

This is derived state, evaluated continuously — not a command. Because it is
automatic, it is also honest: the mirror appears exactly when the user lost
sight of the agent's page, which is the moment supervision is needed. The
stack's item label tracks the live page title while presented.

Design consequences:

- No agent call is needed; it cannot be forgotten or spammed.
- The mirror is a consequence of *user* action (clicking away), not agent
  whim — it never feels like the agent covering the screen.
- Headless operation presents nothing: no desktop, no mirrors.

### 4.2 Explicit open (computer-use, agent-driven)

`pip_open` mirrors a specific window the agent names — directly by
`CGWindowID` (from `get_app_state`), or resolved from `bundle`/`pid` + a
title preference (exact → contains → focused → first). An unmatched title
prefers rather than fails.

- Idempotent: opening an already-mirrored window brings its floater forward;
  it never opens a second mirror.
- Works on occluded and minimized sources — the mirror is often the *only*
  place the window can be seen.
- Size is either explicit (`width` × `height`, both or neither) or derived
  from the source aspect (≈1/3 of the source width, clamped 240–960).

### 4.3 The minimize gesture (computer-use, one-shot)

`pip_arm` encodes a product gesture: *the user minimizes a window and it
comes back as a floating mirror.* Semantics:

- **Edge-triggered.** Only the minimize transition fires it; a window that
  was already minimized must be restored and minimized again.
- **One-shot.** It fires once, then disarms — whether it opened a mirror or
  found one already open. On open failure the arm is kept (a retry is a new
  minimize).
- **Arm ≠ session.** `pip_status` reports `armed` separately from
  `sessions`. An arm outlives its window's destruction (the entry stays
  listed and `pip_disarm` still reports true) — deliberate: the arm is a
  stored intent, not a live resource.
- Resolution can fail (`No AX window element for windowId=…`) — the user
  gets a verbatim error, not a silent miss.

### 4.4 The shared rule hiding in both

All three triggers implement the same sentence:

> **A mirror replaces a surface that left the user's view.**

The browser computes "left the view" continuously (blur/minimize/hide);
computer-use computes it once per arm (minimize) or takes it as the agent's
explicit judgment (`pip_open` — the agent opens a mirror precisely because
its window is not where the user can see it). Section 14 discusses unifying
them into one rule.

## 5. The floater — what the user sees

Both systems converge on the same floater contract:

| Property | Behavior |
|---|---|
| Z-order | Always on top, floating level; on every Space; over full-screen apps |
| Activation | Non-activating: takes no key focus, keeps the user's app active |
| Chrome | Frameless, rounded, vibrancy/HUD material, shadow. No taskbar/Dock button |
| Size | Resizable with a minimum (≈200×150); aspect follows the source |
| Input surface | The whole panel is a drag handle. Only controls opt out |
| Controls | Hidden until hovered ("control fog"): **expand** (bring the real surface forward) and **close**. More than one item → a **chip switcher** also fades in |
| Idle look | "Waiting for the page…" / "Waiting for the screen…" over the empty stage |
| Completion | Closing an item plays a short scale-fade (~420 ms), then retires it |

The controls are few on purpose: expand transfers the user's attention to
the real surface (the one case where taking the user *to* the work is
wanted); close retires the item — closing the last item closes the window.

### 5.1 Placement

Two anchoring strategies, one rule — *dock near the corner the user already
associates with transient UI, and never cover the work*:

- **Browser stack:** bottom-right of the window the user is working in
  (largest visible managed window), 16 pt margins, clamped inside the work
  area; falls back to bottom-right of the display under the cursor. The
  floater **follows its reference window** when the user moves it.
- **Desktop floaters:** top-right of the main screen, cascading 28 pt
  down-left per floater — visually just under the menu bar, the macOS home
  of floating status.

Position and size persist per display (`pip-stack-state.json`). One
polishing touch: the floater height fits to the content's aspect once per
item, so a mirror doesn't letterbox dead space for its whole life.

### 5.2 The stack — one window, many mirrors

The browser treats PiP as **one floater holding a stack of presentations**:

- Newest presentation becomes active automatically.
- Two or more items → chips (icon by `kind` + label) switch between them.
- Invalidate plays the completion effect and removes the item; the last
  item's close hides the window.
- A whole owner can be flushed (`invalidateThreadPresentations`).

Desktop PiP instead gives every mirrored window its own floater (keyed by
`CGWindowID`). The trade is explicit: per-window floaters are honest about
what is being captured and torn down per source; a stack is better at
staying out of the user's way when items are transient and numerous.

## 6. The video inside

Two frame channels, one contract — *the mirror shows the current state of
the source, even when the source can't be seen*:

| | Browser presentations | Desktop floaters |
|---|---|---|
| Source | The agent's page in its window | Any macOS window by id |
| Transport | Pull: the panel polls a frame endpoint every ~220 ms | Push: native capture stream, ~30 fps |
| Frame | JPEG (1024×768 cap, q≈55) | BGRA at the source's backing scale |
| Behind occlusion | Works — frames come from the page, not the screen | Works — the texture exists even for covered/minimized windows |
| Backstop | One-shot screenshot if no streamed frame yet | backing-store read when the stream fails |

Design notes:

- **Pull vs push is a latency/cost choice, not a quality gap.** Polling at
  ~4.5 fps is enough to supervise a browser task and costs almost nothing
  when idle (frames stop when the item drops). The desktop mirror is a
  continuous video because it shares semantics with recordings.
- **Fit, don't stretch.** Content is aspect-fit; the floater may fit its
  own height to content once per item rather than squashing the stream.
- **The "first frame" is a state.** `has_first_frame` / `last_frame_age_ms`
  are reported per session so the agent knows whether the user is actually
  seeing video yet.
- **The user's own cursor is composited or not by explicit choice**
  (`showsCursor` default on; `--pip-hide-hw-cursor` opts it out) — whether
  the user's pointer belongs in the mirror is a product decision, not an
  accident of the capture path.

## 7. Showing the agent's work inside the mirror

Supervising an agent means watching its actions, not just its output. The
mirror is the sanctioned place to do that:

- **Virtual cursor.** A soft dot that glides to the point the agent touched,
  pulses on click. Rendered *inside the panel only* — never composited onto
  the user's real windows (invariant §3.4).
- **Action badges.** Scroll and typing get a small transient badge (an
  arrow pair, a keyboard glyph) rather than moving a fake cursor.
- **Delivery.** Actions broadcast their point on a bus
  (`minami.lens.*`); every open panel maps the screen point through its own
  live source rect (letterbox-corrected, v-flipped) and drops points
  outside the mirrored window. Mapping is done against the *live* source
  frame, because windows move.
- **Opt-in.** The lens is off unless enabled (`--lens`); the user's hardware
  cursor in the stream is also a deliberate choice (§6).

## 8. Live zoom — the camera, not the video

`pip_zoom` adds a virtual camera that pans/zooms the mirror around agent
activity. It is the same idea the recording exporter uses (click → ease in,
follow, idle out) pushed live into the panel:

| Setting | Range | Default |
|---|---|---|
| `enabled` | — | off |
| `scale` | 1–5 | 1.8 |
| `idle_ms` | 500–30 000 | 2500 |

Rules:

- **Follows work, not the mouse.** The camera eases to where the agent
  clicked or dragged, follows activity that leaves a central safe zone
  (~25% inset), and returns to the whole window after `idle_ms`. The user's
  own pointer never moves the camera; typing and scrolling alone don't
  extend the idle timer.
- **Scoped by identity, not position.** Activity drives a mirror only when
  it carries the session's pid + window id (invariant §3.5).
- **Off by default and process-local.** `pip_zoom` without `window_id` sets
  current sessions and future defaults (including mirrors opened by arms);
  with `window_id` it configures that floater. It never opens, resizes or
  focuses anything.
- **Animation is independent of frame arrival.** A 60 Hz camera timer
  transforms the texture; the source still delivers at its own cadence —
  idle windows stay silky while a static page never burns frames.
- **Live ≠ export.** The live camera reacts to actions it just saw; the
  exporter's click-clustering anticipates future clicks and runs a heavier
  filter chain. Sharing the easing curve keeps them perceptually the same.

## 9. Lifecycle — who closes what

| Event | Browser stack | Desktop floater |
|---|---|---|
| Source destroyed | Item dropped; last item closes the window | Session closes its own floater |
| Owning app quits | — | All of that pid's sessions close; its arms disarm |
| User closes floater | Window closes, items retire | `close()` → full session teardown |
| Duplicate open | Same id updates the item | Brings the floater forward |
| Stream error | Waiting state / one-shot fallback | The session closes itself |

Teardown of a desktop session is total: stream stopped, destroy-observer
detached, lens subscriptions removed, zoom timer invalidated, floater
closed (invariant §3.7). When the window element can't be resolved (a real
macOS reality), the destroy watch falls back to the app element and
re-checks the window list once (~300 ms) before closing — AX deaths run
ahead of window-list removal.

The browser stack additionally knows **why** an item ended: completing an
item plays its close-out effect; invalidating a thread's presentations
clears its whole batch.

## 10. The agent-facing wire surface

### 10.1 Computer-use MCP tools (contract-frozen subset + Minami additions)

| Tool | Contract |
|---|---|
| `pip_open` | `{window_id\|bundle/pid+title?, width?, height?}` → `{opened, session:{window_id, pid, title, floater_frame{x,y,w,h}, has_first_frame, last_frame_age_ms}}`. Partial size → verbatim `invalid_arg` |
| `pip_status` | → `{sessions:[…], armed:[…]}` — mirrors and intents, never conflated |
| `pip_close` | `{window_id}` → `{closed:Bool,window_id}`; `{all:true}` → `{closed:"all"}`. `all` wins over a bad id |
| `pip_arm` | `{window_id+pid}` or `{bundle/pid+title?}` → `{armed:{window_id,pid,title}}`. Duplicate arm = no-op success |
| `pip_disarm` | `{window_id}` → `{disarmed:Bool}`; `{all:true}` |
| `pip_zoom` | `{enabled?,scale?,idle_ms?,window_id?}` → settings + `{scope: all_and_future\|window}`; empty read returns current settings |

Daemon-only knobs: `--lens` (virtual cursor), `--pip-hide-hw-cursor`.

### 10.2 Browser HTTP surface

```
GET  /api/pip/state                      → {open, activeItemId, items[], bounds}
POST /api/pip/present    {id,kind,label,workspace,threadId?}
POST /api/pip/invalidate {id?} | {threadId?}
POST /api/pip/hide
POST /api/pip/move       {x,y}
GET  /api/pip/frame?item=<id>            → {success,image_base64,url,title,cursor?}
GET  /api/iab/pip/frame                  (managed-window frame)
POST /api/iab/pip/{show,hide,toggle}     (preview facade)
```

Auto-present is wired by the host, not by any API call (§4.1).

## 11. Privacy, permission, trust

- **Mirroring sees more than the user can.** A covered or minimized window
  is invisible on screen but fully visible in its mirror. That is the
  feature — and it must never leak outside it: frames stay in-process or on
  the loopback API; nothing about PiP exports pixels anywhere else.
- **The capture permission belongs to the product.** On macOS the daemon's
  Screen Recording grant rides on the responsible (launching) process —
  the harness that spawned it, not the user-facing app. First capture may
  surface the system prompt; a denied grant must degrade to a fixable
  state, not hang (invariant §3.6).
- **The mirror is not a backdoor to input.** Even "harmless" input
  (scrolling the mirror to scroll the page) is out — it blurs view-only
  (§3.1) and would make the panel a remote control in disguise.
- **What's in the mirror is what the agent sees.** No privacy boundary is
  crossed by mirroring: the agent already owns these surfaces. The PiP
  user's consent is visual, not legal — they can close any mirror.

## 12. Failure modes and their stories

| Failure | User-visible outcome |
|---|---|
| No frames yet | "Waiting for the page…" / "Waiting for the screen…" |
| Source closed mid-mirror | Mirror closes (or its item completes and retires) |
| App quits | All its mirrors close |
| Arm on an unresolvable window | Verbatim error; no silent drop |
| Permission missing | First capture fails → fixable state, logged cause |
| Two items fight for the floater | Stack: newest wins active; the user switches chips |

## 13. What the two implementations actually share

| Design element | Browser | Computer-use |
|---|---|---|
| Trigger model | Continuous watch rule (auto) | Explicit open + one-shot minimize arm |
| Item model | Stack: one window, id-keyed items, chips | Per-window floaters, id-keyed sessions |
| Placement | Bottom-right of reference window, follows it | Top-right cascade |
| Frames | Pull ~220 ms JPEG | Push ~30 fps BGRA |
| Agent cursor | Normalized cursor point in the frame payload | Lens broadcast → in-panel layers |
| Zoom | (not present) | Live camera + exported auto-zoom |
| Persistence | Floater bounds per display | — |
| Wire discipline | Frozen upstream surface + documented standalone deltas | Frozen 23-tool surface; pip_*/record_*/zoom_* is the free-design lane |

The intent is visibly the same product: the browser's item model already
reserves a `computer` kind, and its stack, chrome, control-fog and cursor
rules match the desktop floater's. They are two halves of one design.

## 14. Where this design goes next

1. **One trigger rule.** Let `pip_arm` learn the browser's watch rule —
   "mirror while unwatched" for any window, not only on minimize — and let
   browser items accept explicit presentation from the agent (they already
   do via `/present`; promote it to the tool surface).
2. **`computer:` items in the stack.** The browser's PiP page and chip
   switcher already carry the kind; the frame route returns a waiting
   message. Feeding the desktop stream into the stack would give the agent
   one PiP for everything, with per-item teardown preserved.
3. **Bidirectional presence.** The mirror knows what the agent sees; the
   agent currently knows little about the mirror (only `has_first_frame`).
   A `pip_observe` state (item visible, user watching it, last interaction)
   would let the agent place notices where the user actually looks.
4. **Input stays forbidden — but annotation may not.** A "point at this in
   the mirror and tell the agent" gesture (the OpenLoop-style
   annotation-as-context pattern) is the one user→agent path the mirror can
   host without becoming a remote control.
5. **Recording ↔ mirror parity.** Live zoom already shares the exporter's
   easing. A `record` mode bound to an existing mirror's session
   ("record what the user is watching") would close the loop.

## 15. Non-goals

- Remote control, input forwarding, or any user gesture on the mirror that
  mutates the source.
- Multi-user / networked mirroring. Everything stays on this machine.
- A general floating-widget host: PiP mirrors surfaces, not arbitrary UI.
- Re-implementing OS picture-in-picture (Safari/AVKit): PiP mirrors the
  *agent's* surfaces, not video elements.
