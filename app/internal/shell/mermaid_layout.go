package shell

import (
	"sort"
	"strings"
	"unicode"
)

// Text metrics shared by the canvas and the SVG export, so that both draw
// the same lines in the same boxes.
const (
	mermaidNodeFont     = float32(12)
	mermaidNodeLine     = float32(17)
	mermaidLabelFont    = float32(10.5)
	mermaidLabelLine    = float32(14.5)
	mermaidRectWrap     = float32(188)
	mermaidStateWrap    = float32(116) // text in a diamond; tighter wrap avoids flat wide rhombuses
	mermaidLabelWrap    = float32(140)
	mermaidMargin       = float32(32)
	mermaidColGap       = float32(36)
	mermaidRowGap       = float32(46)
	mermaidLabelPadX    = float32(8)
	mermaidLabelPadY    = float32(3.5)
	mermaidLabelGap     = float32(10)
	mermaidVirtualWidth = float32(18) // channel width reserved by a multi-rank edge
	mermaidVirtualGap   = float32(24) // clearance around an edge passing a rank
)

// mermaidMeasureFn wraps text to maxW and returns its lines and their size.
type mermaidMeasureFn func(text string, maxW float32) (lines []string, w, h float32)

func mermaidMeasure(font, line float32) mermaidMeasureFn {
	return func(text string, maxW float32) ([]string, float32, float32) {
		var lines []string
		for _, para := range strings.Split(text, "\n") {
			lines = append(lines, mermaidWrap(para, font, maxW)...)
		}
		var w float32
		for _, l := range lines {
			w = max(w, mermaidTextWidth(l, font))
		}
		return lines, w, float32(len(lines)) * line
	}
}

// mermaidClusters splits s into what the reader sees as characters, keeping
// an emoji together with its variation selector, skin tone and joiners.
func mermaidClusters(s string) []string {
	var out []string
	joined, flags := false, 0
	for _, r := range s {
		flag := r >= 0x1F1E6 && r <= 0x1F1FF
		extend := unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == 0x200D || r >= 0xFE00 && r <= 0xFE0F || r >= 0x1F3FB && r <= 0x1F3FF
		if len(out) > 0 && (extend || joined || flag && flags%2 == 1) {
			out[len(out)-1] += string(r)
		} else {
			out = append(out, string(r))
		}
		joined = r == 0x200D
		if flag {
			flags++
		} else {
			flags = 0
		}
	}
	return out
}

// mermaidClusterWidth estimates, on the wide side, a character's advance.
func mermaidClusterWidth(cl string, font float32) float32 {
	var r rune
	for _, r = range cl {
		break
	}
	em := float32(0.62)
	switch {
	case r >= 0x1F000 || strings.ContainsRune(cl, 0xFE0F) || r >= 0x2600 && r <= 0x27BF || r >= 0x2B00 && r <= 0x2BFF:
		em = 1.36 // emoji
	case r >= 0x1100:
		em = 1.04 // CJK and full width
	case strings.ContainsRune(" .,:;!|'`ijl", r):
		em = 0.33
	case strings.ContainsRune("frt()[]{}/\\-\"", r):
		em = 0.44
	case strings.ContainsRune("mwMW@%", r):
		em = 0.95
	case r >= 'A' && r <= 'Z':
		em = 0.76
	}
	return em * font
}

func mermaidTextWidth(s string, font float32) float32 {
	var w float32
	for _, cl := range mermaidClusters(s) {
		w += mermaidClusterWidth(cl, font)
	}
	return w
}

// mermaidWrap breaks one paragraph into lines of at most maxW: between
// words, between CJK characters (not before closing or after opening
// punctuation), and inside a word only when it is wider than a line.
func mermaidWrap(s string, font, maxW float32) []string {
	const noStart, noEnd = "、。，．；：！？）」』】》〉”’,.;:!?)]}%…", "（「『【《〈“‘([{"
	wide := func(cl string) bool {
		for _, r := range cl {
			return r >= 0x1100
		}
		return false
	}
	var toks []string // unbreakable pieces, spaces on their own
	for _, cl := range mermaidClusters(strings.TrimSpace(s)) {
		if n := len(toks); n > 0 {
			prev := mermaidClusters(toks[n-1])
			last := prev[len(prev)-1]
			glue := cl != " " && last != " " &&
				(!wide(cl) && !wide(last) || strings.Contains(noStart, cl) || strings.Contains(noEnd, last))
			if glue {
				toks[n-1] += cl
				continue
			}
		}
		toks = append(toks, cl)
	}
	var lines []string
	cur, curW := "", float32(0)
	flush := func() {
		if t := strings.TrimSpace(cur); t != "" {
			lines = append(lines, t)
		}
		cur, curW = "", 0
	}
	for _, tok := range toks {
		w := mermaidTextWidth(tok, font)
		if cur != "" && tok != " " && curW+w > maxW {
			flush()
		}
		if w > maxW {
			for _, cl := range mermaidClusters(tok) {
				cw := mermaidClusterWidth(cl, font)
				if cur != "" && curW+cw > maxW {
					flush()
				}
				cur, curW = cur+cl, curW+cw
			}
			continue
		}
		if cur == "" && tok == " " {
			continue
		}
		cur, curW = cur+tok, curW+w
	}
	flush()
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func (n *mermaidNode) measure() {
	node := mermaidMeasure(mermaidNodeFont, mermaidNodeLine)
	var w, h float32
	if n.shape == mermaidDiamond {
		n.lines, w, h = node(n.label, mermaidStateWrap)
		// Keep a balanced ~2:1 rhombus aspect ratio while guaranteeing the
		// inscribed text box (iw x ih) satisfies iw/W + ih/H <= 1.
		iw, ih := w+18, h+12
		n.h = max(68, ih*1.85, ih+iw*0.48)
		n.w = max(108, iw/(1-ih/n.h))
		return
	}
	n.lines, w, h = node(n.label, mermaidRectWrap)
	n.w, n.h = max(76, w+30), max(38, h+20)
	if n.shape == mermaidStadium {
		n.w = max(n.w, w+max(30, n.h*0.82))
	}
	if n.id == "[*]" || n.id == "[*]end" {
		n.w = n.h
	}
}

func layoutMermaidGraph(g *mermaidGraph) {
	for i := range g.nodes {
		g.nodes[i].measure()
	}
	label := mermaidMeasure(mermaidLabelFont, mermaidLabelLine)
	for i := range g.edges {
		e := &g.edges[i]
		e.lines, e.lw, e.lh, e.pts = nil, 0, 0, nil
		if e.label != "" {
			var w, h float32
			e.lines, w, h = label(e.label, mermaidLabelWrap)
			e.lw, e.lh = w+2*mermaidLabelPadX, h+2*mermaidLabelPadY
		}
	}
	if g.kind == "sequence" {
		layoutMermaidSequence(g)
	} else {
		layoutMermaidFlow(g)
	}
	g.fit()
}

// fit moves the drawing to the margins and records its size.
func (g *mermaidGraph) fit() {
	x0, y0, x1, y1 := float32(1e9), float32(1e9), float32(-1e9), float32(-1e9)
	add := func(ax, ay, bx, by float32) {
		x0, y0, x1, y1 = min(x0, ax), min(y0, ay), max(x1, bx), max(y1, by)
	}
	for _, n := range g.nodes {
		add(n.x, n.y, n.x+n.w, n.y+n.h)
	}
	for _, e := range g.edges {
		for _, p := range e.pts {
			add(p.x, p.y, p.x, p.y)
		}
		if len(e.lines) > 0 {
			add(e.lx, e.ly, e.lx+e.lw, e.ly+e.lh)
		}
	}
	dx, dy := mermaidMargin-x0, mermaidMargin-y0
	for i := range g.nodes {
		g.nodes[i].x += dx
		g.nodes[i].y += dy
	}
	for i := range g.edges {
		e := &g.edges[i]
		e.lx, e.ly = e.lx+dx, e.ly+dy
		for k := range e.pts {
			e.pts[k].x += dx
			e.pts[k].y += dy
		}
	}
	g.w, g.h = x1-x0+2*mermaidMargin, y1-y0+2*mermaidMargin
}

func (g *mermaidGraph) bounds() (w, h float32) {
	return max(260, g.w), max(100, g.h)
}

func layoutMermaidSequence(g *mermaidGraph) {
	var top float32
	for _, n := range g.nodes {
		top = max(top, n.h)
	}
	// Lifelines stand apart enough for the messages between neighbours.
	gap := make([]float32, len(g.nodes))
	for i := range gap {
		gap[i] = 32
	}
	for _, e := range g.edges {
		a, b := g.nodeIdx[e.from], g.nodeIdx[e.to]
		if a > b {
			a, b = b, a
		}
		if a == b {
			gap[a] = max(gap[a], 34+e.lw-g.nodes[a].w/2)
		} else if b == a+1 {
			gap[a] = max(gap[a], e.lw+24-(g.nodes[a].w+g.nodes[b].w)/2)
		}
	}
	var x float32
	for i := range g.nodes {
		n := &g.nodes[i]
		n.x, n.y, n.h, n.col = x, 0, top, i
		x += n.w + gap[i]
	}
	y := top + 14
	for i := range g.edges {
		e := &g.edges[i]
		u, v := &g.nodes[g.nodeIdx[e.from]], &g.nodes[g.nodeIdx[e.to]]
		x1, x2 := u.x+u.w/2, v.x+v.w/2
		if u == v {
			e.pts = []mermaidPoint{{x1, y + 6}, {x1 + 26, y + 6}, {x1 + 26, y + 22}, {x1, y + 22}}
			e.lx, e.ly = x1+30, y+14-e.lh/2
			y += max(28, e.lh+8) + 8
			continue
		}
		e.lx, e.ly = (x1+x2-e.lw)/2, y
		y += max(14, e.lh) + 3
		e.pts = []mermaidPoint{{x1, y}, {x2, y}}
		y += 12
	}
}

// A slot is a place in a rank: a node, or a bend of an edge passing it.
type mermaidSlot struct {
	node  int // -1 for a bend
	c, cw float32
	m, mh float32 // along the ranks
	order float32
}

// layoutMermaidFlow ranks the nodes by longest path, orders each rank to
// follow its neighbours, and places the ranks centred on the widest. It
// works in two axes, c across a rank and m along the ranks, which are x and
// y for TD and the other way round for LR.
func layoutMermaidFlow(g *mermaidGraph) {
	lr := g.direction == "LR"
	rank, reversed := g.ranks()

	var slots []mermaidSlot
	maxRank := 0
	for i, nd := range g.nodes {
		sl := mermaidSlot{node: i, cw: nd.w, mh: nd.h}
		if lr {
			sl.cw, sl.mh = nd.h, nd.w
		}
		slots = append(slots, sl)
		maxRank = max(maxRank, rank[i])
	}
	layers := make([][]int, maxRank+1)
	for i := range g.nodes {
		layers[rank[i]] = append(layers[rank[i]], i)
	}
	// Each edge as the slots it passes, downwards.
	paths := make([][]int, len(g.edges))
	up, down := map[int][]int{}, map[int][]int{}
	for ei, e := range g.edges {
		u, v := g.nodeIdx[e.from], g.nodeIdx[e.to]
		if u == v {
			extra := 2 * mermaidVirtualGap
			if len(e.lines) > 0 {
				lc := e.lw
				if lr {
					lc = e.lh
				}
				extra += 2 * (lc + 10)
			}
			slots[u].cw += extra // symmetric room for the side loop and its label pill
			continue
		}
		if reversed[ei] {
			u, v = v, u
		}
		path := []int{u}
		for r := rank[u] + 1; r < rank[v]; r++ {
			vw := mermaidVirtualWidth
			// Reserve horizontal clearance on the entry virtual slot of a labelled
			// skipping edge so its label pill sits cleanly on the branch without
			// colliding with sibling labels or adjacent rank cards.
			if len(e.lines) > 0 && ((!reversed[ei] && r == rank[u]+1) || (reversed[ei] && r == rank[v]-1)) {
				lc := e.lw
				if lr {
					lc = e.lh
				}
				vw = max(vw, lc*0.85+8)
			}
			slots = append(slots, mermaidSlot{node: -1, cw: vw})
			layers[r] = append(layers[r], len(slots)-1)
			path = append(path, len(slots)-1)
		}
		path = append(path, v)
		paths[ei] = path
		for k := 1; k < len(path); k++ {
			down[path[k-1]] = append(down[path[k-1]], path[k])
			up[path[k]] = append(up[path[k]], path[k-1])
		}
	}

	// Order the ranks by the mean place of the neighbours, both ways.
	place := func(layer []int) {
		for k, i := range layer {
			slots[i].order = (float32(k) + 0.5) / float32(len(layer))
		}
	}
	for _, l := range layers {
		place(l)
	}
	sortBy := func(layer []int, next map[int][]int) {
		key := map[int]float32{}
		for _, i := range layer {
			key[i] = slots[i].order
			if nb := next[i]; len(nb) > 0 {
				var sum float32
				for _, j := range nb {
					sum += slots[j].order
				}
				key[i] = sum / float32(len(nb))
			}
		}
		sort.SliceStable(layer, func(a, b int) bool { return key[layer[a]] < key[layer[b]] })
		place(layer)
	}
	for range 4 {
		for r := 1; r <= maxRank; r++ {
			sortBy(layers[r], up)
		}
		for r := maxRank - 1; r >= 0; r-- {
			sortBy(layers[r], down)
		}
	}

	// Across: one after the other by their own width, ranks centred.
	width := func(layer []int) (total float32) {
		for k, i := range layer {
			if k > 0 {
				total += mermaidSlotGap(slots[layer[k-1]], slots[i])
			}
			total += slots[i].cw
		}
		return total
	}
	var widest float32
	for _, l := range layers {
		widest = max(widest, width(l))
	}
	for r, l := range layers {
		c := (widest - width(l)) / 2
		for k, i := range l {
			if k > 0 {
				c += mermaidSlotGap(slots[l[k-1]], slots[i])
			}
			slots[i].c = c + slots[i].cw/2
			c += slots[i].cw
			if j := slots[i].node; j >= 0 {
				g.nodes[j].row, g.nodes[j].col = r, k
			}
		}
	}

	// Weighted 1D monotonic block projection (exact PAVA least-squares solver):
	// enforces non-overlapping slot spacing in O(|layer|) without left/right drift,
	// giving real nodes higher inertia so bypass edges route cleanly around cards.
	projectLayer := func(l []int, desired []float32, virtualWeight float32) {
		m := len(l)
		if m == 0 {
			return
		}
		prefix := make([]float32, m)
		for k := 1; k < m; k++ {
			a, b := slots[l[k-1]], slots[l[k]]
			prefix[k] = prefix[k-1] + a.cw/2 + mermaidSlotGap(a, b) + b.cw/2
		}
		type pavaBlock struct {
			start, end  int
			sumWZ, sumW float32
		}
		blocks := make([]pavaBlock, 0, m)
		for k, idx := range l {
			w := float32(16)
			if slots[idx].node < 0 {
				w = virtualWeight
			}
			tz := desired[idx] - prefix[k]
			blocks = append(blocks, pavaBlock{start: k, end: k, sumWZ: w * tz, sumW: w})
			for len(blocks) >= 2 {
				n := len(blocks)
				prev, cur := blocks[n-2], blocks[n-1]
				if prev.sumWZ/prev.sumW <= cur.sumWZ/cur.sumW {
					break
				}
				blocks[n-2] = pavaBlock{
					start: prev.start,
					end:   cur.end,
					sumWZ: prev.sumWZ + cur.sumWZ,
					sumW:  prev.sumW + cur.sumW,
				}
				blocks = blocks[:n-1]
			}
		}
		for _, b := range blocks {
			z := b.sumWZ / b.sumW
			for k := b.start; k <= b.end; k++ {
				slots[l[k]].c = z + prefix[k]
			}
		}
	}

	// Align connected nodes along vertical/horizontal spines and straighten
	// multi-rank virtual bend chains into clean vertical bypass rails.
	railAnchor := func(p []int) float32 {
		u, w := p[0], p[len(p)-1]
		uOut, wIn := len(down[u]), len(up[w])
		switch {
		case uOut <= 1 && wIn > 1:
			return slots[u].c
		case uOut > 1 && wIn <= 1:
			return slots[w].c
		default:
			return 0.5 * (slots[u].c + slots[w].c)
		}
	}
	straightenRail := func(p []int, anchor float32) float32 {
		var sum, lo, hi float32
		lo, hi = 1e9, -1e9
		cnt := 0
		for _, idx := range p[1 : len(p)-1] {
			c := slots[idx].c
			sum += c
			lo, hi = min(lo, c), max(hi, c)
			cnt++
		}
		if cnt == 0 {
			return anchor
		}
		mean := sum / float32(cnt)
		if mean > anchor+3 {
			return hi
		}
		if mean < anchor-3 {
			return lo
		}
		return anchor
	}

	desired := make([]float32, len(slots))
	for iter := range 12 {
		for i := range slots {
			desired[i] = slots[i].c
			if slots[i].node < 0 {
				continue
			}
			var wSum, cSum float32
			for _, j := range up[i] {
				w := float32(3)
				if slots[j].node < 0 {
					w = 0.8
				}
				cSum += w * slots[j].c
				wSum += w
			}
			for _, j := range down[i] {
				w := float32(3)
				if slots[j].node < 0 {
					w = 0.8
				}
				cSum += w * slots[j].c
				wSum += w
			}
			if wSum > 0 {
				desired[i] = 0.35*slots[i].c + 0.65*(cSum/wSum)
			}
		}
		for _, p := range paths {
			if len(p) <= 2 {
				continue
			}
			anchor := railAnchor(p)
			target := anchor
			if iter > 0 {
				target = straightenRail(p, anchor)
			}
			for _, idx := range p[1 : len(p)-1] {
				desired[idx] = target
			}
		}
		for _, l := range layers {
			projectLayer(l, desired, 1.5)
		}
	}
	// Final rail-locking passes:
	// Pass A projects every virtual chain directly toward its natural anchor
	// while holding real nodes fixed, measuring true obstacle pushes without
	// stale iteration lag. Pass B snaps all virtual slots of each chain onto
	// the single obstacle-clearing straight column (hi, lo, or anchor).
	lockRealWeight := float32(256)
	projectLocked := func() {
		for _, l := range layers {
			m := len(l)
			if m == 0 {
				continue
			}
			prefix := make([]float32, m)
			for k := 1; k < m; k++ {
				a, b := slots[l[k-1]], slots[l[k]]
				prefix[k] = prefix[k-1] + a.cw/2 + mermaidSlotGap(a, b) + b.cw/2
			}
			type pavaBlock struct {
				start, end  int
				sumWZ, sumW float32
			}
			blocks := make([]pavaBlock, 0, m)
			for k, idx := range l {
				w := lockRealWeight
				if slots[idx].node < 0 {
					w = 1
				}
				tz := desired[idx] - prefix[k]
				blocks = append(blocks, pavaBlock{start: k, end: k, sumWZ: w * tz, sumW: w})
				for len(blocks) >= 2 {
					n := len(blocks)
					prev, cur := blocks[n-2], blocks[n-1]
					if prev.sumWZ/prev.sumW <= cur.sumWZ/cur.sumW {
						break
					}
					blocks[n-2] = pavaBlock{
						start: prev.start,
						end:   cur.end,
						sumWZ: prev.sumWZ + cur.sumWZ,
						sumW:  prev.sumW + cur.sumW,
					}
					blocks = blocks[:n-1]
				}
			}
			for _, b := range blocks {
				z := b.sumWZ / b.sumW
				for k := b.start; k <= b.end; k++ {
					slots[l[k]].c = z + prefix[k]
				}
			}
		}
	}
	for i := range slots {
		desired[i] = slots[i].c
	}
	for _, p := range paths {
		if len(p) <= 2 {
			continue
		}
		anchor := railAnchor(p)
		for _, idx := range p[1 : len(p)-1] {
			desired[idx] = anchor
		}
	}
	projectLocked()
	for range 2 {
		for i := range slots {
			desired[i] = slots[i].c
		}
		for _, p := range paths {
			if len(p) <= 2 {
				continue
			}
			anchor := railAnchor(p)
			lo, hi := float32(1e9), float32(-1e9)
			for _, idx := range p[1 : len(p)-1] {
				lo, hi = min(lo, slots[idx].c), max(hi, slots[idx].c)
			}
			target := anchor
			switch {
			case hi > anchor+0.5 && anchor-lo <= hi-anchor:
				target = hi
			case lo < anchor-0.5:
				target = lo
			}
			for _, idx := range p[1 : len(p)-1] {
				desired[idx] = target
			}
		}
		projectLocked()
	}

	g.placeFlow(slots, layers, paths, reversed, lr)
}

func mermaidSlotGap(a, b mermaidSlot) float32 {
	if a.node < 0 || b.node < 0 {
		return mermaidVirtualGap
	}
	return mermaidColGap
}

// ranks gives each node the length of the longest path to it, leaving out
// the edges that close a cycle, which reversed marks.
func (g *mermaidGraph) ranks() (rank []int, reversed []bool) {
	n := len(g.nodes)
	reversed = make([]bool, len(g.edges))
	out := make([][]int, n)
	inDeg := make([]int, n)
	for ei, e := range g.edges {
		u, v := g.nodeIdx[e.from], g.nodeIdx[e.to]
		if u != v {
			out[u] = append(out[u], ei)
			inDeg[v]++
		}
	}
	state := make([]uint8, n) // 1 on the way, 2 done
	var topo []int            // in reverse
	var visit func(int)
	visit = func(u int) {
		state[u] = 1
		for _, ei := range out[u] {
			switch v := g.nodeIdx[g.edges[ei].to]; state[v] {
			case 0:
				visit(v)
			case 1:
				reversed[ei] = true
			}
		}
		state[u] = 2
		topo = append(topo, u)
	}
	for i := range n {
		if inDeg[i] == 0 && state[i] == 0 {
			visit(i)
		}
	}
	for i := range n {
		if state[i] == 0 {
			visit(i)
		}
	}
	rank = make([]int, n)
	// A reversed edge v→u agrees with this order too, so it may rank as well.
	for k := n - 1; k >= 0; k-- {
		u := topo[k]
		for _, ei := range out[u] {
			if !reversed[ei] {
				v := g.nodeIdx[g.edges[ei].to]
				rank[v] = max(rank[v], rank[u]+1)
			}
		}
	}
	return rank, reversed
}

// placeFlow sets the ranks one after the other by their tallest node, with
// room between them for the labels of the edges there, and routes the edges.
func (g *mermaidGraph) placeFlow(slots []mermaidSlot, layers [][]int, paths [][]int, reversed []bool, lr bool) {
	// Where on a node's side each of its edges starts, left to right by
	// where it leads, so that no two leave from the same point.
	type end struct{ edge, node, other int }
	var tops, bottoms = map[int][]end{}, map[int][]end{}
	for ei, p := range paths {
		if len(p) == 0 {
			continue
		}
		a, b := p[0], p[len(p)-1]
		bottoms[a] = append(bottoms[a], end{ei, a, p[1]})
		tops[b] = append(tops[b], end{ei, b, p[len(p)-2]})
	}
	startOff, endOff := make([]float32, len(paths)), make([]float32, len(paths))
	spread := func(ends map[int][]end, off []float32) {
		for node, list := range ends {
			sort.SliceStable(list, func(i, j int) bool { return slots[list[i].other].c < slots[list[j].other].c })
			maxStep := float32(26)
			if j := slots[node].node; j >= 0 && g.nodes[j].shape == mermaidDiamond {
				maxStep = 28
			}
			step := min(maxStep, slots[node].cw*0.56/float32(len(list)))
			for k, e := range list {
				off[e.edge] = (float32(k) - float32(len(list)-1)/2) * step
			}
		}
	}
	spread(bottoms, startOff)
	spread(tops, endOff)

	// inset is how far inside its box the outline of a node is, off from the
	// middle of the side.
	inset := func(slot int, off float32) float32 {
		nd := g.nodes[slot]
		cw, mh := nd.w, nd.h
		if lr {
			cw, mh = nd.h, nd.w
		}
		off = max(off, -off)
		if nd.shape == mermaidDiamond {
			return off / (cw / 2) * mh / 2
		}
		return 0
	}

	// Which gap a label sits in: the one after the edge's own source.
	labels := make([][]int, len(layers))
	rankOf := make([]int, len(slots))
	for r, l := range layers {
		for _, i := range l {
			rankOf[i] = r
		}
	}
	for ei, e := range g.edges {
		if len(e.lines) == 0 || len(paths[ei]) == 0 {
			continue
		}
		r := rankOf[paths[ei][0]]
		if reversed[ei] {
			r = rankOf[paths[ei][len(paths[ei])-1]] - 1
		}
		labels[r] = append(labels[r], ei)
	}
	size := func(ei int) (c, m float32) {
		if lr {
			return g.edges[ei].lh, g.edges[ei].lw
		}
		return g.edges[ei].lw, g.edges[ei].lh
	}
	// Where edge ei crosses gap r, at both of its sides.
	cross := func(ei, r int) (c1, c2 float32) {
		p := paths[ei]
		if len(p) == 0 {
			i := g.nodeIdx[g.edges[ei].from]
			c := slots[i].c + slots[i].cw/2
			return c, c
		}
		k := r - rankOf[p[0]]
		c1, c2 = slots[p[k]].c, slots[p[k+1]].c
		if k == 0 {
			c1 += startOff[ei]
		}
		if k+1 == len(p)-1 {
			c2 += endOff[ei]
		}
		return c1, c2
	}

	top := make([]float32, len(layers))
	bottom := make([]float32, len(layers))
	labelC, labelM := make([]float32, len(g.edges)), make([]float32, len(g.edges))
	var m float32
	for r, layer := range layers {
		var tall float32
		for _, i := range layer {
			tall = max(tall, slots[i].mh)
		}
		top[r], bottom[r] = m, m+tall
		for _, i := range layer {
			slots[i].m = m + tall/2
		}
		m += tall
		list := labels[r]
		if len(list) == 0 {
			m += mermaidRowGap
			continue
		}
		// Labels stay on their edges. Those that would meet go to rows of
		// their own; with a row each, they always fit.
		var row float32
		for _, ei := range list {
			_, lm := size(ei)
			row = max(row, lm+mermaidLabelGap)
		}
		for rows := 1; ; rows++ {
			gap := mermaidRowGap*0.9 + float32(rows)*row
			type box struct {
				row    int
				lo, hi float32
			}
			var put []box
			fits := true
			order := append([]int(nil), list...)
			sort.SliceStable(order, func(i, j int) bool {
				a, _ := cross(order[i], r)
				b, _ := cross(order[j], r)
				return a < b
			})
			for _, ei := range order {
				lc, _ := size(ei)
				c1, c2 := cross(ei, r)
				placed := false
				for k := range rows {
					at := mermaidRowGap*0.45 + (float32(k)+0.5)*row
					c := mermaidCubicMidC(c1, c2, at/gap)
					b := box{k, c - lc/2 - mermaidLabelGap/2, c + lc/2 + mermaidLabelGap/2}
					clash := false
					for _, o := range put {
						clash = clash || o.row == k && b.lo < o.hi && o.lo < b.hi
					}
					if clash {
						continue
					}
					put, placed = append(put, b), true
					labelC[ei], labelM[ei] = c, bottom[r]+at
					break
				}
				if fits = placed; !fits {
					break
				}
			}
			if fits || rows >= len(list) {
				m += gap
				break
			}
		}
	}

	pt := func(c, m float32) mermaidPoint {
		if lr {
			return mermaidPoint{m, c}
		}
		return mermaidPoint{c, m}
	}
	for i := range g.nodes {
		nd := &g.nodes[i]
		p := pt(slots[i].c, slots[i].m)
		nd.x, nd.y = p.x-nd.w/2, p.y-nd.h/2
	}
	for ei := range g.edges {
		e := &g.edges[ei]
		p := paths[ei]
		if len(p) == 0 { // to itself: a loop at the far side, with its label right beside it
			i := g.nodeIdx[e.from]
			cw, mh := g.nodes[i].w, g.nodes[i].h
			if lr {
				cw, mh = mh, cw
			}
			off := min(9, mh/4)
			side := slots[i].c + cw/2
			at := side
			if g.nodes[i].shape == mermaidDiamond {
				at -= off / (mh / 2) * cw / 2
			}
			e.pts = []mermaidPoint{
				pt(at, slots[i].m-off), pt(side+mermaidVirtualGap, slots[i].m-off),
				pt(side+mermaidVirtualGap, slots[i].m+off), pt(at, slots[i].m+off),
			}
			if len(e.lines) > 0 {
				lc := e.lw
				if lr {
					lc = e.lh
				}
				c := pt(side+mermaidVirtualGap+6+lc/2, slots[i].m)
				e.lx, e.ly = c.x-e.lw/2, c.y-e.lh/2
			}
			continue
		}
		var pts []mermaidPoint
		for k, i := range p {
			r := rankOf[i]
			switch {
			case k == 0:
				c := slots[i].c + startOff[ei]
				portM := slots[i].m + slots[i].mh/2 - inset(i, startOff[ei])
				pts = append(pts, pt(c, portM))
				if bottom[r]-portM > 16 {
					pts = append(pts, pt(c, bottom[r]))
				}
			case k == len(p)-1:
				c := slots[i].c + endOff[ei]
				portM := slots[i].m - slots[i].mh/2 + inset(i, endOff[ei])
				if portM-top[r] > 16 {
					pts = append(pts, pt(c, top[r]))
				}
				pts = append(pts, pt(c, portM))
			default:
				pts = append(pts, pt(slots[i].c, top[r]), pt(slots[i].c, bottom[r]))
			}
		}
		if reversed[ei] {
			for a, b := 0, len(pts)-1; a < b; a, b = a+1, b-1 {
				pts[a], pts[b] = pts[b], pts[a]
			}
		}
		for _, q := range pts { // drop points that repeat the last one
			if l := len(e.pts); l > 0 && q == e.pts[l-1] {
				continue
			}
			e.pts = append(e.pts, q)
		}
		if len(e.lines) > 0 {
			c := pt(labelC[ei], labelM[ei])
			e.lx, e.ly = c.x-e.lw/2, c.y-e.lh/2
		}
	}
}

// mermaidCubicMidC returns the cross-axis coordinate of our vertical-tangent
// (or horizontal-tangent) cubic Bezier S-curve at main-axis fraction u in [0,1].
func mermaidCubicMidC(c1, c2, u float32) float32 {
	u = min(1, max(0, u))
	lo, hi := float32(0), float32(1)
	for range 8 {
		t := 0.5 * (lo + hi)
		// y(t)/gap for control points at 0, 0.5, 0.5, 1: 1.5*t*(1-t) + t^3
		yt := 1.5*t*(1-t) + t*t*t
		if yt < u {
			lo = t
		} else {
			hi = t
		}
	}
	t := 0.5 * (lo + hi)
	s := t * t * (3 - 2*t)
	return c1 + (c2-c1)*s
}
