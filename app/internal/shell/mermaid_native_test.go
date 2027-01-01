package shell

import (
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The kind of diagram deepseek-v4-flash writes for "how do two threads share
// a claim board": quoted CJK labels, emoji, <br/>, diamonds and quoted edge
// labels. Rebuilt around the lines of the original report.
const mermaidClaimBoard = `flowchart TD
    A["🙋 子线程 A<br/>想做「写交付报告」"] --> C{"📋 共享认领板<br/>work_claim"}
    B["🙋 子线程 B<br/>也想做「写交付报告」"] --> C
    C --> D{"🔍 这件事<br/>有人认领了吗？"}
    D -->|"没人占 ✅"| E["🟢 A 认领成功<br/>写入 owner=A"]
    D -->|"B 晚到一步 ❌"| F["🔴 B 认领失败<br/>返回当前 owner"]
    E --> G["✍️ A 开始执行<br/>定期续租 heartbeat"]
    F --> H("👀 B 改做别的任务<br/>或订阅结果")
    G --> I{"⏱️ 租约到期<br/>还在续租吗？"}
    I -->|"还在续租 💚"| J["📦 A 交付报告<br/>work_done"]
    I -->|"超时没动静 ⏰"| K["♻️ 自动释放认领<br/>回到认领板"]
    K -.->|"重新开放"| C
    J --> L(["🎉 主控汇总<br/>通知 A 与 B"])
    H --> L
`

func mustMermaid(t *testing.T, src string) *mermaidGraph {
	t.Helper()
	g, ok := parseMermaidGraph(src)
	if !ok {
		t.Fatalf("diagram not parsed:\n%s", src)
	}
	return g
}

type mermaidBox struct {
	name       string
	x, y, w, h float32
}

func mermaidOverlap(a, b mermaidBox) bool {
	const eps = 0.01
	return a.x+eps < b.x+b.w && b.x+eps < a.x+a.w && a.y+eps < b.y+b.h && b.y+eps < a.y+a.h
}

// checkMermaidLayout fails on any overlap of nodes and labels, and on
// anything outside the drawing.
func checkMermaidLayout(t *testing.T, g *mermaidGraph) {
	t.Helper()
	var boxes []mermaidBox
	for _, n := range g.nodes {
		boxes = append(boxes, mermaidBox{"node " + n.id, n.x, n.y, n.w, n.h})
	}
	for _, e := range g.edges {
		if e.label != "" {
			boxes = append(boxes, mermaidBox{"label " + e.label, e.lx, e.ly, e.lw, e.lh})
		}
	}
	w, h := g.bounds()
	for i, a := range boxes {
		if a.x < 0 || a.y < 0 || a.x+a.w > w || a.y+a.h > h {
			t.Errorf("%s is outside the %gx%g drawing: %+v", a.name, w, h, a)
		}
		for _, b := range boxes[i+1:] {
			if mermaidOverlap(a, b) {
				t.Errorf("%s overlaps %s: %+v %+v", a.name, b.name, a, b)
			}
		}
	}
}

func svgTexts(t *testing.T, svg string) (texts []string, elements map[string]int) {
	t.Helper()
	elements = map[string]int{}
	dec := xml.NewDecoder(strings.NewReader(svg))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return texts, elements
		}
		if err != nil {
			t.Fatalf("invalid SVG: %v\n%s", err, svg)
		}
		switch v := tok.(type) {
		case xml.StartElement:
			elements[v.Name.Local]++
		case xml.CharData:
			if s := strings.TrimSpace(string(v)); s != "" {
				texts = append(texts, s)
			}
		}
	}
}

func TestMermaidClaimBoardDiagram(t *testing.T) {
	g := mustMermaid(t, mermaidClaimBoard)
	if len(g.nodes) != 12 || len(g.edges) != 13 {
		t.Fatalf("got %d nodes and %d edges, want 12 and 13", len(g.nodes), len(g.edges))
	}
	checkMermaidLayout(t, g)

	for id, shape := range map[string]string{"A": mermaidRect, "C": mermaidDiamond, "D": mermaidDiamond, "H": mermaidRounded, "I": mermaidDiamond, "L": mermaidStadium} {
		if n := g.nodes[g.nodeIdx[id]]; n.shape != shape {
			t.Errorf("node %s is a %s, want %s", id, n.shape, shape)
		}
	}
	if n := g.nodes[g.nodeIdx["A"]]; !slices.Equal(n.lines, []string{"🙋 子线程 A", "想做「写交付报告」"}) {
		t.Errorf("node A has lines %q", n.lines)
	}
	// K → C closes a cycle: C keeps its place above everything after it.
	if c, k := g.nodes[g.nodeIdx["C"]], g.nodes[g.nodeIdx["K"]]; c.row != 1 || k.row <= c.row {
		t.Errorf("C is in rank %d and K in rank %d", c.row, k.row)
	}

	for _, dark := range []bool{false, true} {
		svg := buildMermaidSVG(g, dark)
		texts, els := svgTexts(t, svg)
		for _, s := range texts {
			if strings.Contains(strings.ToLower(s), "<br") || strings.HasPrefix(s, `"`) || strings.HasSuffix(s, `"`) {
				t.Errorf("source syntax in the drawing: %q", s)
			}
		}
		for _, want := range []string{"🙋 子线程 A", "想做「写交付报告」", "work_claim", "没人占 ✅", "B 晚到一步 ❌", "重新开放"} {
			if !slices.Contains(texts, want) {
				t.Errorf("SVG misses the line %q among %q", want, texts)
			}
		}
		if els["polygon"] != 3 {
			t.Errorf("%d polygons, want one per diamond", els["polygon"])
		}
		if els["tspan"] <= els["text"] {
			t.Errorf("%d tspans in %d texts: no label has several lines", els["tspan"], els["text"])
		}
		if els["text"] != 12+5 {
			t.Errorf("%d texts, want one per node and label", els["text"])
		}
	}
}

func TestMermaidExactUserReportedDiagram(t *testing.T) {
	const exactUserDiagram = `flowchart TD
    A["🙋 子线程 A<br/>想做「写交付报告」"] --> C{"📋 共享认领板<br/>work_claim"}
    B["🙋 子线程 B<br/>也想写同一份文件"] --> C
    C --> D{"夹子上<br/>有没有人占了?"}
    D -->|"没人占 ✅"| E["A 认领成功<br/>挂上自己的名牌 + 到期时间(租约)"]
    D -->|"B 晚到一步 ❌"| F["B 收到冲突提示<br/>「这份文件现在归 A」"]
    F --> G["B 不硬写<br/>要么等 A 完，要么换一份做"]
    E --> H["A 开始干活"]
    H --> I{"写之前再确认<br/>文件版本号还对得上吗?<br/>(CAS 版本锁)"}
    I -->|"对得上 ✅"| J["写入成功<br/>版本号 +1"]
    I -->|"已被别人改过 ❌"| K["停下来重新读一遍<br/>合并后再写"]
    J --> L["🗣️ 主聊天(Main Chat)<br/>收集结果, 汇总成一句话告诉你"]
    G --> L`

	g := mustMermaid(t, exactUserDiagram)
	if len(g.nodes) != 12 || len(g.edges) != 12 {
		t.Fatalf("got %d nodes and %d edges, want 12 and 12", len(g.nodes), len(g.edges))
	}
	checkMermaidLayout(t, g)
	svg := buildMermaidSVG(g, true)
	texts, els := svgTexts(t, svg)
	for _, s := range texts {
		if strings.Contains(strings.ToLower(s), "<br") || strings.HasPrefix(s, `"`) || strings.HasSuffix(s, `"`) {
			t.Errorf("unparsed markup/quote leaked into SVG text: %q", s)
		}
	}
	if els["polygon"] != 3 {
		t.Errorf("expected 3 diamond polygons (C, D, I), got %d", els["polygon"])
	}
}

func TestMermaidConcurrencyLockFlowchartLayoutAndSVG(t *testing.T) {
	const concurrencyLockDiagram = `flowchart TD
    A["🚀 识别共享资源<br/>与并发访问模式"] --> B{"读写比例?"}
    B -->|"读 ≥ 80% 📖"| C["RWLock 读写锁<br/>读并行 / 写互斥"]
    B -->|"读写混合 ⚖️"| D{"临界区耗时?"}
    B -->|"任务分发 📦"| E["WorkClaim 租约认领<br/>TTL 租约 + 过期接管 ⏱️"]
    D -->|"短临界区<br/>冲突概率低"| F["Optimistic CAS 乐观锁<br/>版本号 + 失败重试 🔄"]
    D -->|"长临界区<br/>写占比高"| H["Mutex 互斥锁<br/>简单可靠阻塞等待 🔒"]
    F --> G{"冲突率 > 10%?"}
    G -->|"否 ✅"| I["上线观测指标"]
    G -->|"是 ⚠️"| H
    C --> I
    H --> I
    E --> I`

	g := mustMermaid(t, concurrencyLockDiagram)
	checkMermaidLayout(t, g)

	// 1. Balanced diamond aspect ratios (no 3.4:1 flat pancake rhombuses).
	for _, id := range []string{"B", "D", "G"} {
		nd := g.nodes[g.nodeIdx[id]]
		ratio := nd.w / nd.h
		if ratio > 2.45 || ratio < 1.3 {
			t.Errorf("diamond %s (%q) has aspect ratio %.2f (%.1fx%.1f), want 1.3..2.45", id, nd.label, ratio, nd.w, nd.h)
		}
	}

	// 2. Multi-rank bypass rails must drop straight vertically across intermediate ranks
	// instead of zig-zagging inward/outward at each rank.
	for _, pair := range [][2]string{{"C", "I"}, {"E", "I"}, {"D", "H"}} {
		var edge *mermaidEdge
		for i := range g.edges {
			if g.edges[i].from == pair[0] && g.edges[i].to == pair[1] {
				edge = &g.edges[i]
				break
			}
		}
		if edge == nil {
			t.Fatalf("missing edge %s -> %s", pair[0], pair[1])
		}
		// Intermediate pointspts[1..len-2] lie along the vertical bypass rail.
		if len(edge.pts) >= 4 {
			railX := edge.pts[1].x
			for k := 2; k <= len(edge.pts)-2; k++ {
				if diff := math.Abs(float64(edge.pts[k].x - railX)); diff > 1.0 {
					t.Errorf("bypass edge %s->%s zig-zags horizontally: pt[1].x=%.1f vs pt[%d].x=%.1f (pts=%v)",
						pair[0], pair[1], railX, k, edge.pts[k].x, edge.pts)
				}
			}
		}
	}

	// 3. SVG uses smooth <path> Bezier splines (zero sharp <polyline> dog-legs).
	svg := buildMermaidSVG(g, true)
	_, els := svgTexts(t, svg)
	if els["polyline"] != 0 || els["path"] < len(g.edges) {
		t.Errorf("expected smooth <path> edges and 0 <polyline>, got path=%d polyline=%d", els["path"], els["polyline"])
	}
	if outPath := os.Getenv("AGENT_LITE_DUMP_MERMAID_SVG"); outPath != "" {
		if err := os.WriteFile(outPath, []byte(svg), 0644); err != nil {
			t.Fatalf("write svg dump: %v", err)
		}
		_ = os.WriteFile(outPath+".light.svg", []byte(buildMermaidSVG(g, false)), 0644)
	}
}

func TestMermaidLayoutsDoNotOverlap(t *testing.T) {
	var fan, chain, dense strings.Builder
	fan.WriteString("flowchart TD\n")
	dense.WriteString("flowchart LR\n")
	chain.WriteString("graph TD\n")
	for i := range 9 {
		fmt.Fprintf(&fan, "R{\"分流\"} -->|\"第 %d 条很长的边标签文字\"| N%d[\"节点 %d %s\"]\n", i, i, i, strings.Repeat("内容", i))
		fmt.Fprintf(&chain, "S%d[step %d] --> S%d[step %d]\n", i, i, i+1, i+1)
	}
	for i := range 6 {
		for j := range 6 {
			if i != j {
				fmt.Fprintf(&dense, "P%d -->|%d to %d| P%d\n", i, i, j, j)
			}
		}
	}
	for name, src := range map[string]string{
		"claim board LR": strings.Replace(mermaidClaimBoard, "TD", "LR", 1),
		"fan":            fan.String(),
		"fan LR":         strings.Replace(fan.String(), "TD", "LR", 1),
		"chain":          chain.String(),
		"dense":          dense.String(),
		"dense TD":       strings.Replace(dense.String(), "LR", "TD", 1),
		"cycle":          "flowchart TD\nA -->|yes| B\nB -->|no| A\nB --> C\nC -->|again| A",
		"loop":           "flowchart TD\nA[Work] -->|retry| A\nA --> B{ok?}\nB -->|self| B",
		"parallel":       "flowchart TD\nA -->|one| B\nA -->|two| B\nA -->|three| B",
		"islands":        "flowchart TD\nA --> B\nC --> D\nE[alone, with a rather long label that has to wrap]",
		"sequence":       "sequenceDiagram\nparticipant A as 用户<br/>User\nparticipant B as Agent Lite 主控\nA->>B: 请拆成<br/>三个子线程\nB-->>A: 好\nB->>B: 思考 a --> b\nA->>+B: 继续",
	} {
		t.Run(name, func(t *testing.T) { checkMermaidLayout(t, mustMermaid(t, src)) })
	}
}

func TestMermaidParsing(t *testing.T) {
	type edge struct {
		from, to, label string
		dashed, noHead  bool
	}
	for _, tc := range []struct {
		name, src string
		nodes     map[string]string
		edges     []edge
	}{
		{"arrow and brackets inside quotes", `flowchart LR
A["a --> b [x] (y)"] --> B["c | d"]`,
			map[string]string{"A": "a --> b [x] (y)", "B": "c | d"}, []edge{{from: "A", to: "B"}}},
		{"label forms", `flowchart TD
A -->|"yes"| B
A -- "no --> way" --> C
A -- plain text --> D
A -. maybe .-> E
A == sure ==> F
A -->|a &amp; b| G
A --- H
A -.- I`,
			nil, []edge{
				{from: "A", to: "B", label: "yes"},
				{from: "A", to: "C", label: "no --> way"},
				{from: "A", to: "D", label: "plain text"},
				{from: "A", to: "E", label: "maybe", dashed: true},
				{from: "A", to: "F", label: "sure"},
				{from: "A", to: "G", label: "a & b"},
				{from: "A", to: "H", noHead: true},
				{from: "A", to: "I", dashed: true, noHead: true},
			}},
		{"chains and groups", "graph TD; A[One]-->B(Two)-->C; D & E --> F;",
			map[string]string{"A": "One", "B": "Two", "F": "F"},
			[]edge{{from: "A", to: "B"}, {from: "B", to: "C"}, {from: "D", to: "F"}, {from: "E", to: "F"}}},
		{"breaks and entities", `flowchart TD
A["x<BR>y<br />z\nw"] --> B["#quot;q#quot; &lt;tag&gt; #35;1"]
C[plain<br/>text]`,
			map[string]string{"A": "x\ny\nz\nw", "B": `"q" <tag> #1`, "C": "plain\ntext"}, []edge{{from: "A", to: "B"}}},
		{"label over two lines", "flowchart TD\nA[\"first\nsecond\"] --> B",
			map[string]string{"A": "first\nsecond", "B": "B"}, []edge{{from: "A", to: "B"}}},
		{"label after use, class and statements to skip", `flowchart TD
classDef hot fill:#f00
subgraph S["The Group"]
direction LR
work-claim:::hot --> B
end
B --> S
work-claim[认领]
style B fill:#fff`,
			map[string]string{"work-claim": "认领", "S": "The Group"}, []edge{{from: "work-claim", to: "B"}, {from: "B", to: "S"}}},
		{"state diagram", "stateDiagram-v2\n[*] --> Idle\nIdle --> Busy : 开始\nstate \"很忙\" as Busy\nBusy --> [*]",
			map[string]string{"[*]": "●", "[*]end": "◎", "Busy": "很忙"},
			[]edge{{from: "[*]", to: "Idle"}, {from: "Idle", to: "Busy", label: "开始"}, {from: "Busy", to: "[*]end"}}},
		{"unquoted label starting with parentheses", "flowchart LR\nA[(注) 说明] --> B[(库)]",
			map[string]string{"A": "(注) 说明", "B": "库"}, []edge{{from: "A", to: "B"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := mustMermaid(t, tc.src)
			for id, want := range tc.nodes {
				i, ok := g.nodeIdx[id]
				if !ok {
					t.Errorf("no node %q in %v", id, g.nodeIdx)
				} else if got := g.nodes[i].label; got != want {
					t.Errorf("node %s is labelled %q, want %q", id, got, want)
				}
			}
			var got []edge
			for _, e := range g.edges {
				got = append(got, edge{e.from, e.to, e.label, e.dashed, e.noHead})
			}
			if !slices.Equal(got, tc.edges) {
				t.Errorf("edges\n%+v, want\n%+v", got, tc.edges)
			}
		})
	}
	for _, bad := range []string{"", "pie title x", "flowchart TD"} {
		if _, ok := parseMermaidGraph(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// Broken source must never hang or crash a chat.
func TestMermaidBrokenSource(t *testing.T) {
	src := []rune(mermaidClaimBoard)
	for i := range src {
		parseMermaidGraph(string(src[:i]))
		parseMermaidGraph("flowchart TD\n" + string(src[i:]))
	}
}

func TestMermaidLinesFitTheirBoxes(t *testing.T) {
	g := mustMermaid(t, mermaidClaimBoard+`    L --> M["Wide WWW MMM words, UPPERCASE NAMES and mmm in one rather long label"]`+"\n")
	ui.NewTester(func() {
		c := ui.Current()
		font := style.Of(style.FontSize(mermaidNodeFont), style.FontWeight(500))
		for _, n := range g.nodes {
			for i, l := range n.lines {
				w := c.ShapeText(l, font, 0).Width
				room := n.w
				if n.shape == mermaidDiamond { // the width of the rhombus at the line's outer edge
					y := float32(i)*mermaidNodeLine - float32(len(n.lines))*mermaidNodeLine/2
					room = n.w * (1 - max(-y, y+mermaidNodeLine)/(n.h/2))
				}
				if w > room {
					t.Errorf("line %q of node %s is %.0f wide in %.0f", l, n.id, w, room)
				}
			}
		}
	}, 400, 300)
}

func TestMermaidUTF8CaseFoldByteLengthAndSafeRecover(t *testing.T) {
	// Multi-byte UTF-8 runes whose byte length changes under strings.ToLower:
	// 'Ⱥ' (2->3 bytes), 'Ⱦ' (2->3 bytes), 'İ' (2->1 byte), 'K' (3->1 byte), 'Å' (3->2 bytes).
	stateSrc := strings.Join([]string{
		"stateDiagram-v2",
		"state ȺȺȺȺȺȺȺȺȺȺ",
		`STATE "ȺȺȺȺȺȺȺȺȺȺ 状态一" AS S1`,
		`state "İİİKKKÅÅÅ 状态二" as S2`,
		"NOTE right of S1",
		"  ȺȺȺKKİİ multi-line note",
		"END NOTE",
		"[*] --> S1",
		"S1 --> S2 : ȺKİÅ",
		"S2 --> [*]",
	}, "\n")
	gState := mustMermaid(t, stateSrc)
	if idx, ok := gState.nodeIdx["S1"]; !ok || gState.nodes[idx].label != "ȺȺȺȺȺȺȺȺȺȺ 状态一" {
		t.Fatalf("unexpected S1 node in stateDiagram: %+v", gState.nodes)
	}
	if idx, ok := gState.nodeIdx["S2"]; !ok || gState.nodes[idx].label != "İİİKKKÅÅÅ 状态二" {
		t.Fatalf("unexpected S2 node in stateDiagram: %+v", gState.nodes)
	}

	seqSrc := strings.Join([]string{
		"sequenceDiagram",
		"PARTICIPANT ȺȺȺȺȺȺȺȺȺȺ AS Alice",
		`actor İİİKKKÅÅÅ as "Bob ȺKİ"`,
		"partİcİpant NotAKeyword",
		"ȺȺȺȺȺȺȺȺȺȺ->>İİİKKKÅÅÅ: 你好 ȺKİÅ",
		"İİİKKKÅÅÅ-->>ȺȺȺȺȺȺȺȺȺȺ: 收到 ȾȺ",
	}, "\n")
	gSeq := mustMermaid(t, seqSrc)
	if idx, ok := gSeq.nodeIdx["ȺȺȺȺȺȺȺȺȺȺ"]; !ok || gSeq.nodes[idx].label != "Alice" {
		t.Fatalf("unexpected Alice participant in sequenceDiagram: %+v", gSeq.nodes)
	}
	if idx, ok := gSeq.nodeIdx["İİİKKKÅÅÅ"]; !ok || gSeq.nodes[idx].label != "Bob ȺKİ" {
		t.Fatalf("unexpected Bob actor in sequenceDiagram: %+v", gSeq.nodes)
	}
	if _, exists := gSeq.nodeIdx["nt NotAKeyword"]; exists {
		t.Fatalf("Turkish dotted İ falsely matched ASCII 'participant' and sliced mid-string: %+v", gSeq.nodeIdx)
	}

	// Adversarial header / subgraph / broken inputs with expanding & shrinking UTF-8 must never panic.
	adversarial := []string{
		"İİİİİİİİİİ x\nA --> B",
		"ȺȺȺȺȺȺȺȺȺȺ x\nA --> B",
		"stateDiagram\nstate ȺȺȺȺȺȺȺȺȺȺ{\nstate \"ȺȺȺȺȺ\" as",
		"sequenceDiagram\nparticipant\nactor ȺȺȺȺȺȺȺȺȺȺ as ",
		"flowchart TD\nSUBGRAPH ȺȺȺ[\"KKİİȺȺ\"]\nA --> B\nEND\nB --> ȺȺȺ",
	}
	for _, raw := range adversarial {
		_, _ = parseMermaidGraph(raw)
		_, _ = safeParseMermaidGraph(raw)
	}

	if g, ok := safeParseMermaidGraph(stateSrc); !ok || g == nil {
		t.Fatalf("safeParseMermaidGraph failed on valid stateDiagram")
	}
}
