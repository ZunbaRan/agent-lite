package loop

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io/fs"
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
	SourceKey    string
	ProjectID    string
	ProjectTitle string
	RelPath      string
	AbsPath      string
	Ext          string
	Content      string
	Lines        []string
	ContentHash  string
	ModTime      time.Time
	Readable     bool
	StudioKind   string // "" | "docs" | "sheets" | "slides"
}

// ScannedRow represents one normalized structured record parsed from CSV, Markdown tables, or JSON arrays.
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
	Projects     []ProjectRef
	Files        []ScannedFile
	Rows         []ScannedRow
	Conflicts    []ConflictPair
	SnapshotHash string
	ScannedAt    time.Time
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

// ScanProjects builds a deterministic WorkspaceSnapshot across every ProjectRef covered by l.
func ScanProjects(l Loop, accessible []ProjectRef, now time.Time) WorkspaceSnapshot {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	snap := WorkspaceSnapshot{ScannedAt: now}
	for _, p := range accessible {
		if !l.CoversProject(p.ID) || strings.TrimSpace(p.Dir) == "" {
			continue
		}
		snap.Projects = append(snap.Projects, p)
		scanProjectRoot(&snap, p, p.Dir, "")
		for i, extDir := range p.ExternalDirs {
			if strings.TrimSpace(extDir) == "" {
				continue
			}
			scanProjectRoot(&snap, p, extDir, fmt.Sprintf("mounted_%d/", i+1))
		}
	}

	sort.Slice(snap.Files, func(i, j int) bool {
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
		if f.Ext == ".md" || f.Ext == ".txt" || f.StudioKind == "docs" {
			figures = append(figures, extractNamedFigures(f)...)
		}
	}
	snap.Conflicts = findFigureConflicts(figures)
	snap.SnapshotHash = HashString(hashBuf.String())
	return snap
}

func scanProjectRoot(snap *WorkspaceSnapshot, proj ProjectRef, rootDir, prefix string) {
	info, err := os.Stat(rootDir)
	if err != nil || !info.IsDir() {
		return
	}
	_ = filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != rootDir && (strings.HasPrefix(name, ".") || skipDirNames[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		rel, rerr := filepath.Rel(rootDir, path)
		if rerr != nil {
			return nil
		}
		rel = prefix + filepath.ToSlash(rel)
		if rel == "MEMORY.md" || rel == "todos.json" || rel == "biz.json" {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		studioKind := detectStudioFile(rel, name)
		if !textExts[ext] && studioKind == "" && ext != ".pdf" && ext != ".docx" {
			return nil
		}
		fi, serr := d.Info()
		if serr != nil || fi.Size() > maxScanFileBytes {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		h := HashBytes(raw)
		readable := utf8.Valid(raw) && !bytes.Contains(raw, []byte{0})
		if (ext == ".pdf" || ext == ".docx") && studioKind == "" {
			readable = false
		}
		var content string
		var lines []string
		if readable {
			content = strings.ReplaceAll(string(raw), "\r\n", "\n")
			lines = strings.Split(content, "\n")
		}
		snap.Files = append(snap.Files, ScannedFile{
			SourceKey:    proj.ID + "::" + rel,
			ProjectID:    proj.ID,
			ProjectTitle: proj.Title,
			RelPath:      rel,
			AbsPath:      path,
			Ext:          ext,
			Content:      content,
			Lines:        lines,
			ContentHash:  h,
			ModTime:      fi.ModTime().UTC(),
			Readable:     readable,
			StudioKind:   studioKind,
		})
		return nil
	})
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
	clean := strings.ToLower(strings.TrimSpace(strings.Trim(raw, "*`\"' ")))
	if mapped, ok := colAliases[clean]; ok {
		return mapped
	}
	return clean
}

func parseRowsFromFile(f ScannedFile) []ScannedRow {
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
	recs, err := r.ReadAll()
	if err != nil || len(recs) < 2 {
		return nil
	}
	headers := recs[0]
	var out []ScannedRow
	for idx := 1; idx < len(recs); idx++ {
		rec := recs[idx]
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
			rawH := strings.TrimSpace(headers[c])
			fields[rawH] = v
			fields[canonicalCol(rawH)] = v
		}
		if !nonEmpty {
			continue
		}
		lineNum := idx + 1
		rawLine := strings.Join(rec, ", ")
		if lineNum-1 < len(f.Lines) && strings.TrimSpace(f.Lines[lineNum-1]) != "" {
			rawLine = f.Lines[lineNum-1]
		}
		out = append(out, ScannedRow{
			ProjectID:    f.ProjectID,
			ProjectTitle: f.ProjectTitle,
			RelPath:      f.RelPath,
			RowKey:       fmt.Sprintf("row-%d", idx),
			LineNum:      lineNum,
			ContentHash:  f.ContentHash,
			RawExcerpt:   rawLine,
			Fields:       fields,
		})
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
		for k, v := range obj {
			sv := fmt.Sprint(v)
			fields[k] = sv
			fields[canonicalCol(k)] = sv
		}
		b, _ := json.Marshal(obj)
		out = append(out, ScannedRow{
			ProjectID:    f.ProjectID,
			ProjectTitle: f.ProjectTitle,
			RelPath:      f.RelPath,
			RowKey:       fmt.Sprintf("item-%d", idx+1),
			LineNum:      1,
			ContentHash:  f.ContentHash,
			RawExcerpt:   string(b),
			Fields:       fields,
		})
	}
	return out
}

// Pattern matching named figures like "企业版席位费：299 元", "SLA响应时限: 2小时", "| 企业版年费 | 9800 元 |"
var kvFigureRE = regexp.MustCompile(`([\p{Han}A-Za-z][\p{Han}A-Za-z0-9_\-/ ]{2,22}?)\s*(?:[:：=]|为|\|)\s*(?:¥|￥|\$)?\s*([0-9]+(?:\.[0-9]+)?)\s*(元/年|元/月|元/席|元|万元|%|小时|天|日|ms|席)`)

var genericFigureStopwords = map[string]bool{
	"更新时间": true, "日期": true, "版本": true, "序号": true, "编号": true, "总计": true, "合计": true, "页码": true,
}

func extractNamedFigures(f ScannedFile) []NamedFigure {
	var out []NamedFigure
	for idx, line := range f.Lines {
		cleanLine := strings.TrimSpace(line)
		if cleanLine == "" || strings.HasPrefix(cleanLine, "```") {
			continue
		}
		matches := kvFigureRE.FindAllStringSubmatch(cleanLine, 4)
		for _, m := range matches {
			if len(m) < 4 {
				continue
			}
			rawKey := strings.TrimSpace(strings.Trim(m[1], "*#-|> "))
			normKey := strings.ToLower(strings.Join(strings.Fields(rawKey), ""))
			if len([]rune(normKey)) < 3 || genericFigureStopwords[normKey] {
				continue
			}
			num, err := strconv.ParseFloat(m[2], 64)
			if err != nil {
				continue
			}
			unit := strings.TrimSpace(m[3])
			out = append(out, NamedFigure{
				NormKey:      normKey + "::" + unit,
				DisplayKey:   rawKey,
				RawVal:       m[2] + " " + unit,
				NumVal:       num,
				Unit:         unit,
				ProjectID:    f.ProjectID,
				ProjectTitle: f.ProjectTitle,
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
			if other.NumVal != first.NumVal {
				pairs = append(pairs, ConflictPair{
					Key:   first.DisplayKey,
					Left:  first,
					Right: other,
				})
				break
			}
		}
	}
	return pairs
}
