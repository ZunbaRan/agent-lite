package loop

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ScannedFile represents one readable (or unreadable-flagged) file discovered across accessible projects.
type ScannedFile struct {
	SourceKey     string
	ProjectID     string
	ProjectTitle  string
	Isolated      bool
	RelPath       string
	AbsPath       string
	Ext           string
	Content       string
	Lines         []string
	ContentHash   string
	ModTime       time.Time
	FileSize      int64
	Readable      bool
	StudioKind    string // "" | "docs" | "sheets" | "slides"
	StudioRoot    string
	StudioTab     string
	Units         []ProjectedUnit
	ProjectedRows []ScannedRow
}

// ScannedRow represents one normalized structured record parsed from CSV, Markdown tables, Studio sheets, or JSON arrays.
type ScannedRow struct {
	ProjectID    string
	ProjectTitle string
	RelPath      string
	RowKey       string
	LineNum      int
	ContentHash  string
	RawExcerpt   string
	Fields       map[string]string
}

// NamedFigure captures a named business figure/price/rate/SLA ("企业版席位费 = 299 元") for cross-project conflict checks.
type NamedFigure struct {
	NormKey      string
	DisplayKey   string
	RawVal       string
	NumVal       float64
	Unit         string
	ProjectID    string
	ProjectTitle string
	Isolated     bool
	RelPath      string
	LineNum      int
	LineExcerpt  string
	ContentHash  string
}

// ConflictPair pairs two contradictory NamedFigures discovered across documents or projects.
type ConflictPair struct {
	Key   string
	Left  NamedFigure
	Right NamedFigure
}

// WorkspaceSnapshot holds the deterministic read-only snapshot of all projects covered by a Loop.
type WorkspaceSnapshot struct {
	Projects           []ProjectRef
	OfflineProjectIDs  map[string]bool
	MissingRoots       int
	Files              []ScannedFile
	Rows               []ScannedRow
	Conflicts          []ConflictPair
	SnapshotHash       string
	ScannedAt          time.Time
}

// QuickStatEntry captures lightweight os.Stat metadata for the 0-Token cursor fast path.
type QuickStatEntry struct {
	SourceKey string
	ModUnix   int64
	Size      int64
}

const maxScanFileBytes = 2 << 20 // 2 MB cap per text file

var skipDirNames = map[string]bool{
	".git": true, "node_modules": true, "_meta": true, "_conflicts": true,
	"notes_archive": true, "dist": true, "bin": true, "vendor": true,
}

var textExts = map[string]bool{
	".md": true, ".txt": true, ".csv": true, ".tsv": true, ".json": true,
	".yaml": true, ".yml": true, ".go": true, ".ts": true, ".tsx": true, ".js": true,
}

// QuickStatProjects walks all directories covered by l using ONLY os.Stat / EvalSymlinks
// (zero file opens, zero SHA-256 reads, zero regex passes), enabling <2ms 0-Token gate checks.
func QuickStatProjects(l Loop, accessible []ProjectRef) ([]QuickStatEntry, int) {
	var out []QuickStatEntry
	missing := 0
	for _, p := range accessible {
		if !l.CoversProjectRef(p) || strings.TrimSpace(p.Dir) == "" {
			continue
		}
		if !quickStatRoot(&out, p, p.Dir, "") {
			missing++
		}
		for i, extDir := range p.ExternalDirs {
			if strings.TrimSpace(extDir) == "" {
				continue
			}
			if !quickStatRoot(&out, p, extDir, fmt.Sprintf("mounted_%d/", i+1)) {
				missing++
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceKey < out[j].SourceKey })
	return out, missing
}

func quickStatRoot(out *[]QuickStatEntry, proj ProjectRef, rootDir, prefix string) bool {
	canonRoot, ok := canonicalDir(rootDir)
	if !ok {
		return false
	}
	_ = filepath.WalkDir(canonRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != canonRoot && (strings.HasPrefix(name, ".") || skipDirNames[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		rel, rerr := filepath.Rel(canonRoot, path)
		if rerr != nil {
			return nil
		}
		rel = prefix + filepath.ToSlash(rel)
		if isIgnoredInternalRel(rel) || isIgnoredStudioArtifactFile(rel) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		studioKind := detectStudioFile(rel, name)
		isStudioSlideHTML := strings.Contains(filepath.ToSlash(rel), "project/slides/") && ext == ".html"
		if !textExts[ext] && studioKind == "" && !isStudioSlideHTML && ext != ".pdf" && ext != ".docx" && ext != ".xlsx" && ext != ".pptx" {
			return nil
		}
		_, fi, valid := resolveSafeRegularFile(canonRoot, path)
		if !valid {
			return nil
		}
		*out = append(*out, QuickStatEntry{
			SourceKey: proj.ID + "::" + rel,
			ModUnix:   fi.ModTime().UTC().UnixNano(),
			Size:      fi.Size(),
		})
		return nil
	})
	return true
}

// ScanProjects builds a deterministic WorkspaceSnapshot across every ProjectRef covered by l.
func ScanProjects(l Loop, accessible []ProjectRef, now time.Time) WorkspaceSnapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	snap := WorkspaceSnapshot{
		ScannedAt:         now,
		OfflineProjectIDs: map[string]bool{},
	}
	for _, p := range accessible {
		if !l.CoversProjectRef(p) || strings.TrimSpace(p.Dir) == "" {
			continue
		}
		snap.Projects = append(snap.Projects, p)
		if !scanProjectRoot(&snap, p, p.Dir, "") {
			snap.MissingRoots++
			snap.OfflineProjectIDs[p.ID] = true
		}
		for i, extDir := range p.ExternalDirs {
			if strings.TrimSpace(extDir) == "" {
				continue
			}
			if !scanProjectRoot(&snap, p, extDir, fmt.Sprintf("mounted_%d/", i+1)) {
				snap.MissingRoots++
				snap.OfflineProjectIDs[p.ID] = true
			}
		}
	}

	sort.Slice(snap.Files, func(i, j int) bool {
		mi := strings.HasPrefix(snap.Files[i].RelPath, "mounted_")
		mj := strings.HasPrefix(snap.Files[j].RelPath, "mounted_")
		if mi != mj {
			return !mi
		}
		return snap.Files[i].SourceKey < snap.Files[j].SourceKey
	})

	var hashBuf strings.Builder
	var figures []NamedFigure
	for _, f := range snap.Files {
		hashBuf.WriteString(f.SourceKey)
		hashBuf.WriteByte(':')
		hashBuf.WriteString(f.ContentHash)
		hashBuf.WriteByte('\n')
		if !f.Readable {
			continue
		}
		snap.Rows = append(snap.Rows, parseRowsFromFile(f)...)
		if (f.Ext == ".md" || f.Ext == ".txt" || f.Ext == ".docx" || f.Ext == ".xlsx" || f.Ext == ".pptx" || f.Ext == ".pdf" ||
			f.StudioKind == "docs" || f.StudioKind == "sheets" || f.StudioKind == "slides") && !isMetaBoilerplateFile(f.RelPath) {
			figures = append(figures, extractNamedFigures(f)...)
		}
	}
	snap.Conflicts = findFigureConflicts(figures)
	snap.SnapshotHash = HashString(hashBuf.String())
	return snap
}

func canonicalDir(rootDir string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return "", false
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", false
	}
	return abs, true
}

func isWithinRoot(canonRoot, target string) bool {
	rel, err := filepath.Rel(canonRoot, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func resolveSafeRegularFile(canonRoot, entryPath string) (string, os.FileInfo, bool) {
	realPath, err := filepath.EvalSymlinks(entryPath)
	if err != nil {
		return "", nil, false
	}
	absReal, err := filepath.Abs(realPath)
	if err != nil || !isWithinRoot(canonRoot, absReal) {
		return "", nil, false
	}
	fi, err := os.Stat(absReal)
	if err != nil || !fi.Mode().IsRegular() {
		return "", nil, false
	}
	return absReal, fi, true
}

func isIgnoredInternalRel(rel string) bool {
	return rel == "MEMORY.md" || rel == "todos.json" || rel == "biz.json"
}

func isMetaBoilerplateFile(rel string) bool {
	base := strings.ToUpper(filepath.Base(rel))
	return base == "OVERVIEW.MD" || base == "AGENTS.MD" || base == "CLAUDE.MD" || base == "RUBRIC.MD" || base == "SKILL.MD"
}

func scanProjectRoot(snap *WorkspaceSnapshot, proj ProjectRef, rootDir, prefix string) bool {
	canonRoot, ok := canonicalDir(rootDir)
	if !ok {
		return false
	}
	_ = filepath.WalkDir(canonRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != canonRoot && (strings.HasPrefix(name, ".") || skipDirNames[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		rel, rerr := filepath.Rel(canonRoot, path)
		if rerr != nil {
			return nil
		}
		rel = prefix + filepath.ToSlash(rel)
		if isIgnoredInternalRel(rel) || isIgnoredStudioArtifactFile(rel) {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		studioKind := detectStudioFile(rel, name)
		isStudioSlideHTML := strings.Contains(filepath.ToSlash(rel), "project/slides/") && ext == ".html"
		if !textExts[ext] && studioKind == "" && !isStudioSlideHTML && ext != ".pdf" && ext != ".docx" && ext != ".xlsx" && ext != ".pptx" {
			return nil
		}
		realPath, fi, valid := resolveSafeRegularFile(canonRoot, path)
		if !valid {
			return nil
		}
		var studioRoot, studioTab string
		if sk, sr, stTab := classifyStudioMember(canonRoot, realPath, rel); sk != "" {
			studioKind, studioRoot, studioTab = sk, sr, stTab
		}
		maxBytes := int64(maxScanFileBytes)
		if ext == ".docx" || ext == ".xlsx" || ext == ".pptx" || ext == ".pdf" {
			maxBytes = maxOfficeScanFileBytes
		}
		// Oversized documents (> cap) are recorded as unreadable rather than
		// silently dropped so legal/compliance provenance denominators stay truthful.
		if fi.Size() > maxBytes {
			snap.Files = append(snap.Files, ScannedFile{
				SourceKey:    proj.ID + "::" + rel,
				ProjectID:    proj.ID,
				ProjectTitle: proj.Title,
				Isolated:     proj.Isolated,
				RelPath:      rel,
				AbsPath:      realPath,
				Ext:          ext,
				ContentHash:  fmt.Sprintf("oversize:%d:%d", fi.Size(), fi.ModTime().UTC().UnixNano()),
				ModTime:      fi.ModTime().UTC(),
				FileSize:     fi.Size(),
				Readable:     false,
				StudioKind:   studioKind,
				StudioRoot:   studioRoot,
				StudioTab:    studioTab,
			})
			return nil
		}

		fh, err := os.Open(realPath)
		if err != nil {
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(fh, maxBytes+1))
		_ = fh.Close()
		if err != nil {
			return nil
		}
		if int64(len(raw)) > maxBytes {
			snap.Files = append(snap.Files, ScannedFile{
				SourceKey:    proj.ID + "::" + rel,
				ProjectID:    proj.ID,
				ProjectTitle: proj.Title,
				Isolated:     proj.Isolated,
				RelPath:      rel,
				AbsPath:      realPath,
				Ext:          ext,
				ContentHash:  fmt.Sprintf("oversize:%d:%d", len(raw), fi.ModTime().UTC().UnixNano()),
				ModTime:      fi.ModTime().UTC(),
				FileSize:     int64(len(raw)),
				Readable:     false,
				StudioKind:   studioKind,
				StudioRoot:   studioRoot,
				StudioTab:    studioTab,
			})
			return nil
		}

		h := HashBytes(raw)
		var content string
		var lines []string
		var units []ProjectedUnit
		var projRows []ScannedRow
		var readable bool

		if ext == ".docx" || ext == ".xlsx" || ext == ".pptx" {
			if projOut, ok := projectOfficeBytes(proj, rel, ext, h, raw); ok {
				readable = true
				content = projOut.Content
				lines = projOut.Lines
				units = projOut.Units
				projRows = projOut.Rows
			}
		} else if ext == ".pdf" && studioKind == "" {
			if projOut, ok := projectOfficeBytes(proj, rel, ext, h, raw); ok {
				readable = true
				content = projOut.Content
				lines = projOut.Lines
				units = projOut.Units
				projRows = projOut.Rows
			} else {
				readable = false
			}
		} else if studioKind == "slides" && ext == ".html" {
			content, lines, readable = projectStudioSlideHTML(raw)
		} else {
			trimmedRaw := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) // Strip UTF-8 BOM
			readable = utf8.Valid(trimmedRaw) && !bytes.Contains(trimmedRaw, []byte{0})
			if readable {
				content = strings.ReplaceAll(string(trimmedRaw), "\r\n", "\n")
				content = strings.ReplaceAll(content, "\r", "\n")
				lines = strings.Split(content, "\n")
			}
		}

		snap.Files = append(snap.Files, ScannedFile{
			SourceKey:     proj.ID + "::" + rel,
			ProjectID:     proj.ID,
			ProjectTitle:  proj.Title,
			Isolated:      proj.Isolated,
			RelPath:       rel,
			AbsPath:       realPath,
			Ext:           ext,
			Content:       content,
			Lines:         lines,
			ContentHash:   h,
			ModTime:       fi.ModTime().UTC(),
			FileSize:      fi.Size(),
			Readable:      readable,
			StudioKind:    studioKind,
			StudioRoot:    studioRoot,
			StudioTab:     studioTab,
			Units:         units,
			ProjectedRows: projRows,
		})
		return nil
	})
	return true
}

func detectStudioFile(rel, base string) string {
	switch {
	case strings.HasSuffix(rel, "project/doc.json"):
		return "docs"
	case strings.HasSuffix(rel, "sheet/sheet.json"):
		return "sheets"
	case strings.HasSuffix(rel, "project/deck.json"):
		return "slides"
	default:
		_ = base
		return ""
	}
}

var colAliases = map[string]string{
	"客户": "client", "客户名称": "client", "公司": "client", "甲方": "client", "供应商": "client", "client": "client", "customer": "client", "account": "client",
	"阶段": "stage", "商机阶段": "stage", "跟进阶段": "stage", "stage": "stage", "phase": "stage",
	"最后跟进": "last_contact", "最近跟进": "last_contact", "最后联系": "last_contact", "更新日期": "updated_at", "最近更新": "updated_at", "last_contact": "last_contact", "last_contact_at": "last_contact", "updated_at": "updated_at",
	"状态": "status", "处理状态": "status", "工单状态": "status", "status": "status", "state": "status",
	"到期日": "due_date", "到期日期": "due_date", "应付日期": "due_date", "应收日期": "due_date", "截止日期": "due_date", "due_date": "due_date", "expiry_date": "expiry_date",
	"付款状态": "payment_status", "回款状态": "payment_status", "结算状态": "payment_status", "payment_status": "payment_status",
	"金额": "amount", "合同金额": "amount", "未付金额": "amount", "amount": "amount",
	"负责人": "owner", "销售": "owner", "跟进人": "owner", "owner": "owner",
	"问题": "issue", "反馈内容": "issue", "投诉内容": "issue", "标题": "title", "title": "title", "issue": "issue",
}

func canonicalCol(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(strings.Trim(raw, "*`\"' \uFEFF")))
	if mapped, ok := colAliases[clean]; ok {
		return mapped
	}
	return clean
}

func parseRowsFromFile(f ScannedFile) []ScannedRow {
	if len(f.ProjectedRows) > 0 {
		return f.ProjectedRows
	}
	if f.StudioKind == "sheets" {
		return parseStudioSheetRows(f)
	}
	switch f.Ext {
	case ".csv", ".tsv":
		return parseCSVRows(f)
	case ".md":
		return parseMarkdownTableRows(f)
	case ".json":
		return parseJSONArrayRows(f)
	default:
		return nil
	}
}

func parseCSVRows(f ScannedFile) []ScannedRow {
	r := csv.NewReader(strings.NewReader(f.Content))
	if f.Ext == ".tsv" {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1

	headers, err := r.Read()
	if err != nil || len(headers) == 0 {
		return nil
	}
	for i := range headers {
		headers[i] = strings.TrimSpace(strings.TrimPrefix(headers[i], "\uFEFF"))
	}

	var out []ScannedRow
	rowIdx := 0
	for {
		rec, rerr := r.Read()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			continue
		}
		lineNum, _ := r.FieldPos(0)
		if lineNum <= 0 {
			lineNum = rowIdx + 2
		}
		fields := map[string]string{}
		nonEmpty := false
		for c, val := range rec {
			if c >= len(headers) {
				break
			}
			v := strings.TrimSpace(val)
			if v != "" {
				nonEmpty = true
			}
			rawH := headers[c]
			fields[rawH] = v
			fields[canonicalCol(rawH)] = v
		}
		if !nonEmpty {
			continue
		}
		rowIdx++
		rawLine := strings.Join(rec, ",")
		if lineNum-1 >= 0 && lineNum-1 < len(f.Lines) && strings.TrimSpace(f.Lines[lineNum-1]) != "" {
			rawLine = f.Lines[lineNum-1]
		}
		out = append(out, ScannedRow{
			ProjectID:    f.ProjectID,
			ProjectTitle: f.ProjectTitle,
			RelPath:      f.RelPath,
			RowKey:       fmt.Sprintf("row-%d", rowIdx),
			LineNum:      lineNum,
			ContentHash:  f.ContentHash,
			RawExcerpt:   rawLine,
			Fields:       fields,
		})
	}
	return out
}

func parseStudioSheetRows(f ScannedFile) []ScannedRow {
	var doc struct {
		Sheets []struct {
			Name string     `json:"name"`
			Rows [][]string `json:"rows"`
		} `json:"sheets"`
		Rows [][]string `json:"rows"`
	}
	if err := json.Unmarshal([]byte(f.Content), &doc); err != nil {
		return nil
	}
	tables := [][][]string{}
	if len(doc.Rows) >= 2 {
		tables = append(tables, doc.Rows)
	}
	for _, sh := range doc.Sheets {
		if len(sh.Rows) >= 2 {
			tables = append(tables, sh.Rows)
		}
	}
	var out []ScannedRow
	for _, rows := range tables {
		headers := rows[0]
		for rIdx := 1; rIdx < len(rows); rIdx++ {
			rec := rows[rIdx]
			fields := map[string]string{}
			nonEmpty := false
			for c, val := range rec {
				if c >= len(headers) {
					break
				}
				v := strings.TrimSpace(val)
				if v != "" {
					nonEmpty = true
				}
				h := strings.TrimSpace(headers[c])
				fields[h] = v
				fields[canonicalCol(h)] = v
			}
			if !nonEmpty {
				continue
			}
			excerpt := firstNonEmpty(rec...)
			for _, ln := range f.Lines {
				if excerpt != "" && strings.Contains(ln, excerpt) {
					excerpt = strings.TrimSpace(ln)
					break
				}
			}
			out = append(out, ScannedRow{
				ProjectID:    f.ProjectID,
				ProjectTitle: f.ProjectTitle,
				RelPath:      f.RelPath,
				RowKey:       fmt.Sprintf("row-%d", rIdx),
				LineNum:      1,
				ContentHash:  f.ContentHash,
				RawExcerpt:   excerpt,
				Fields:       fields,
			})
		}
	}
	return out
}

func parseMarkdownTableRows(f ScannedFile) []ScannedRow {
	var out []ScannedRow
	for i := 0; i+2 < len(f.Lines); i++ {
		hdrLine := strings.TrimSpace(f.Lines[i])
		sepLine := strings.TrimSpace(f.Lines[i+1])
		if !strings.HasPrefix(hdrLine, "|") || !strings.HasPrefix(sepLine, "|") || !strings.Contains(sepLine, "---") {
			continue
		}
		headers := splitPipeCells(hdrLine)
		if len(headers) < 2 {
			continue
		}
		rowIdx := 0
		for j := i + 2; j < len(f.Lines); j++ {
			rowLine := strings.TrimSpace(f.Lines[j])
			if !strings.HasPrefix(rowLine, "|") {
				i = j - 1
				break
			}
			cells := splitPipeCells(rowLine)
			fields := map[string]string{}
			nonEmpty := false
			for c, h := range headers {
				val := ""
				if c < len(cells) {
					val = cells[c]
				}
				if val != "" {
					nonEmpty = true
				}
				fields[h] = val
				fields[canonicalCol(h)] = val
			}
			if nonEmpty {
				rowIdx++
				out = append(out, ScannedRow{
					ProjectID:    f.ProjectID,
					ProjectTitle: f.ProjectTitle,
					RelPath:      f.RelPath,
					RowKey:       fmt.Sprintf("L%d", j+1),
					LineNum:      j + 1,
					ContentHash:  f.ContentHash,
					RawExcerpt:   f.Lines[j],
					Fields:       fields,
				})
			}
			if j == len(f.Lines)-1 {
				i = j
			}
		}
	}
	return out
}

func splitPipeCells(line string) []string {
	trimmed := strings.Trim(strings.TrimSpace(line), "|")
	parts := strings.Split(trimmed, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func parseJSONArrayRows(f ScannedFile) []ScannedRow {
	trimmed := strings.TrimSpace(f.Content)
	if !strings.HasPrefix(trimmed, "[") {
		return nil
	}
	var arr []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
		return nil
	}
	var out []ScannedRow
	for idx, obj := range arr {
		fields := map[string]string{}
		var anchorVal string
		for k, v := range obj {
			sv := strings.TrimSpace(fmt.Sprint(v))
			fields[k] = sv
			ck := canonicalCol(k)
			fields[ck] = sv
			if anchorVal == "" && (ck == "client" || ck == "title" || ck == "issue") && sv != "" {
				anchorVal = sv
			}
		}
		lineNum := 1
		rawExcerpt := ""
		for li, ln := range f.Lines {
			if anchorVal != "" && strings.Contains(ln, anchorVal) {
				lineNum = li + 1
				rawExcerpt = strings.TrimSpace(ln)
				break
			}
		}
		if rawExcerpt == "" && len(f.Lines) > 0 {
			rawExcerpt = strings.TrimSpace(f.Lines[0])
		}
		out = append(out, ScannedRow{
			ProjectID:    f.ProjectID,
			ProjectTitle: f.ProjectTitle,
			RelPath:      f.RelPath,
			RowKey:       fmt.Sprintf("item-%d", idx+1),
			LineNum:      lineNum,
			ContentHash:  f.ContentHash,
			RawExcerpt:   rawExcerpt,
			Fields:       fields,
		})
	}
	return out
}

// Pattern matching named figures including thousand separators ("3,600,000 元", "$399", "¥128.5 万元", "99.95 %").
var kvFigureRE = regexp.MustCompile(`([\p{Han}A-Za-z][\p{Han}A-Za-z0-9_\-/ ]{2,24}?)\s*(?:[:：=]|为|\|)\s*([¥￥$]?)\s*([0-9]{1,3}(?:,[0-9]{3})+|[0-9]+)(?:\.([0-9]+))?\s*(万元/年|万元|亿元|元/年|元/月|元/席|元|美元|%|小时|天|日|ms|席)?`)

var genericFigureStopwords = map[string]bool{
	"更新时间": true, "日期": true, "版本": true, "序号": true, "编号": true, "总计": true, "合计": true, "页码": true,
	"付款周期": true, "结算周期": true, "账期": true, "通知期": true, "质保期": true, "有效期": true, "保存期限": true,
}

var leadingClauseOrdinalRE = regexp.MustCompile(`^(?:第[一二三四五六七八九十百零0-9]+[条章节款项]\s*|[0-9]+(?:\.[0-9]+)*[、.)\s]+|[（(][一二三四五六七八九十0-9]+[)）]\s*)`)

func extractNamedFigures(f ScannedFile) []NamedFigure {
	var out []NamedFigure
	for idx, line := range f.Lines {
		cleanLine := strings.TrimSpace(line)
		if cleanLine == "" || strings.HasPrefix(cleanLine, "```") || strings.HasPrefix(cleanLine, "> [口径对齐修订]") {
			continue
		}
		matches := kvFigureRE.FindAllStringSubmatch(cleanLine, 4)
		for _, m := range matches {
			if len(m) < 6 {
				continue
			}
			rawKey := strings.TrimSpace(strings.Trim(m[1], "*#-|> "))
			if idxBrk := strings.Index(rawKey, "] "); idxBrk >= 0 && strings.HasPrefix(rawKey, "[") {
				rawKey = strings.TrimSpace(rawKey[idxBrk+2:])
			}
			rawKey = strings.TrimSpace(leadingClauseOrdinalRE.ReplaceAllString(rawKey, ""))
			normKey := strings.ToLower(strings.Join(strings.Fields(rawKey), ""))
			if len([]rune(normKey)) < 3 || genericFigureStopwords[normKey] {
				continue
			}
			currSym := strings.TrimSpace(m[2])
			intPart := strings.ReplaceAll(m[3], ",", "")
			numStr := intPart
			rawNumStr := m[3]
			if m[4] != "" {
				numStr += "." + m[4]
				rawNumStr += "." + m[4]
			}
			unit := strings.TrimSpace(m[5])
			if unit == "" && currSym == "" {
				continue
			}
			num, err := strconv.ParseFloat(numStr, 64)
			if err != nil {
				continue
			}

			canonUnit := unit
			canonNum := num
			switch {
			case unit == "万元":
				canonUnit = "元"
				canonNum = num * 10000
			case unit == "万元/年":
				canonUnit = "元/年"
				canonNum = num * 10000
			case unit == "亿元":
				canonUnit = "元"
				canonNum = num * 100000000
			case unit == "" && currSym == "$":
				canonUnit = "美元"
			case unit == "" && (currSym == "¥" || currSym == "￥"):
				canonUnit = "元"
			}

			var rawDisplay string
			switch {
			case currSym != "" && unit != "":
				rawDisplay = currSym + rawNumStr + " " + unit
			case currSym != "":
				rawDisplay = currSym + rawNumStr
			default:
				rawDisplay = rawNumStr + " " + unit
			}

			out = append(out, NamedFigure{
				NormKey:      normKey + "::" + canonUnit,
				DisplayKey:   rawKey,
				RawVal:       strings.TrimSpace(rawDisplay),
				NumVal:       canonNum,
				Unit:         canonUnit,
				ProjectID:    f.ProjectID,
				ProjectTitle: f.ProjectTitle,
				Isolated:     f.Isolated,
				RelPath:      f.RelPath,
				LineNum:      idx + 1,
				LineExcerpt:  cleanLine,
				ContentHash:  f.ContentHash,
			})
		}
	}
	return out
}

func findFigureConflicts(figures []NamedFigure) []ConflictPair {
	byKey := map[string][]NamedFigure{}
	for _, fg := range figures {
		byKey[fg.NormKey] = append(byKey[fg.NormKey], fg)
	}
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var pairs []ConflictPair
	for _, k := range keys {
		list := byKey[k]
		if len(list) < 2 {
			continue
		}
		first := list[0]
		for _, other := range list[1:] {
			if other.ProjectID == first.ProjectID && other.RelPath == first.RelPath {
				continue
			}
			// Never cross-pair an isolated vault project with any other project!
			if (first.Isolated || other.Isolated) && first.ProjectID != other.ProjectID {
				continue
			}
			if math.Abs(other.NumVal-first.NumVal) > 1e-6 {
				pairs = append(pairs, ConflictPair{
					Key:   first.DisplayKey,
					Left:  first,
					Right: other,
				})
			}
		}
	}
	return pairs
}
