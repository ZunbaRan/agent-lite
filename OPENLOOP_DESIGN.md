# OpenLoop — Design Document

> Status: consolidated design baseline. Abstracted from implementation — no
> framework, runtime, storage engine, or vendor protocol is assumed. Where a
> mechanism was adopted rather than invented, that decision is stated; concrete
> choices are deliberately omitted.

---

## 1. Vision

**The product itself is the agent.** Not "a traditional application with agent
features added", but a system in which the agent generates the interface,
connects the data, and assembles the artifact — and in which every artifact
remains an object the agent can read, invoke, and modify.

The name describes the working loop, which is kept deliberately *open*:

```
user intent ──► agent generates components
                    │
                    ▼
        components registered as named resources
                    │
                    ▼
        user composes them into a personal workbench
                    │
                    ▼
        user interaction (select, annotate, link) produces
        structured context ──► back to the agent ──► regenerate
```

No stage closes the loop. Generated artifacts are not terminal output; they are
materials in an ongoing conversation between the agent and the user's own
assembly decisions.

Two supply axes feed the same loop:

| Axis | Statement | Nature |
|---|---|---|
| Ecosystem | Third parties deliver "packs" against a published contract | External supply |
| Local development | Users develop their own components *through* the agent; the platform supplies backend + storage | Self-sufficiency |

---

## 2. Design principles

Every mechanism below is a consequence of these eight principles.

**P1 — Plugins are agent-addressable objects.** A plugin's source, skills,
resources, and errors are all legible to the agent. Readability of the plugin
itself is a design requirement, not a byproduct.

**P2 — Naming is addressing.** Every resource carries a globally unique ID of
the form `namespace:name`. Uniqueness is enforced at registration, which
eliminates the entire conflict-resolution apparatus — no priorities, no intent
tables, no disambiguation rules. The same ID threads through invocation rules,
composition provenance, and resource listings.

**P3 — Contracts are machine-legible.** A "skill" document *is* the API
documentation: when to invoke, parameter contracts, examples, anti-patterns.
Validation errors are written *for the agent* — expected shape, actual value,
legal ranges — so that "read error → correct → retry" is the designed failure
path. Fail closed at the server, fail informatively at the caller.

**P4 — Trust is a runtime boundary, not a vetting process.** The system does
not sign, fingerprint, or review code. It separates *curated* code (runs in the
host) from *generated/foreign* code (runs in an isolated sandbox), and grants
capabilities in explicit tiers. Because untrusted code never executes in the
host, signing and marketplace machinery are unnecessary.

**P5 — Capabilities are tiered and opt-in.** An artifact declares the least
privilege it needs — no scripts / local compute / brokered network — and the
host enforces the declared ceiling. Escalation is explicit in the artifact's
declaration, never ambient.

**P6 — Failure is granular and observable.** A dead remote server degrades to
"those tools are temporarily absent", never kills the host. A corrupt tile
renders a placeholder, never crash-loops the board. A failed fetch keeps stale
data with a marker. Every silent fallback exposes a diagnostic hook — silent
degradation without observability is a defect, not a safety feature.

**P7 — Reuse existing protocols; invent nothing.** Where an established,
adopted standard covers a need (tool discovery, UI-resource binding, sandboxed
app embedding), adopt it wholesale. The platform's surface area is mechanism,
not protocol invention.

**P8 — Local-first; the system keeps itself alive.** No cloud dependency. The
backend is treated as *a fault to repair*, not a degradation path: watchdog
restart, health/repair operations, and an agent-runnable diagnosis tree are
baseline capabilities, not extras.

---

## 3. The APP: one concept, three sources

```
APP = component resources (frontend)
    + API resources (backend endpoints + credentials)
    + skill (invocation rules: when to surface what)
```

Three instances of a single concept:

| Instance | Origin | Notes |
|---|---|---|
| Third-party pack | Delivered by an external developer against the protocol contract | HTML-sandbox surface only (§6) |
| Local app | Built live by the agent at the user's request | Data lands in the local backend (§7) |
| Builtin app | Ships with the platform | Self-proof of the registry + a visible capability catalog |

The builtin app exists for two reasons: it exercises the same registry path as
any other app (the platform eats its own cooking), and it is the first thing a
user sees — "here is what this system can do" is runtime data, not a static
catalog.

### 3.1 Resource addressing

- `namespace:name` is the global ID (`my-crm:dashboard`, `platform:metric-grid`).
- An app may only register resources inside its own namespace.
- The ID appears identically in three places: the skill's invocation rules, the
  workbench tile's provenance record, and the app's resource listing. Because
  it is unique and unchanging, it needs no resolution layer.

### 3.2 The collapsed security model

Per-resource security reduces to **key + domain**: each API resource holds a
credential bound to a domain allowlist. Everything else is carried by runtime
boundaries (§5). Out of scope by decision: package signing, publisher
fingerprints, connector-auth handshakes, marketplace vetting.

---

## 4. Visual output: the three-surface ladder

The agent can express output on three surfaces, separated by granularity and
trust cost:

| Surface | Granularity | Code provenance | Network | Persistence |
|---|---|---|---|---|
| Inline fragment | One small card in the conversation flow | Generated markup | None (hard-off) | Ephemeral |
| Structured panel | Composable widgets in a bounded schema | Curated presets + generated custom | Server-resolved bindings only | Persistable, reusable |
| Free page | Whole document / mini-app | Fully generated | Brokered (opt-in tier) | Replayable artifact |

### 4.1 Routing is a maintained contract

A single routing matrix — *user intent → correct surface* — is the sole source
of truth. Tool descriptions are mirrors of that matrix, not independent prose;
their symmetry is locked by tests. Two disciplines proved necessary:

- **No counts in tool descriptions.** "N presets" drifts; exact numbers live in
  skill bodies only.
- **Ambiguous intents get explicit rows.** Vague requests ("draw me a chart",
  "help me look at this data") are where routers fail; the matrix names the
  preferred surface per fuzzy intent rather than leaving it to improvisation.

### 4.2 The resource ladder inside structured panels

Within the panel surface there is a cost ladder the agent is taught to climb
only as needed:

1. **Preset widget** — zero runtime cost, native theming, bounded schema.
2. **Themed custom** — free structure consuming platform design tokens; still
   follows theme switches.
3. **Fully custom** — arbitrary code in the sandbox lane; pays full isolation
   cost, forfeits contract guarantees.

Half-theming is banned as a class: paired properties (background/foreground,
border/surface) must move together or the artifact breaks on theme change.

### 4.3 Data binding

- Widget code never touches the network. Data arrives as resolved props.
- API sources resolve **server-side**: validated URL, timeout and size caps,
  JSON-only responses, optional path-picking into the payload.
- Refresh policy is declared per widget: resolve-on-load, interval (with a
  floor), manual button. Timers pause when the panel is not visible.
- Failure semantics: keep the last good payload with a stale marker; if none
  exists, an error placeholder with retry. A widget never silently empties.

---

## 5. Execution & trust model

### 5.1 Dual lanes

```
generated/foreign code ──► sandbox lane (isolated origin, declared ceiling)
curated code (presets, reviewed packs) ──► host lane (native rendering, themes)
```

The lane is derivable from the artifact's source type; a panel may mix lanes
cell by cell. Generated code never enters the host render tree — this corrects
the early "execute in host for performance" idea, which was measured and
rejected on isolation grounds.

### 5.2 Capability tiers (opt-in)

| Tier | Meaning | Ceiling |
|---|---|---|
| static | Pure display | No script execution |
| scripts | Local compute permitted | Still fully offline |
| network | Data capability | Network only via the brokered bridge (§5.3) |

Each tier adds exactly one capability. "Network" does not relax script policy;
"scripts" does not relax network policy. Validation of an artifact is relative
to its declared tier — the same source is legal in one tier and rejected in
another.

### 5.3 The brokered bridge

Sandboxed content stays offline. Its only channel to data is a message bridge
to the host:

- The sandbox posts a request tagged with a per-render random token.
- The host validates origin + token, runs the request through SSRF checks
  (no loopback/private ranges by default; loopback requires an explicit,
  deployment-level allowlist), enforces timeout/size caps, and posts the
  result back.
- From inside the sandbox it looks like a single async fetch call; from the
  host's perspective it is one auditable funnel for all generated-code egress.

The same bridge pattern carries theme tokens and resolved data *into* the
sandbox, and size/error reports *out*. Every message is token-authenticated —
per-cell, per-render.

### 5.4 Credentials

- Credentials are **write-only**: a key is stored once; every subsequent read
  returns only `configured: true/false`. Neither the agent nor the frontend
  ever sees the value again.
- A key is bound to a domain allowlist; it cannot be replayed against another
  origin.
- Third-party packs hold their own credentials *inside their own server*; they
  never transit the host at all (§6).

---

## 6. Third-party packs: an adopted protocol

**A third-party pack is a server implementing an established agent-tool
protocol that already defines tool discovery and UI-resource binding. The host
is its client and container.**

The platform invents no packaging format, no handshake, no embedding spec.

### 6.1 Lifecycle

**Connect (once, performed by the agent):**

1. The user gives the agent connection details (server id + endpoint).
2. The host validates and persists the entry, hot-activates a connection
   without restarting, then probes tool discovery.
3. An unreachable server is not a failure: the pack registers in a
   `disconnected` state and self-heals on lazy reconnect.
4. Tools that declare UI bindings land in the registry as *reference
   components* — `{serverId, toolName, resourceUri}` — plus a thin app shell of
   kind `thirdparty`.

**Render (every open):**

1. The container resolves the reference through a refresh endpoint, which
   issues a short-lived, single-purpose authority token.
2. The host fetches the resource content from the server at render time —
   content is never copied to disk, the server is the source of truth.
3. Content renders in the isolated sandbox surface.

**API calls (from inside the sandbox):**

- Sandbox code calls back through a bridge that loops to the server over a
  brokered endpoint, gated by the short-lived token and restricted to tools
  declared app-visible. Credentials stay inside the server.

### 6.2 What is deliberately absent

- No signing, verification, publisher identity, or marketplace — manual
  connect is the trust act; the sandbox is the containment.
- No server-side caching or copying of pack content.
- No second UI surface for third parties (no preset-composition channel for
  external code — that lane is internal-only).
- No install-time manifest format; connect *is* the install.

### 6.3 The "pure API pack" for free

A server with tools but no UI bindings is exactly the "headless pack" case —
zero additional design.

---

## 7. The local backend facade

The platform embeds a small local backend (embedded store + HTTP facade). Its
engine is an implementation detail hidden behind a **controlled facade** — the
only surface the agent, panels, pages, or workbench may speak to.

```
agent ─┐
panels ┼──► facade (skill-documented, agent-facing errors) ──► storage engine
pages ─┤        ▲ swappable; upper layers unchanged on engine swap
bench ─┘
```

Rules:

- **The agent never talks to the engine directly.** Facade errors are
  agent-legible and self-correcting.
- **Data plane is namespaced per app.** A faulty app cannot read another app's
  collections.
- **Secrets are write-only** through the facade (§5.4).

### 7.1 The backend is a fault to repair

Service takeover semantics: persistence is the *required* posture, not a
degraded one. The platform therefore ships:

- **Watchdog** — unexpected engine death restarts it; restart count and last
  error are surfaced via a status endpoint.
- **Health/repair operations** — `health` and `restart` are callable actions.
- **A diagnosis skill** — a symptom → diagnosis → fix decision tree the agent
  can run itself, making the system self-healing end-to-end (the agent can
  kill, observe, and revive its own backend).

### 7.2 Write path

Server-first: a write that fails marks `pendingSync` and mirrors to a local
cache; repeated failures surface a visible degradation banner. On startup,
reconciliation runs *before* authoritative load — if the mirror carries
un-synced edits, they are pushed first. A light polling loop doubles as
recovery detection: facade returns → revalidate → clear the banner.

---

## 8. Generation channels

How the agent *produces* an artifact is itself a designed choice, settled by
measurement rather than preference:

| Channel | Use when | Empirical basis |
|---|---|---|
| Inline structured arguments | Small artifacts | Large inline serialization fails near-deterministically (long nested payloads stringified into tool args collapse); fine at small sizes |
| File channel | Medium artifacts | Write-file is single-encoding and enables a read→edit→rewrite iterate loop |
| Code-generated artifact | Large/complex artifacts | A tiny builder library (defaults for required fields, auto-generated IDs, enum checking at construct time, high-level combinators) eliminates the entire failure class — plus the host tolerates the generator language's looser syntax |

Validation is layered and the last gate is always server-side:

```
generator construct-time checks (fast, located errors)
  → output format legality (structural)
    → host-side validation (fail-closed final gate; errors agent-legible)
```

A drifting generator library can at worst emit something the final gate
rejects informatively — it can never emit something the host executes blindly.

---

## 9. Composition: the workbench

The workbench is where the user takes over. It holds two complementary views:

- **Boards** — free-layout canvases of pinned tiles (drag, resize, overlap,
  multiple boards). This is the consumption/assembly view.
- **Registry** — the app catalog: apps → their component and API resources,
  pin states, credential status. This is the capability view.

Tile semantics:

- Every tile records **provenance**: the resource ID it was pinned from, plus
  the originating session/call. Provenance is what makes refresh, rebuild, and
  audit possible.
- Two tile kinds coexist: **snapshot tiles** (content frozen at pin time;
  replay-stable) and **reference tiles** (render-time resolution against the
  source; live).
- **Per-tile error boundaries** are mandatory: a corrupt tile definition must
  render a placeholder — otherwise a persisted bad tile becomes a permanent
  crash loop on every open.
- Board state persists; on load it reconciles against the registry (missing
  source → "component unavailable" cell, rest of the board intact).

---

## 10. Linkage: inter-component wiring without the agent

Components declare relationships in their definition — wiring is data, not an
agent roundtrip:

```
emits:   [{ event: "{app}:{entity}:{action}", payload: {...$row/$panel refs...} }]
consumes:[{ event: "<matching event name>", param: "<which payload field feeds my param>" }]
```

- Event names share the resource namespace (`{app}:{entity}:{action}`), so
  cross-app collisions are impossible by construction.
- A click on a list row emits; a consuming detail panel maps the payload field
  into its own data parameter and refetches through the refresh endpoint. The
  interaction is deterministic and agent-free — the agent designs the wiring
  once; the user exercises it forever.
- Declarations are inspectable in the resource listing (named chips, relation
  previews), keeping the wiring legible rather than emergent.

---

## 11. The feedback channel: annotation-as-context

The reverse direction — user → agent — gets the same care as generation:

- The user can point at rendered elements (click, marquee-select, text-span)
  on a canvas and attach a note. The client composes a **structured draft** —
  canvas id + revision + target node IDs + the target's own source excerpt +
  the note — and injects it into the message composer.
- **The annotation is API documentation for the agent, not a label for the
  human.** "the rate card is wrong" is zero information; `{canvasId@rev,
  target node id, node source}` is an actionable diff target.
- Injected drafts are drafts. The user reviews, edits, sends — nothing
  auto-sends. This preserves "annotation is a draft, not a command" and avoids
  racing the streaming turn boundary.
- Declared **action nodes** ride the same channel: a button emits its intent +
  whitelisted context back as a draft.
- Practical rules learned the hard way: injected text avoids the surface
  syntax's magic characters (link brackets, mention triggers, ordered-list
  prefixes); multi-line injection is done line-by-line; injection is never
  assumed synchronous — an immediate programmatic send must re-dispatch after
  a delay or the send reads stale composer state.

---

## 12. Lifecycle semantics

- **Immutable snapshots per revision.** Every edit writes a new version;
  history is a chain of self-contained snapshots, so replay and audit are
  free. Size is bounded by schema caps rather than by GC.
- **Snapshot vs. live reference is a per-artifact decision** made explicit in
  the contract — never an implementation accident.
- **Seeding is idempotent and non-destructive.** Builtin resources seed once
  ("exists → skip"); upgrades apply targeted patches to owned entries only and
  never overwrite user modifications.
- **Persisted definitions are plain, diffable files** in the workspace wherever
  feasible — chosen over database storage specifically so the agent can read
  and edit them with ordinary file tools, and so humans can diff them.
- **Self-contained artifacts**: custom code is inlined into the persisted
  definition; external references record name+version and degrade to a
  placeholder when unavailable — never to a whole-panel failure.

---

## 13. Engineering invariants

Distilled operational rules — the ones that were paid for:

1. **Plugin entrypoints are synchronous.** Registration must complete before
   the host proceeds; async setup is fire-and-forget *after* apply.
2. **Cross-plugin communication uses a direct in-process bridge** (a shared
   global registry), not injected callbacks — injected hooks fire unreliably
   across bundle boundaries.
3. **Every optional dependency is lazily loaded** behind a guard that renders
   a visible degradation notice — a disabled sibling package must not take the
   page down.
4. **Every silent fallback gets a diagnostic surface.** Three stacked silent
   catches once hid a storage layer that never persisted for weeks.
5. **Verify at both ends of the content spectrum.** Bugs that always appear
   with minimal content are masked by complex content (extra renders), and
   vice versa.
6. **Single source of truth for routing, naming, counts** — and the truth is
   enforced by contract tests, not by documentation discipline alone.
7. **Injection-then-act is a race.** Never assume injected state is
   synchronously readable; re-dispatch the action after a delay or via the
   target's own commit path.
8. **Measure the element that actually gets compressed** — observers belong on
   the container the layout squeezes, not its inner content box.
9. **Judge layered systems by runtime behavior, not by one layer's config.** A
   flag in one overlay does not mean the merged stack agrees.
10. **Degradation has granularity.** Server → tile → widget → backend each
    degrade in place; nothing escalates to a whole-process or whole-board
    failure by default.

---

## 14. Non-goals

Explicitly out of scope for this design generation:

- Package signing, publisher identity, marketplace, or a package manager for
  third-party packs.
- Multi-user, permissions, org models — the platform is single-user,
  local-first.
- Form-input widgets inside structured panels (no input round-trip in a static
  surface; input needs get their own channel if they arise).
- A second third-party UI surface besides the sandboxed HTML lane.
- Schema-migration machinery until a real evolution demands it.
- CDN-served runtime libraries as a tier (postponed, not rejected).

---

## 15. Glossary

| Term | Meaning |
|---|---|
| APP | A registered bundle: components + APIs + invocation skill |
| Resource ID | `namespace:name`; globally unique; the only addressing scheme |
| Skill | Machine-legible documentation the agent reads to use a capability; *is* the API doc |
| Surface | One of the three visual-output rungs (fragment / panel / page) |
| Lane | Execution trust domain: host (curated) vs. sandbox (generated/foreign) |
| Tier | Declared capability ceiling of a sandboxed artifact (static / scripts / network) |
| Bridge | Token-authenticated message channel between host and sandbox |
| Facade | The controlled API in front of the local backend engine |
| Provenance | A tile's recorded source resource + originating call |
| Relations | Declared emits/consumes event wiring between components |
| Annotation | Structured user→agent context injected as a composer draft |
