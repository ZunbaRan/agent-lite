# Spikes (milestone M0)

Results of the spikes in `MVP_PLAN.md` §9 and `HANDOFF.md` §6.2, run on
2026-11-10 on the owner's Mac (macOS, arm64, Go 1.27.3, MyGo v0.7.4).

| Spike | Result |
|---|---|
| S1 Focus | **Pass (automatic checks); manual check left** |
| S2 Chip layer | **Fallback taken** (chips inside the card) |
| S3 Pi + MCP | **Pass** |
| S4 Blocking confirm | **Pass** |
| S5 Latency | **Waiting for the API key** (fake-model numbers below) |
| S9 Window bounds | **Half done** |
| S10 Clipboard watch | **Pass** |

---

## S3 — Pi + MCP

- **What:** `spikes/pimcp`. A go-sdk v1.8.0 MCP server on 127.0.0.1 with a
  bearer token, a fake OpenAI-compatible model on 127.0.0.1 (so no key and
  nothing leaves the Mac), and Pi 1.4.0 in RPC mode with the flags from
  plan §6.2, `PI_CODING_AGENT_DIR` set and `HOME` pointed at a scratch folder.
- **Result:**
  - The model's request declares exactly `mcp__lite__show_chips` and
    `mcp__lite__todo_delete`. `--no-builtin-tools` removes read/bash/edit/write
    and keeps MCP tools.
  - `SYSTEM.md` from the agent dir replaces Pi's prompt (213 chars, ours).
  - Pi negotiated MCP protocol `2025-11-25` with the SDK's stateful default.
  - A request without the token gets 401.
  - Invalid chip IDs come back as a tool error and the model's retry
    succeeds.
  - Startup to the first `get_state` answer: 255 ms.
  - Nothing was written under the scratch `HOME`. Pi writes `auth.json` and
    `models-store.json` into the agent dir.
- **Notes:**
  - Pi names MCP tools `mcp__lite__<tool>`, and the tool events carry that
    name (the RPC client strips the prefix).
  - npm skips the packages' install scripts (`protobufjs` postinstall), and
    Pi runs without them.
- **Decision:** as planned. Also, the app installs its own pinned Pi copy (plan §6.2).
- Regression test: `internal/agent/pi` (`PI_BIN=… go test`) covers a tool
  call, streamed text containing U+2028, a message starting with `/` (it
  reaches the model as text, not as a Pi command), and restart after a crash.

## S4 — Blocking confirm

- **What:** `todo_delete` blocks in the handler until a decision arrives.
- **Result:**
  - Confirm after 3 s returns "deleted 2".
  - Cancel after 1 s returns "rejected by user".
  - `abort` during the wait settles the run in 3 ms and cancels the
    handler's context.
  - Pi's `timeout: 300` covers the 120 s card.
- **Decision:** as planned. The shell marks a card "No answer. Nothing
  changed." when its context ends.

## S5 — Latency

- **Fake model on 127.0.0.1:** first `text_delta` 45 ms after `prompt`.
  That is Pi plus RPC overhead only.
- **DeepSeek:** not measured. It needs the owner's API key, entered in the
  app's setup card. To run it:
  `DEEPSEEK_API_KEY=… go run ./spikes/pimcp -pi <pi> -work <tmp> -live -runs 10 -thinking low`
  (and the same with `-thinking off`).

## S1 — Focus

- **Built:**
  - The chat panel and the fragments are MyGo panels (`Panel: true`). The
    plan's flyouts were replaced (see below).
  - The panel hides on blur only when neither it, a fragment, nor the ball
    has the keyboard. The check runs 120 ms after the blur.
- **Checked automatically (smoke run of the built app):**
  - Finder active → the panel shows (second launch) → Finder is still the
    front app. The panel doesn't take activation.
  - Activating Finder hides the panel.
- **Left for a manual check:** typing in the panel and in a fragment's text
  field while another app is active, and clicking between the panel and a
  fragment without the panel hiding.
- **Decision:** fragments are panels placed beside the chat panel, not
  `NewFlyout`s. A focusable flyout closes when the user clicks the panel,
  and a non-focusable one cannot take text (the todo quick-add, searches).
  Panels can do both. They follow the panel when it moves.

## S2 — Chip layer

- **Decision:** the fallback. Chips sit in a rail inside the card, above
  the input. This removes the click-through margin and its pointer polling
  from the MVP. Revisit after the user test (§14 question 5).

## S9 — Other apps' window bounds (v4 bottom layer)

- **What:** `macos.WindowBounds()` (CGWindowListCopyWindowInfo through
  purego). Spike tool: `spikes/clipwatch -bounds`.
- **Result:**
  - Bounds and layers of all on-screen windows come back.
  - Run from the terminal, titles came back too, because the terminal has
    Screen Recording permission. So "bounds without permission" is still
    unproven; it needs a run from the packaged app, which has none.
- **Level:** cards should sit at the desktop *icon* level + 1. Desktop
  level + 1 is under Finder's icons.
- **Status:** not used by the MVP shell (no bottom-layer cards in the MVP
  build; see `MVP_PLAN.md` §1.2).

## S10 — Clipboard watch

- **What:** `spikes/clipwatch`, plus smoke runs of the built app.
- **Result:**
  - `NSPasteboard.changeCount`, the raw types and the front app's bundle
    ID all read fine through purego.
  - Polling every 500 ms for 20 s: 12 ms CPU (0.06%).
  - A copy marked `org.nspasteboard.ConcealedType` is detected, and the
    built app does not store it (checked end to end).
  - Text and links are stored, with the source app.
- **Note:** the spike and the smoke runs wrote test strings to the owner's
  clipboard. The later runs saved and restored the text on it.
