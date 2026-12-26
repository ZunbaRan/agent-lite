---
name: artifact-studio
description: >-
  Create, revise, validate, review, export, and share interactive local Design & Office Studio projects
  using the `artifact_studio` extension tool: `docs` (multi-tab collaborative cloud documents backed by
  open `project/pages/*.md` + Track-Changes `doc_suggest` + pure-Go `.docx` export), `design` (infinite
  multi-artboard canvas supporting 100% standard HTML5/CSS3/JS `.html` prototypes natively),
  `design-system` (pure-Go `tokens.json` -> `tokens.css` compiler + WCAG 2.1 AA/AAA palette studio),
  `slides` (1920x1080 16:9 presentation decks with native pure-Go `.pptx` PowerPoint export via
  `slides_export`), `sheets` (pure-Go `.xlsx` & 85+ Excel formula workbook backed directly by canonical
  `workbook.xlsx` + 120-FPS Canvas 2D grid & SVG charts), `canvas` (Velvet infinite freeform canvas with
  4-edge/diamond magnetic ports, declarative `canvas_layout` / `canvas_briefing` / `canvas_timeline` &
  `canvas_lint` auto-grouping/healing), `whiteboard` (infinite vector SVG board with magnetic arrows),
  and `verify` (side-by-side design-vs-build acceptance viewer).
---

# Design & Office Studio (`artifact_studio` v2.2)

Agent Lite ships a 100% self-owned, clean-room, zero-Node, pure-Go (`CGO_ENABLED=0`) **Design & Office Studio** extension runtime (`artifact-studio`).

> **Dual-Layer Boundary Rule (Single File vs. Studio Project)**:
> - **Ordinary single files** (`README.md`, single `.md` reports/notes, existing `.docx`/`.xlsx`/`.pptx`/`.pdf`, code, single `.html` snippets) belong to Agent Lite's built-in base layer (`Artifacts v2` + standard file tools + `artifact_manage` / `artifact_comment`). Do **NOT** wrap ordinary single `.md` files in `artifact_studio` unless the user explicitly wants an interactive multi-tab cloud document, Track-Changes redline review (`修订建议` accept/reject), or intranet LAN multiplayer co-editing (`/s/<token>`).
> - **Interactive Studio projects** (`docs`, `design`, `design-system`, `slides`, `sheets`, `canvas`, `whiteboard`, `verify`) use `artifact_studio` when the user asks for live Web canvas authoring, clickable UI prototypes, design systems, slide decks, formula workbooks, architecture/case relationship diagrams, whiteboards, build verification, or collaborative multi-tab cloud documents.

---

## 1. Quick Start Workflow

1. **Create or open an artifact folder** inside the session/project workspace using `artifact_studio`:
   - `action: "create"`, `type: "docs" | "design" | "design-system" | "slides" | "sheets" | "canvas" | "whiteboard" | "verify"`, `title: "<Descriptive Title>"`, optional `folder: "<relative-or-abs-dir>"`.
   - Returns `{ id, type, root, view_url }`. Workboard opens the live interactive editor in the right split pane automatically.
2. **Author or update content**:
   - **`docs`**: canonical storage is `<root>/project/doc.json` + standard Markdown files at `<root>/project/pages/<tab>.md`. Read via `{ action: "doc_read", root }`, write tabs via `{ action: "doc_write", root, tab_id: "main", tab_title: "正文", content: "# ..." }` (or edit `<root>/project/pages/*.md` directly), propose non-destructive Track-Changes redline cards via `{ action: "doc_suggest", root, tab_id: "main", anchor: "...", original: "...", replacement: "...", rationale: "..." }`, and export Word/Markdown via `{ action: "doc_export", root, format: "docx" | "md" }`.
   - **`design`**: write **standard HTML5/CSS3/JS** artboard files (`<root>/project/<Board>.html` — NO `<x-dc>` or `DCLogic` wrapper needed!) and register them in `<root>/project/canvas.json`, then run `{ action: "check", root }`.
   - **`design-system`**: write `<root>/project/tokens.json` & `README.md`, then run `{ action: "generate", root }` to compile `tokens.css`, `manifest.json`, and `api/*.md` in pure Go.
   - **`slides`**: write `<root>/project/deck.json`, `deck.css`, and `slides/<id>.html`, validate via `{ action: "check", root }`, and export a native widescreen `16:9` PowerPoint `.pptx` file via `{ action: "slides_export", root }`!
   - **`sheets`**: canonical storage is `<root>/workbook.xlsx` + `<root>/sheet/sheet.json` (100% pure-Go OOXML `.xlsx` & 85+ formula evaluator). Read via `{ action: "sheet_read", root }`, edit via `{ action: "sheet_update", root, payload: { kind: "applyEdits", base: <revision>, edits: [...] } }`, and export `.xlsx` or `.csv` via `{ action: "sheet_export", root, format: "xlsx" | "csv" }`.
   - **`canvas` (Velvet Infinite Canvas — Preferred for Flowcharts, Entity Relationship Graphs & Timelines)**: inspect semantic overview via `{ action: "canvas_summary", root }`, generate clean auto-routed diagrams via `{ action: "canvas_layout" | "canvas_briefing" | "canvas_timeline", root, payload: {...}, replace: true }`, or mutate raw `db/elements/<id>` via `db_read` / `db_write` followed by `{ action: "canvas_lint", root, auto_fix: true }` to auto-group composite cards and snap arrow ports.
   - **`whiteboard`**: read via `{ action: "db_read", root }` and mutate nodes/arrows via `{ action: "db_write", root, writes: [{ op: "set" | "update" | "delete", path: "elements/<id>" | "board/meta", data / patch }] }`.
   - **`verify`**: write `<root>/project/verify.json` pairing `spec` vs `build` with `checks` and `evidence`, then validate via `{ action: "check", root }`.
3. **Upload local images/fonts/videos**:
   - Use `{ action: "upload", root, file: "/abs/path/to/image.png" }` (add `group: "Logos"` for `design-system`). Embed the returned `/_blob/<32-hex>` URL in `<img src="/_blob/...">` or whiteboard `image` elements.
4. **Respond to `@Agent` Threaded Comments, Element-Pin & Red-Pen Annotations**:
   - Users and LAN colleagues can highlight text, pin DOM/cell/canvas elements, draw Red-Pen regions, reply to specific messages (`回复 @成员`), and mention `@Agent` directly inside the unified resizable/collapsible comment rail (`lo-comments`).
   - Any comment or nested follow-up reply containing `@Agent` wakes the bound session automatically with the full thread conversation context and any annotated screenshot path.
   - Read open threads with `{ action: "comments_read", root }` (or check incremental changes first via `{ action: "delta_check", root }` -> `{ action: "delta", root, scope: "comments" | "files" | "all" }` -> `{ action: "inspect", root, query: "..." }` to save context tokens!), apply the surgical fix, and reply via `{ action: "comments_reply", root, thread_id, text, resolve: true }` (set `resolve: false` when answering a pure question).
5. **Zero-Friction Intranet LAN Multiplayer Collaboration (Optional)**:
   - `{ action: "share_lan", root, enabled: true, role: "commenter" | "editor" | "viewer" }` (defaults to `"commenter"`).
   - LAN guests enter `/s/<token>` directly without any blocking sign-in modal (auto-assigned `局域网成员-XXX`, renamable inline from the topbar avatar pill), with live 30Hz multi-color collaborator cursors and `✦ Agent Lite` HUD activity feed.
6. **Fast Completion Discipline (No Redundant Browser Loops)**:
   - `{ action: "check", root }` validates all 7 Studio types in pure Go in-process, and `sheet_read` evaluates all 85+ Excel formulas in pure Go. Once `check` returns `problems: 0` (or `sheet_read` confirms zero formula errors), finish immediately without launching external headless browser loops unless explicitly requested.

---

## 2. `design-craft`: Progressive Visual Exploration & Anti-Slop Discipline

When designing UI screens, landing pages, or product flows (`type: "design"`):

### A. Progressive Convergence (Explore Before Converging)
- **Round 1 — 2 to 3 Distinct Visual Directions**: Unless the user already locked a design system, place 2–3 distinct standard HTML5 direction artboards side-by-side in `project/canvas.json` (e.g., `OptionA-Editorial.html`, `OptionB-Workbench.html`, `OptionC-Mobile.html`, spaced `x` by `w + 80`) rather than committing prematurely to a single generic layout.
- **Round 2 — Extract Tokens & Expand Interactive Flows**: Once a direction is chosen, optionally extract a `design-system` (`tokens.json` -> `tokens.css`), install it via `{ action: "install_design_system", root, source_root }`, and wire interactive vanilla JS state inside your `.html` artboards (users can test live interactions in `▷ 交互试玩` mode).
- **Round 3 — Side-by-Side Build Verification (`verify`)**: Pair `spec` (approved artboard/screenshot) on the left with `build` (live app URL/HTML + CLI test `evidence` + `checks`) on the right.

### B. Anti-AI-Slop 5 Lenses & Name-Swap Test
Audit every `design` and `slides` screen through 5 lenses before finishing:
1. **Typography Hierarchy**: Clear contrast between display headlines, section headers, body copy, and tabular numerals (`font-variant-numeric: tabular-nums` on all metrics/prices).
2. **Surface & Color Restraint**: Banish neon purple-blue gradients and competing rainbow accents. Commit to an intentional ground, crisp 1px borders, and ONE purposeful primary accent.
3. **Spatial Rhythm & Density**: Match density to domain (airy editorial vs crisp high-density workbench) and keep consistent inner/outer corner radii.
4. **Authentic Copy & Domain Data**: Write realistic domain copy, real units, and plausible edge states — never `"Lorem ipsum"` or `"Card Title 1 / 2 / 3"`.
5. **Name-Swap Test**: If swapping the product title with `"Generic SaaS Template"` still looks interchangeable, rework its focal point and data representation.

---

## 3. Exact File & Payload Reference by Type

### 3.1 `design` (`<root>/project/canvas.json` + Standard HTML5 `<Board>.html`)
- `project/canvas.json`:
  ```json
  {
    "v": 3,
    "title": "收银台改版探索",
    "boards": {
      "Main.html": { "x": 0, "y": 0, "w": 1280, "h": 800, "title": "桌面端 · 双栏结账台", "device": "desktop", "is_interactive": true },
      "Mobile.html": { "x": 1360, "y": 0, "w": 390, "h": 844, "title": "移动端 · 快捷支付", "device": "mobile", "is_interactive": true }
    },
    "order": ["Main.html", "Mobile.html"],
    "notes": {},
    "designSystems": []
  }
  ```
- Each artboard `<root>/project/<Name>.html` is **100% standard HTML5, CSS3, and vanilla JavaScript** (no `<x-dc>` or `DCLogic` required; legacy `.dc.html` files with `./support.js` remain backward-compatible):
  ```html
  <!doctype html>
  <html lang="zh-CN">
  <head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>桌面端 · 双栏结账台</title>
    <style>
      :root { --bg: #f7f5f0; --card: #ffffff; --ink: #1e1c19; --muted: #6b675e; --accent: #c96442; --line: #e5e1d8; }
      * { box-sizing: border-box; }
      body { margin: 0; padding: 36px; font-family: -apple-system, "PingFang SC", system-ui, sans-serif; background: var(--bg); color: var(--ink); }
      .card { background: var(--card); border: 1px solid var(--line); border-radius: 14px; padding: 24px; max-width: 560px; }
      .price { font-size: 32px; font-weight: 700; font-variant-numeric: tabular-nums; margin: 12px 0; }
      button.primary-btn { background: var(--accent); color: #fff; border: 0; border-radius: 10px; padding: 10px 18px; font-weight: 600; cursor: pointer; }
    </style>
  </head>
  <body>
    <div class="card">
      <h1 style="margin:0 0 6px;font-size:22px;">企业团队版订阅</h1>
      <div class="price" id="price-val">¥1,184 / 月</div>
      <button class="primary-btn" id="toggle-plan" type="button">切换为按月计费</button>
    </div>
    <script>
      let annual = true;
      document.getElementById('toggle-plan').addEventListener('click', (e) => {
        annual = !annual;
        document.getElementById('price-val').textContent = annual ? '¥1,184 / 月' : '¥1,480 / 月';
        e.currentTarget.textContent = annual ? '切换为按月计费' : '切换为按年计费（省 20%）';
      });
    </script>
  </body>
  </html>
  ```

### 3.2 `design-system` (`<root>/project/design-system.json` + `tokens.json`)
- Write `project/tokens.json` (supports structured `color`/`type`/`spacing`/`radius` token arrays with `{ light, dark }` theme values, as well as nested DTCG `$value`/`$type` tokens):
  ```json
  {
    "name": "Atelier",
    "version": 1,
    "color": {
      "themes": [{ "id": "light", "name": "Light" }, { "id": "dark", "name": "Dark" }],
      "tokens": [
        { "name": "surface", "value": { "light": "#f8f6f1", "dark": "#181715" }, "usage": "Canvas surface." },
        { "name": "ink", "value": { "light": "#1e1c19", "dark": "#f2efe9" }, "usage": "Primary text." },
        { "name": "accent", "value": { "light": "#c96442", "dark": "#d97757" }, "usage": "Primary CTA." }
      ]
    },
    "spacing": { "tokens": [{ "name": "space-4", "value": "16px", "usage": "Standard padding." }] },
    "radius": { "tokens": [{ "name": "radius-md", "value": "10px", "usage": "Cards and buttons." }] }
  }
  ```
- Call `{ "action": "generate", "root": "<root>" }` to compile `project/tokens.css`, `project/manifest.json`, `project/api/*.md`, and update `project/README.md`.

### 3.3 `slides` (`<root>/project/deck.json` + `deck.css` + `slides/<id>.html` + `slides_export`)
- `project/deck.json`: `{ "v": 5, "title": "Q4 战略复盘", "order": ["01-cover", "02-metrics"], "shared": ["project/deck.css"] }`.
- `project/slides/<id>.html`: `1920×1080` (`16:9`) `<section id="<id>" class="slide">...</section>` (optional `<aside>演讲备注</aside>` for presenter notes).
- Export native widescreen `16:9` PowerPoint `.pptx` (pure-Go OOXML with headings, text boxes, bullet lists, `<a:tbl>` tables, and `/_blob/` images):
  `{ "action": "slides_export", "root": "<root>", "file": "./deck.pptx" }`

### 3.4 `sheets` (`workbook.xlsx` + `sheet_read` / `sheet_update` / `sheet_export`)
- Canonical workbook storage is `<root>/workbook.xlsx` + `<root>/sheet/sheet.json` with 85+ pure-Go Excel formulas (`SUM`, `AVERAGE`, `MEDIAN`, `IF`, `IFS`, `IFERROR`, `VLOOKUP`, `HLOOKUP`, `XLOOKUP`, `INDEX`, `MATCH`, `SUMIF`, `SUMIFS`, `COUNTIF`, `COUNTIFS`, `AVERAGEIFS`, `NPV`, `IRR`, `PMT`, cross-sheet `Sheet1!A1:B10`, and `#CYCLE!` detection) + native SVG Charts (`bar`, `line`, `pie`).
- Read workbook overview or range:
  - `{ "action": "sheet_read", "root": "<root>" }`
  - `{ "action": "sheet_read", "root": "<root>", "payload": { "kind": "readCells", "sheet": "Sheet1", "range": "A1:F12" } }`
- Apply structured edits (`writeCells`, `setCell`, `clearRange`, `addSheet`, `renameSheet`, `deleteSheet`, `formatCells`, `setColWidth`, `fitColumns`, `setFreeze`, `addChart`, `deleteChart`):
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
            ["季度", "营收", "成本", "毛利"],
            ["Q1", 125000, 82000, "=B2-C2"],
            ["Q2", 148000, 89000, "=B3-C3"],
            ["合计", "=SUM(B2:B3)", "=SUM(C2:C3)", "=D2+D3"]
          ]
        },
        {
          "kind": "addChart",
          "sheet": "Sheet1",
          "chart": { "type": "bar", "title": "季度营收与成本", "range": "Sheet1!A1:C3", "x": 460, "y": 24, "w": 420, "h": 260 }
        }
      ]
    }
  }
  ```
- Export `.xlsx` or `.csv`: `{ "action": "sheet_export", "root": "<root>", "format": "xlsx" | "csv", "sheet": "Sheet1", "file": "./out.xlsx" }`.

### 3.5 `whiteboard` (`db_read` / `db_write`)
- Write `elements/<id>` documents and list element IDs in `board/meta`'s `order` array:
  - `shape`: `{ "type": "shape", "kind": "rect" | "rounded" | "ellipse" | "diamond" | "pill" | "hexagon" | "parallelogram" | "cylinder", "x": 80, "y": 120, "w": 220, "h": 88, "text": "API 网关", "color": "blue" | "green" | "yellow" | "peach" | "pink" | "purple" | "white" | "#rrggbb" }`
  - `note`: `{ "type": "note", "x": 80, "y": 260, "w": 200, "h": 160, "text": "P99 延迟 < 35ms", "color": "yellow" }`
  - `container`: `{ "type": "container", "x": 40, "y": 60, "w": 620, "h": 320, "text": "核心服务区", "color": "white" }`
  - `text`: `{ "type": "text", "x": 80, "y": 24, "text": "系统拓扑架构", "size": "xl" | "lg" | "body" | "sm", "color": "ink" }`
  - `arrow`: `{ "type": "arrow", "from": "n1" | [x, y], "to": "n2" | [x, y], "head": "end" | "both" | "none", "dash": false, "color": "ink" | "blue" | "green" | "purple" | "#rrggbb", "label": "HTTP + SSE" }`
  - `image`: `{ "type": "image", "x": 80, "y": 120, "w": 320, "h": 200, "src": "/_blob/<32-hex>" }`

### 3.6 `verify` (`<root>/project/verify.json`)
- Write `project/verify.json` with `spec` (`{ label, url?, file?, image? }`), `build` (`{ label, url?, file?, image? }`), `checks` (`[{ id, category, title, detail, verdict: "pending" }]`), and `evidence` (`[{ id, title, command, status: "pass"|"fail", output }]`).

### 3.7 `docs` (`<root>/project/doc.json` + `project/pages/<tab>.md` + `project/suggestions.json`)
- Read full state: `{ "action": "doc_read", "root": "<root>" }`
- Write/add Markdown tab: `{ "action": "doc_write", "root": "<root>", "tab_id": "main", "tab_title": "总体方案", "content": "# 总体方案\n..." }`
- Propose Track-Changes redline suggestion: `{ "action": "doc_suggest", "root": "<root>", "tab_id": "main", "anchor": "...", "original": "...", "replacement": "...", "rationale": "..." }`
- Export Word `.docx` or `.md`: `{ "action": "doc_export", "root": "<root>", "format": "docx", "tab_id": "", "file": "" }`

### 3.8 `canvas` (Velvet Infinite Canvas: `canvas_layout` / `canvas_briefing` / `canvas_timeline` / `canvas_lint`)
- Topological flowchart / architecture graph:
  `{ "action": "canvas_layout", "root": "<root>", "replace": true, "payload": { "title": "系统拓扑", "direction": "LR", "nodes": [{ "id": "gw", "label": "API 网关", "color": "blue" }, { "id": "auth", "label": "鉴权分支", "kind": "diamond", "color": "violet" }], "edges": [{ "from": "gw", "to": "auth", "label": "HTTPS", "routing": "curved" }] } }`
- Executive / case entity-card briefing (`canvas_briefing`) & chronological timeline (`canvas_timeline`): pass declarative `payload` object; after any manual `db_write` on `elements/<id>`, run `{ "action": "canvas_lint", "root": "<root>", "auto_fix": true }`.
