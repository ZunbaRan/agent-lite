# Agent Lite — Prototype v4 design

> Status: planner proposal, 2026-11-10. Extends `PROTOTYPE_V3_DESIGN.md`.
> Prototype: https://claude.ai/artifact/VoAkpFwyjwxrtaAhCawNUH (Version 13).
> The previous state is tagged in `prototype/tags/v3-hands-piles-lite/`.

The theme is the agent and the person working together. The agent works on
its own cards, the person can see it working, and it never takes over the
person's mouse, focus or apps.

Three additions:

1. Stow: every card goes into the background and comes back with one click
2. The agent works on the cards with its own pointer, and waits while you use a card
3. Cards sit on the bottom layer: your apps go on top, and the cards move out of their way

---

## 1. Stow

- **Dock → Stow.** Every card shrinks into a pill on the **shelf**, a column at
  the bottom-left of the desktop. The cards closest to the shelf go first
  (55 ms apart), so they sweep in. The same button then reads **Restore N**.
- **Stowed means running in the background.** Turns keep going. A pill shows
  what is happening:
  - `writing…` (or whatever the agent is doing on it): a shimmer runs across the pill
  - `running`: the trace during a turn, the PiP mirror while it works
  - `+2 new`: the agent changed it while it was stowed
  - `no room`: tucked away by the layout (§3), not by you
  - `idle`
- The shelf header says "4 in the background · 1 running" and has a Restore
  button, so cards can come back even when the dock is hidden.
- **Click a pill** to bring back just that card. **Restore** brings them all
  back to where they were (their positions are kept; a stowed card only
  *renders* as a pill).
- While everything is stowed, cards the agent opens go straight to the shelf
  marked "new". Cards you open yourself come out as usual.
- The PiP mirror stows too, as a lime pill. Restoring it plays its open animation again.
- Build note: the shelf is Agent Lite chrome, like the dock, so it stays
  above your apps. A stowed card keeps its window and its MCP subscriptions;
  only the view collapses.

---

## 2. The agent works on the cards

The agent can now change the cards directly instead of only replying in chat,
and you can see it happen.

| Signal | What it shows |
|---|---|
| Agent pointer | A lime arrow labeled "Agent · writing". It is drawn inside the card layer and moves between cards and rows. **It is not your cursor**: the real pointer and keyboard focus never move |
| Ring | The card being worked on has a moving lime-and-lilac ring and a header badge |
| Row effects | New rows the agent writes glow lime and show a typing caret. Rows it flags (overdue todos) glow tomato. Clicks show a ripple |
| Yield | If your pointer is on the card it wants (or you are dragging it), it waits at the card's corner in amber ("waiting for you") and the trace shows a `before_tool · yield` hook until you leave. Nothing is written under your hand |
| Your view | It never navigates your card. A note it writes appears in the list; your open note stays open |
| Done | The pointer fades out and the rings go away |

Scenario 18, "Get me ready for stand-up":

1. Puts out Todos, Notes and Reminders
2. Reads Todos and flags the 2 overdue items
3. Writes a "Stand-up · Tue" note
4. Adds a follow-up todo
5. Attaches the note to the 9:50 reminder

Every step is a normal tool call in the trace. Each tool says which card it
touches (`card: 'note'`), which is what the yield check uses.

Build notes:

- The pointer is the same idea as the PiP virtual cursor (PIP_DESIGN §3.4),
  applied to our own cards instead of a mirror.
- The tool result names the card and the row, and the host animates the
  pointer from that. The model never sends coordinates.
- Hover is the yield signal in the prototype. The build should also count
  keyboard focus inside the card and the last 2 s of input.

---

## 3. Cards on the bottom layer

Settings live in the rail under **Cards layer**: **Bottom** (the default) or
**Floating** (v3 behavior), plus a **Make room around my apps** switch.

| | Bottom (v4) | Floating (v3) |
|---|---|---|
| Stacking | Desktop, then cards, then your apps, then Agent Lite's panel, capsule, shelf, dock and PiP | Your apps, then cards, then the panel |
| When the panel hides | Cards stay on the desktop, with the dock | Cards hide with it (only the PiP stays) |
| Opening a card | Does not pop the panel | Opens the panel |

**Making room.** A card never covers your work, and your work never hides a card for long:

- **Tidy** uses only the parts of each column that no app covers. If the
  columns are full, a card takes any clear spot. If there is no clear spot,
  it goes onto the shelf as `no room`, and comes back once there is room.
- **Free placement**: a card more than 12% covered slides to the nearest clear
  spot and remembers its **home**. When the app moves away, the card goes back
  home.
- **By group**: whole piles move to a clear spot. Loose cards act like free cards.
- **While you drag an app**, the cards move out of its way every 220 ms. When
  you let go, a hint says what happened ("2 cards made room for Safari").
- **Dropping a card under an app** slides it to the nearest clear spot.
- **The panel** sits above the cards. Tidy already keeps the cards to its left.
- **Exception**: the card you are holding rises above everything until you drop it.

Scenario 19: three cards are open, and a Safari window slides in over them.
The cards make room. Drag Safari or TextEdit around to watch the cards move,
or close Safari with its red dot to watch them go back home.

Build notes (MyGo, macOS):

- Cards become windows at desktop level (`kCGDesktopWindowLevel + 1`), so
  every normal app window sits above them. Mission Control and Show Desktop
  then treat them like desktop icons.
- To make room, the host needs app window frames. It reads them with
  `CGWindowListCopyWindowInfo` (bounds and layer only, no window contents).
  Reading the bounds of other apps' windows needs no Screen Recording
  permission; titles do, and we don't need titles. **Spike S9** checks this.
  The data stays on this machine.
- The panel, capsule, shelf, dock and PiP stay non-activating floating panels
  (plan §6.5).

---

## 4. Effect on the MVP plan

| Item | MVP | Later |
|---|---|---|
| Stow and shelf | Yes. Cheap, and it fixes "too many cards" without closing them | — |
| Agent pointer on our cards, plus yield | The ring, badge and row effects, plus the yield on hover/focus | The animated pointer, with the PiP work |
| Bottom layer | Yes, as the default, if S9 passes | — |
| Making room around apps | Tidy only | Free placement with home, piles |

These decisions should be logged in `MVP_PLAN.md` §1.2 when the build starts.
