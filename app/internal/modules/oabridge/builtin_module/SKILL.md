---
name: artifact-studio
description: >-
  Create, revise, validate, review, and share interactive local Design & Office artifacts using the
  built-in pure-Go `artifact_studio` tool and workspace files: `design` (Claude Design-grade infinite
  canvas of `.dc.html` artboards & clickable prototypes), `design-system` (`tokens.json` -> `tokens.css`
  brand & component system), `slides` (1920x1080 presentation decks with PPTX/PDF export), `sheets`
  (Excel-compatible multi-sheet formula workbooks, pivot tables & charts), `whiteboard` (infinite
  architecture/flow/brainstorm board), and `verify` (side-by-side design-vs-build acceptance viewer).
---

# Design & Office Studio (`artifact_studio`)

Agent Lite ships a zero-Node, 100% pure-Go **Design & Office Studio** runtime. Whenever the user asks for UI/product designs, clickable prototypes, brand/token systems, presentation decks, financial/data spreadsheets, architecture/flow whiteboards, or visual design-vs-implementation verification, prefer `artifact_studio` over raw one-off HTML dumps so the user gets live visual editing, red-pen region annotations, version history, and LAN intranet review links directly inside Workboard's right split pane.

---

## 1. Quick Start Workflow

1. **Create or open an artifact folder** inside the session/project workspace using `artifact_studio`:
   - `action: "create"`, `type: "design" | "design-system" | "slides" | "sheets" | "whiteboard" | "verify"`, `title: "<Descriptive Title>"`, optional `folder: "<relative-or-abs-dir>"`.
   - Returns `{ id, type, root, view_url }`. Workboard automatically opens the live interactive editor in the right split pane when an artifact exists in the active workspace!
2. **Author or update content**:
   - For **`design`**, **`design-system`**, **`slides`**, and **`verify`**: write files directly under `<root>/project/...` (or use `artifact_studio` `write_files`), then run `artifact_studio` `{ action: "check", root }` (and `{ action: "generate", root }` for `design-system` to compile `tokens.json` -> `tokens.css` & `api/*.md`).
   - For **`sheets`**: NEVER hand-edit `sheet/edits.jsonl`. Always use `artifact_studio` `{ action: "sheet_read", root }` and `{ action: "sheet_update", root, payload: { kind: "applyEdits", base: <revision>, edits: [...] } }`, or `{ action: "sheet_export", root, format: "xlsx" | "csv" }`.
   - For **`whiteboard`**: use `artifact_studio` `{ action: "db_read", root }` and `{ action: "db_write", root, writes: [{ op: "set" | "update" | "delete", path: "elements/<id>" | "board/meta", data / patch }] }`.
3. **Upload local images/fonts/videos**:
   - Use `artifact_studio` `{ action: "upload", root, file: "/abs/path/to/image.png" }` (add `group: "Logos"` for `design-system`). Embed the returned `/_blob/<32-hex>` URL in `<img src="/_blob/...">` or whiteboard `image` elements.
4. **Respond to Red-Pen Annotations & Review Comments**:
   - When a user or LAN colleague draws a red box / pins a comment and clicks **Send to Agent**, you receive the exact comment text, DOM/element anchor (e.g. `Main.dc.html#3:1/0`), and any annotated screenshot path.
   - Read open threads with `artifact_studio` `{ action: "comments_read", root }`, make the surgical edit, and reply/resolve via `{ action: "comments_reply", root, thread_id, text, resolve: true }`.
5. **Share on Intranet LAN (Optional)**:
   - `{ action: "share_lan", root, enabled: true, role: "commenter" | "editor" | "viewer" }`. Default is `"commenter"` (colleagues can view, play prototypes, and pin/draw comments without overwriting source files).
6. **Fast Completion Discipline (No Redundant Browser Loops)**:
   - `artifact_studio` `{ action: "check", root }` already validates `.dc.html` `DCLogic`, `<x-dc>`, slide `<section>` structure, asset/blob links, and whiteboard schemas in-process, and `sheet_read` evaluates all Excel formulas in-process via WASM. Once `check` returns `problems: 0` (or `sheet_read` confirms zero formula errors), finish immediately and present your concise summary — do **NOT** launch `agent-browser` / Playwright headless Chrome click loops unless the user explicitly asks for external browser E2E automation.

---

## 2. `design-craft`: Progressive Visual Exploration & Anti-Slop Discipline

When designing UI screens, landing pages, or product flows (`type: "design"`):

### A. Progressive Convergence (Explore Before Converging)
- **Round 1 — 2 to 3 Distinct Visual Directions**: Unless the user already locked a design system, place 2–3 distinct direction artboards side-by-side on `project/canvas.json` (e.g., `OptionA-Editorial.dc.html`, `OptionB-Precision.dc.html`, `OptionC-WarmCraft.dc.html`, spaced `x` by `w + 80`) rather than committing prematurely to a single generic layout.
- **Round 2 — Extract Tokens & Expand Flows**: Once the user picks or mixes a direction, optionally extract `design-system` (`tokens.json` -> `tokens.css`), install it via `artifact_studio` `{ action: "install_design_system", root, source_root }`, and build out interactive multi-state screens (`is_interactive: true`).
- **Round 3 — Side-by-Side Build Verification (`verify`)**: After implementing production code from an approved design, create a `verify` artifact pairing `spec` (the approved artboard/screenshot) on the left with `build` (the live app URL/HTML + CLI test `evidence` + `checks`) on the right.

### B. Anti-AI-Slop 5 Lenses & Name-Swap Test
Before finishing any `design` or `slides` artifact, audit every screen through 5 lenses:
1. **Typography Hierarchy**: Clear contrast between display headlines, section headers, body copy, and tabular numerals (`font-variant-numeric: tabular-nums` on all metrics/prices). Never uniform 14px grey soup.
2. **Surface & Color Restraint**: Banish default purple-blue neon gradients, glowing glassmorphism clichés, and 6 competing accent colors. Commit to an intentional ground, crisp 1px borders/dividers, and ONE purposeful primary accent.
3. **Spatial Rhythm & Density**: Match density to domain (airy editorial vs crisp high-density workbench). Align baselines and maintain consistent inner/outer radii (`outer_radius = inner_radius + padding`).
4. **Authentic Copy & Domain Data**: Write realistic domain copy, real units, plausible edge states, and clear microcopy. Never write `"Lorem ipsum"`, `"Empowering seamless synergy"`, or `"Card Title 1 / 2 / 3"`.
5. **Name-Swap Test**: If you swapped the product's title with `"Generic SaaS Template"` and the screen still looked completely interchangeable, rework its signature focal point, data representation, and visual voice.

---

## 3. Exact File & Payload Reference by Type

### 3.1 `design` (`<root>/project/canvas.json` + `<Board>.dc.html`)
- `project/canvas.json`:
  ```json
  {
    "v": 3,
    "createdOnFiles": { "v": 1, "at": "2026-12-19T12:00:00Z" },
    "title": "Checkout Redesign",
    "launch": { "view": "canvas" },
    "pages": [],
    "boards": {
      "Main.dc.html": { "x": 0, "y": 0, "w": 1280, "h": 820, "title": "Option A — Crisp Split", "is_interactive": true }
    },
    "order": ["Main.dc.html"],
    "notes": {},
    "designSystems": []
  }
  ```
- Each artboard file `<root>/project/<Name>.dc.html` MUST include `<script src="./support.js"></script>` in `<head>` (**NOTE**: `./support.js` is served virtually by the `oabridge` HTTP server — do NOT search for or write `support.js` on disk!), one `<x-dc>...</x-dc>` template block, and one `<script type="text/x-dc" data-dc-script>` `DCLogic` class in `<body>`:
  ```html
  <!doctype html>
  <html lang="zh-CN">
  <head>
    <meta charset="utf-8">
    <title>Option A — Crisp Split</title>
    <script src="./support.js"></script>
  </head>
  <body>
  <x-dc>
  <helmet>
    <style>
      body { margin: 0; font-family: system-ui, -apple-system, sans-serif; background: #f7f5f0; color: #1e1c19; }
    </style>
  </helmet>
  <div style="display: flex; flex-direction: column; gap: 20px; padding: 36px;">
    <h1>{{headline}}</h1>
    <button onClick="{{ toggleAnnual }}" style="padding: 10px 16px; cursor: pointer;">{{ billingLabel }} · {{ priceText }}</button>
    <sc-if value="{{ isAnnual }}" hint-placeholder-val="{{ true }}">
      <span>Save 20% billed annually</span>
    </sc-if>
    <sc-for list="{{ tiers }}" as="tier" hint-placeholder-count="2">
      <div>{{ tier.name }} — ${{ tier.price }}/mo</div>
    </sc-for>
  </div>
  </x-dc>
  <script type="text/x-dc" data-dc-script data-props='{"$preview":{"width":1280,"height":820},"headline":{"editor":"text","default":"Checkout"}}'>
  class Component extends DCLogic {
    state = { annual: true };
    renderVals() {
      const isAnnual = this.state.annual;
      return {
        headline: this.props.headline ?? 'Checkout',
        isAnnual,
        billingLabel: isAnnual ? 'Annual (Save 20%)' : 'Monthly',
        priceText: isAnnual ? '$1,184/mo' : '$1,480/mo',
        toggleAnnual: () => this.setState({ annual: !this.state.annual }),
        tiers: [{ name: 'Pro', price: isAnnual ? 39 : 49 }, { name: 'Enterprise', price: isAnnual ? 159 : 199 }]
      };
    }
  }
  </script>
  </body>
  </html>
  ```

### 3.2 `design-system` (`<root>/project/design-system.json` + `tokens.json`)
- Write `project/tokens.json`:
  ```json
  {
    "name": "Atelier",
    "version": 1,
    "color": {
      "themes": [{ "id": "light", "name": "Light" }, { "id": "dark", "name": "Dark" }],
      "tokens": [
        { "name": "bg-canvas", "value": { "light": "#f7f5f0", "dark": "#161514" }, "usage": "Primary page surface." },
        { "name": "ink-primary", "value": { "light": "#1e1c19", "dark": "#f2efe9" }, "usage": "Primary text." },
        { "name": "accent", "value": { "light": "#c96442", "dark": "#d97757" }, "usage": "Primary CTA." }
      ]
    },
    "type": {
      "families": { "sans": "system-ui, -apple-system, 'PingFang SC', sans-serif" },
      "groups": [{ "name": "Core", "family": "sans", "styles": [{ "name": "h1", "fontSize": "28px", "lineHeight": "34px", "fontWeight": 700 }] }]
    },
    "spacing": { "tokens": [{ "name": "space-4", "value": "16px", "usage": "Standard padding." }] },
    "radius": { "tokens": [{ "name": "radius-md", "value": "10px", "usage": "Cards and buttons." }] }
  }
  ```
- Write `project/README.md` (brand principles) and `project/components/<Comp>/preview.html` + `README.md`, then call `artifact_studio` `{ action: "generate", root }` to generate `tokens.css`, `manifest.json`, and `api/*.md`.

### 3.3 `slides` (`<root>/project/deck.json` + `deck.css` + `slides/<id>.html`)
- `project/deck.json` (`"v": 5`, `"lists": "css"`, `"format": { "v": 1, "shared": ["project/deck.css"] }`, `"order": ["cover", "metrics"]`, `"cover": "cover"`).
- `project/deck.css`: shared CSS variables & classes (style slides via `<section id="cover" class="slide-cover">`, no `@import`).
- `project/slides/<id>.html`: **ONLY** a single `<section id="<id>" ...>...</section>` element (1920x1080 coordinate space; NO `<!doctype>`, `<html>`, `<head>`, or `<body>` wrapper; avoid CSS `::before`/`::after` on `<p>` and block layout styles on inline `<span>` — use `<div>` for badges/bars; optional `<aside>Speaker notes</aside>` as last child). Once `check` returns `problems: 0` (even if optional `level: "info"` tips remain), the deck is valid.

### 3.4 `sheets` (`artifact_studio` `sheet_read` / `sheet_update` / `sheet_export`)
- Read workbook overview: `{ action: "sheet_read", root }` -> returns `{ revision, sheets: [...] }`.
- Read evaluated cell values & formula check: `{ action: "sheet_read", root, payload: { kind: "readCells", sheet: "Sheet1", range: "A1:F12" } }`.
- Apply structured edits at `base: <revision>` (use `null` for blank cells in rectangular `rows`; add sheets with `{ kind: "addSheet", name: "Summary" }`; format ranges with `formatCells` using `ranges: ["A1:F1"]`, `numberFormat: { pattern: "#,##0.00" }`, `fillColor: { kind: "rgb", hex: "#edf2ee" }`, `font: { bold: true, size: 12, color: { kind: "rgb", hex: "#1a1c21" } }`):
  ```json
  {
    "action": "sheet_update",
    "root": "<root>",
    "payload": {
      "kind": "applyEdits",
      "base": 1,
      "edits": [
        {
          "kind": "writeCells",
          "sheet": "Sheet1",
          "topLeft": "A1",
          "rows": [
            ["Quarter", "Revenue", "Cost", "Margin"],
            ["Q1", 125000, 82000, "=B2-C2"],
            ["Q2", 148000, 89000, "=B3-C3"],
            ["Total", "=SUM(B2:B3)", "=SUM(C2:C3)", "=D2+D3"]
          ]
        },
        {
          "kind": "formatCells",
          "sheet": "Sheet1",
          "ranges": ["B2:D4"],
          "format": { "numberFormat": { "pattern": "#,##0" } }
        },
        { "kind": "fitColumns", "sheet": "Sheet1", "columns": "A:D" }
      ]
    }
  }
  ```
- Export to `.xlsx` or `.csv`: `{ action: "sheet_export", root: "<root>", format: "xlsx" | "csv", sheet: "Sheet1", file: "./out.xlsx" }`.

### 3.5 `whiteboard` (`artifact_studio` `db_read` / `db_write`)
- Write `elements/<id>` documents (do NOT embed `"id"` inside the document object) and list every element ID in `board/meta`'s `order` array.
- Supported canonical element schemas:
  - `shape`: `{ "type": "shape", "kind": "rect" | "rounded" | "ellipse" | "diamond" | "pill" | "hexagon" | "parallelogram" | "cylinder", "x": 80, "y": 120, "w": 220, "h": 88, "text": "API Gateway", "color": "blue" | "green" | "yellow" | "peach" | "pink" | "purple" | "white" | "#rrggbb" }`
  - `note`: `{ "type": "note", "x": 80, "y": 260, "w": 200, "h": 160, "text": "Latency SLA < 50ms", "color": "yellow", "tilt": 0 }`
  - `container`: `{ "type": "container", "x": 40, "y": 60, "w": 620, "h": 320, "text": "Core Zone", "color": "white" }`
  - `text`: `{ "type": "text", "x": 80, "y": 24, "text": "System Architecture", "size": "xl" | "lg" | "body" | "sm", "color": "ink" }`
  - `arrow`: `{ "type": "arrow", "from": "n1" | [x, y], "to": "n2" | [x, y], "head": "end" | "both" | "none", "dash": false, "color": "ink" | "terracotta" | "blue" | "green" | "purple" | "#rrggbb", "label": "HTTP + SSE" }`
  - `image`: `{ "type": "image", "x": 80, "y": 120, "w": 320, "h": 200, "src": "/_blob/<32-hex>" }`
  ```json
  {
    "action": "db_write",
    "root": "<root>",
    "writes": [
      { "op": "set", "path": "elements/n1", "data": { "type": "shape", "kind": "rect", "x": 80, "y": 120, "w": 220, "h": 88, "text": "API Gateway", "color": "blue" } },
      { "op": "set", "path": "elements/n2", "data": { "type": "shape", "kind": "rect", "x": 380, "y": 120, "w": 220, "h": 88, "text": "Pure-Go oabridge", "color": "green" } },
      { "op": "set", "path": "elements/a1", "data": { "type": "arrow", "from": "n1", "to": "n2", "head": "end", "dash": false, "color": "ink", "label": "HTTP + SSE" } },
      { "op": "update", "path": "board/meta", "patch": { "order": ["n1", "n2", "a1"] } }
    ]
  }
  ```

### 3.6 `verify` (`<root>/project/verify.json`)
- Write `project/verify.json` with `spec` (`{ label, url?, file?, image? }`), `build` (`{ label, url?, file?, image? }`), `checks` (`[{ id, category, title, detail, verdict: "pending" }]`), and `evidence` (`[{ id, title, command, status: "pass"|"fail", output }]`).
