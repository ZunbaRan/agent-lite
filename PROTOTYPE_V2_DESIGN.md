# Agent Lite — Prototype v2 design

> Status: planner proposal, 2026-11-10. Extends `MVP_PLAN.md` (does not replace
> it) and reuses `OPENLOOP_DESIGN.md` ideas: three surfaces (§4), generation
> channels (§8), boards (§9), linkage (§10), annotation-as-context (§11).
> Prototype: https://claude.ai/artifact/VoAkpFwyjwxrtaAhCawNUH. Previous state
> tagged in `prototype/tags/v1-pieces-windows-trace/`.

Four additions, in the order they appear in the prototype:

1. Composer suggestions
2. Contract review: a multi-window workspace, launched from the floating ball
3. Windows as artifacts: edit → submit → agent reads the diff; the agent builds apps
4. Window manager and groups

---

## 1. Composer suggestions

**Why:** a blank input is the same problem as a blank chat box. Chips solve it
before the user types; suggestions solve it while they type.

| State | Shows |
|---|---|
| Focused, empty | Up to 4 floating suggestions above the input, ranked from context |
| 1+ characters | Suggestions filtered by what was typed, plus an inline ghost completion |

Context sources (local, no model call, same ranker as chips): clipboard
change, a file dropped or open, unsent window changes, due/overdue items, the
last turn's follow-ups, the active workspace.

Each suggestion shows *why* it is there in one short tag ("clipboard",
"3 unsent changes", "contract open"). Keys: `Tab` accepts the ghost text,
`↑`/`↓` move, `Enter` sends the highlighted one, `Esc` closes the list first,
then the panel.

Rule: suggestions never send by themselves. Picking one fills or sends the
prompt exactly as if typed.

---

## 2. Contract review (the first "big" app)

### 2.1 Entry: the floating ball becomes a launcher

- Click: opens chat (unchanged).
- Hover: four petals fan out — Chat, Contract review, Windows, Build an app.
- **Drop target:** drag a `.docx`/`.pdf` onto the ball → it swells ("Drop to
  review") → the contract review turn starts. This is the most natural entry
  for document work: no typing at all.

### 2.2 Shape: one app, five windows, wired together

App ID `contract`, color teal. Windows are a **group** (see §4) that opens and
closes together.

| Window | ID | Job | Edits the user can make |
|---|---|---|---|
| Document | `contract:doc` | Clauses with risk highlights in the margin | Edit clause text |
| Issues | `contract:issues` | Risks by severity, status, filter | Accept / reject |
| Clause | `contract:clause` | One issue: original vs. suggested redline, the rule | Accept, reject, edit |
| Playbook | `contract:playbook` | Company standards with thresholds | Change a threshold |
| Summary | `contract:summary` | Risk score, counts, approval / export | — |

### 2.3 Wiring (OpenLoop §10: data, not agent round-trips)

| Event | Emitted by | Consumed by | Effect |
|---|---|---|---|
| `contract:clause:select` | Document, Issues | Document, Clause | Scroll to and highlight the clause; Clause shows its issue |
| `contract:issue:resolve` | Clause, Issues | Document, Issues, Summary | Apply/waive the redline, recount the score |
| `contract:rule:focus` | Clause | Playbook, Issues | Highlight the rule and the issues that break it |
| `contract:rule:change` | Playbook | Issues, Summary | Re-check thresholds locally |
| `contract:doc:edit` | Document | Issues, Summary | Mark the issue "edited" |

When a link fires, the prototype briefly draws a line between the two windows,
so the wiring is visible.

### 2.4 Agent tools (MCP, server `lite`)

`contract_parse(file)` → clauses · `playbook_check(clauses)` → issues ·
`open_workspace(app)` · `clause_update(id, text)` (shows Before → After, with
undo) · `draft_email(to, points)` → result card.

Agent turns in the prototype: drop file → parse → check → open the workspace →
summary reply. Chips afterwards: "Fix the 2 high-risk issues", "Explain the
liability clause", "Draft an email to the supplier", "Build a renewal tracker".

### 2.5 Delivery slices (after the MVP)

1. Document + Issues + Clause with local wiring; parse and check run as one tool call.
2. Playbook editing and re-checking; Summary.
3. Redline export (docx with tracked changes); approval via Feishu (plan §13).
4. Clause library and history per counterparty.

---

## 3. Windows as artifacts, and agent-built apps

### 3.1 Edit → submit → diff

Each workspace window holds a **revision**. User edits are applied at once
(the rule in plan §7.6 still holds) and counted as *unsent changes* on the
group ("rev 4 · 3 unsent"). **Submit** sends them as one structured message:

```
{ kind: "submission", group: "contract", rev: 4,
  changes: [{ window, target, op, before, after }] }
```

Two channels now exist, on purpose:

| Channel | Trigger | Used for |
|---|---|---|
| Context queue (MVP) | Implicit, rides along with the next message | Small personal actions (tick a todo) |
| Submission (v2) | Explicit Submit | Document work, where the user decides when the agent should look |

### 3.2 The agent does not always reply

The agent reads a submission and picks one of three reply policies (shown in
the trace as a `decide_reply` step):

| Policy | When | What the user sees |
|---|---|---|
| `silent` | Changes match the playbook (accepted suggestions) | One quiet line: "Read 3 changes · no reply needed" |
| `brief` | Changes need a local recount | Short reply, maybe chips |
| `flag` | An edit breaks a rule or conflicts with another clause | Reply with the problem and a fix chip |

### 3.3 Two ways to assemble UI (OpenLoop §4 surfaces, §8 channels)

| | Interactive UI ("Claude type") | HTML artifact ("Codex type") |
|---|---|---|
| Made of | Native component kit, declarative schema | One generated HTML file |
| Runs in | Agent Lite's own renderer | Sandboxed web view, no network |
| Good for | Lists, forms, cards, anything editable and wired | Charts, timelines, one-off visuals |
| Theming | Follows app colors automatically | Uses the exported design tokens |
| Channel | Inline tool arguments (small) | File channel (`artifact_write`) |

### 3.4 Agent-built apps (OpenLoop "local app")

Flow, as in the prototype ("Build a renewal tracker"):

1. `app_plan` → a **plan card**: data, windows (and which surface each uses),
   wiring, when to suggest the app. Nothing is built yet.
2. The user clicks Build (or edits the plan in chat).
3. `app_scaffold` → `data_create` → `ui_assemble` (native list) →
   `artifact_write` (HTML timeline) → `registry_register`.
4. Windows appear while they are assembled; the app joins the registry, gets a
   color (pink = user-built) and its own chips.

The host validates every step (OpenLoop §8: the last gate is server-side and
errors are readable by the agent).

---

## 4. Window manager and groups

- **Group** = a named set of windows with a color. Default groups come from
  the app (Personal, Agent internals, Contract review, Renewal tracker); the
  user can rename them, create new ones and move windows between them.
- **Manager** (dock → Manage, or the ball's Windows petal): a full-screen
  sheet with one lane per group, window cards you drag between lanes, and per
  group Show/Hide, Focus (hide all others), Tidy and Close.
- Hidden groups sit in the dock as pills; one click brings them back.
- Opening a workspace focuses its group and tucks the others into the dock.
- Limits: 12 windows open at once (raised from the MVP's 2).
- Persistence (build): groups and positions are saved per workspace, like
  OpenLoop boards (§9), with per-window error placeholders.

---

## 5. Effect on the MVP plan

| Item | MVP | Later |
|---|---|---|
| Composer suggestions | Yes (cheap, local ranker) | — |
| Draggable windows, Tidy/Stack, groups, manager | Drag + Tidy | Stack, manager, persistence |
| Trace window | Yes (uses Pi RPC events already parsed) | Hooks and diff views |
| Submission channel + reply policy | — | v2, with contract review |
| Contract review | — | First app after the MVP |
| Agent-built apps (both surfaces) | — | After contract review |

The decisions above should be logged in `MVP_PLAN.md` §1.2 when the build starts.
