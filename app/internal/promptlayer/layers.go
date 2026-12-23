// Package promptlayer renders the transcript-side layers of the 4-layer prompt
// layout (spec section 9):
//
//	L1  tools + canonical system text      (frozen, identical for every member)
//	L2  <project_context> block            (frozen per prefix revision)
//	L3  [member_profile]                   (first transcript message)
//	L4  dynamic tail, e.g. [project_update] (appended only when it changed)
//
// L1 and L2 are built by the host (main.go and internal/project). This package
// owns L3 and the project part of L4. Everything here is a pure function of
// its inputs, apart from CollectProjectUpdate, which reads the project
// directory.
package promptlayer

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/project"
)

// Prompt layouts. A thread keeps its layout for life.
const (
	// LayoutV1 is the v0.10.1 layout: one personal system prompt, projects
	// reach the model through the dynamic tail only.
	LayoutV1 = ""
	// LayoutP2 is canonical L1 + frozen L2, with the member profile delivered
	// as the first transcript message.
	LayoutP2 = "p2"
	// LayoutP2Vault is LayoutP2 for a thread anchored to an isolated project:
	// the member profile carries no USER.md and no personal catalog.
	LayoutP2Vault = "p2v"
)

// CanonicalMemoryPlaceholder replaces {{memory}} in a canonical L1.
const CanonicalMemoryPlaceholder = "(Provided below in [member_profile].)"

// ProjectUpdateMaxLines caps a rendered [project_update] block, tags included.
const ProjectUpdateMaxLines = 20

const (
	memberProfileOpen  = "[member_profile]"
	memberProfileClose = "[/member_profile]"
	projectUpdateClose = "[/project_update]"

	updateMaxChanged   = 8
	updateNoteMaxRunes = 140
)

// IsProjectLayout reports whether layout is one of the anchored layouts.
func IsProjectLayout(layout string) bool {
	return layout == LayoutP2 || layout == LayoutP2Vault
}

// LayoutForScope returns the layout a thread anchored to a project of the
// given effective scope must use.
func LayoutForScope(scope project.Scope) string {
	if scope == project.ScopeIsolated {
		return LayoutP2Vault
	}
	return LayoutP2
}

// JoinPrefix joins a canonical L1 and a frozen L2 block into a system prompt.
func JoinPrefix(l1, l2 string) string {
	return l1 + "\n\n" + l2
}

// ExternalFolder is one folder bound to the project on this device.
type ExternalFolder struct {
	Label string
	Path  string
}

// MemberProfileOpts is the input of BuildMemberProfile.
type MemberProfileOpts struct {
	// Layout decides whether personal sections are rendered.
	Layout string
	// Handle and DisplayName identify the member; Role is their project role.
	Handle      string
	DisplayName string
	Role        string
	// ServerName is set when the agent runs on a team server.
	ServerName string
	// ProjectDir is the project's directory on this device.
	ProjectDir string
	// PrivateNotes is the member's private notes file for the project.
	PrivateNotes string
	// ExternalFolders are rendered in the order given.
	ExternalFolders []ExternalFolder
	// WorkDir is set for workbench threads only.
	WorkDir string
	// UserProfile is USER.md. It is never rendered in LayoutP2Vault.
	UserProfile string
	// PersonalAdditions is the member's own catalog (plugins, modules, user
	// skills, disabled built-in skills). It is never rendered in LayoutP2Vault.
	PersonalAdditions string
}

// BuildMemberProfile renders the [member_profile] block. The result has no
// trailing newline.
func BuildMemberProfile(opts MemberProfileOpts) string {
	var sb strings.Builder
	sb.WriteString(memberProfileOpen)
	sb.WriteByte('\n')

	handle := strings.TrimPrefix(oneLine(opts.Handle), "@")
	if handle == "" {
		handle = "me"
	}
	sb.WriteString("you are working with: @" + handle)
	if name := oneLine(opts.DisplayName); name != "" {
		sb.WriteString(" (" + name + ")")
	}
	if role := oneLine(opts.Role); role != "" {
		sb.WriteString(" | role in project: " + role)
	}
	sb.WriteByte('\n')
	if v := oneLine(opts.ServerName); v != "" {
		sb.WriteString("you run on the team server " + v + ", not on the member's computer\n")
	}

	if v := oneLine(opts.ProjectDir); v != "" {
		sb.WriteString("project_dir: " + v + "\n")
	}
	if v := oneLine(opts.PrivateNotes); v != "" {
		sb.WriteString("private_notes: " + v + "\n")
	}
	var folders []ExternalFolder
	for _, f := range opts.ExternalFolders {
		p := oneLine(f.Path)
		if p == "" {
			continue
		}
		label := oneLine(f.Label)
		if label == "" {
			label = filepath.Base(p)
		}
		folders = append(folders, ExternalFolder{Label: label, Path: p})
	}
	if len(folders) > 0 {
		sb.WriteString("external_folders:\n")
		for _, f := range folders {
			sb.WriteString("- " + f.Label + ": " + f.Path + "\n")
		}
	}
	if v := oneLine(opts.WorkDir); v != "" {
		sb.WriteString("workdir: " + v + "\n")
	}

	if opts.Layout != LayoutP2Vault {
		profile := strings.TrimSpace(opts.UserProfile)
		if profile == "" {
			profile = "(No saved user preferences yet.)"
		}
		sb.WriteString("\n## User profile (USER.md)\n")
		sb.WriteString(profile)
		sb.WriteByte('\n')
		if add := strings.TrimSpace(opts.PersonalAdditions); add != "" {
			sb.WriteString("\n## Personal additions\n")
			sb.WriteString(add)
			sb.WriteByte('\n')
		}
	}

	sb.WriteString(memberProfileClose)
	return sb.String()
}

// ContainsMemberProfile reports whether text carries a [member_profile] block.
func ContainsMemberProfile(text string) bool {
	return strings.Contains(text, memberProfileOpen+"\n") && strings.Contains(text, memberProfileClose)
}

// ChangedFile is one project file that changed after the frozen revision.
type ChangedFile struct {
	Path string // slash path relative to the project directory
	By   string // author handle, "" when unknown
	At   time.Time
}

// NoteLine is one project note written after the frozen revision.
type NoteLine struct {
	At     time.Time
	By     string
	Source string
	Text   string
}

// ProjectUpdateOpts is the input of BuildProjectUpdate.
type ProjectUpdateOpts struct {
	ProjectID string
	// SinceRev is the prefix revision the thread froze.
	SinceRev string
	Role     string
	// Since is when SinceRev was cut. Times on the same day print as 15:04,
	// others as 01-02 15:04, so the block does not depend on the current time.
	Since   time.Time
	Changed []ChangedFile
	// Notes are in file order, oldest first.
	Notes []NoteLine
}

// BuildProjectUpdate renders the [project_update] block for what changed in
// the project since the thread's frozen revision. It returns "" when nothing
// changed. The block is at most ProjectUpdateMaxLines lines: the newest notes
// are kept when there are more than fit.
func BuildProjectUpdate(opts ProjectUpdateOpts) string {
	if len(opts.Changed) == 0 && len(opts.Notes) == 0 {
		return ""
	}
	stamp := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		if opts.Since.IsZero() || sameDay(t, opts.Since) {
			return t.Format("15:04")
		}
		return t.Format("01-02 15:04")
	}

	lines := []string{`[project_update id="` + attr(opts.ProjectID) + `" since_rev="` + attr(opts.SinceRev) + `"]`}
	if role := oneLine(opts.Role); role != "" {
		lines = append(lines, "role: "+role)
	}
	if len(opts.Changed) > 0 {
		shown := opts.Changed
		more := 0
		if len(shown) > updateMaxChanged {
			more = len(shown) - updateMaxChanged
			shown = shown[:updateMaxChanged]
		}
		parts := make([]string, 0, len(shown)+1)
		for _, c := range shown {
			var meta []string
			if by := handleOf(c.By); by != "" {
				meta = append(meta, by)
			}
			if ts := stamp(c.At); ts != "" {
				meta = append(meta, ts)
			}
			item := oneLine(c.Path)
			if len(meta) > 0 {
				item += " (" + strings.Join(meta, ", ") + ")"
			}
			parts = append(parts, item)
		}
		if more > 0 {
			parts = append(parts, "+"+strconv.Itoa(more)+" more")
		}
		lines = append(lines, "changed: "+strings.Join(parts, ", "))
	}
	if len(opts.Notes) > 0 {
		// One line each for "new notes:" and the closing tag.
		room := ProjectUpdateMaxLines - len(lines) - 2
		if room > 0 {
			notes := opts.Notes
			if len(notes) > room {
				notes = notes[len(notes)-room:]
			}
			lines = append(lines, "new notes:")
			for _, n := range notes {
				var head []string
				if ts := stamp(n.At); ts != "" {
					head = append(head, ts)
				}
				if by := handleOf(n.By); by != "" {
					head = append(head, by)
				}
				line := "- " + strings.Join(head, " ")
				if src := oneLine(n.Source); src != "" {
					line += " · " + src
				}
				line += ": " + clip(oneLine(n.Text), updateNoteMaxRunes)
				lines = append(lines, line)
			}
		}
	}
	lines = append(lines, projectUpdateClose)
	return strings.Join(lines, "\n")
}

// CollectProjectUpdate reads the project in dir and returns what changed after
// the stored prefix revision rev was cut: files modified since then and notes
// appended since then. With an unknown revision it returns opts without
// changes, so BuildProjectUpdate renders nothing.
//
// author labels the file changes; a local project has one writer, so the
// caller passes the member's handle (or "" to omit it).
func CollectProjectUpdate(dir, projectID, rev, role, author string) ProjectUpdateOpts {
	opts := ProjectUpdateOpts{ProjectID: projectID, SinceRev: rev, Role: role}
	since, ok := project.PrefixRevisionTime(dir, rev)
	if !ok {
		return opts
	}
	opts.Since = since

	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p == dir {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			// _meta holds bookkeeping, wiki is compiled output, notes_archive is history.
			if strings.HasPrefix(name, ".") || name == "_meta" || name == "wiki" || name == "notes_archive" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp") {
			return nil
		}
		relOS, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if rel == "notes.md" || rel == "sources/_links.json" || rel == project.AutomationsFile {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil || !fi.ModTime().After(since) {
			return nil
		}
		opts.Changed = append(opts.Changed, ChangedFile{Path: rel, By: author, At: fi.ModTime()})
		return nil
	})
	// Newest first; the path breaks ties so the order is stable.
	sort.Slice(opts.Changed, func(i, j int) bool {
		a, b := opts.Changed[i], opts.Changed[j]
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		return a.Path < b.Path
	})

	// Notes carry minute timestamps, so compare against the minute of the cut.
	floor := since.Truncate(time.Minute)
	for _, n := range readNotes(filepath.Join(dir, "notes.md"), since.Location()) {
		if !n.At.Before(floor) {
			opts.Notes = append(opts.Notes, n)
		}
	}
	return opts
}

// readNotes parses notes.md entries of the form written by
// memory.Store.AppendProjectNote:
//
//	## 2006-01-02 15:04 · author · source
//	note text
func readNotes(path string, loc *time.Location) []NoteLine {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if loc == nil {
		loc = time.Local
	}
	var out []NoteLine
	var cur *NoteLine
	flush := func() {
		if cur != nil && strings.TrimSpace(cur.Text) != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "## ") {
			flush()
			parts := strings.Split(strings.TrimPrefix(line, "## "), " · ")
			at, perr := time.ParseInLocation("2006-01-02 15:04", strings.TrimSpace(parts[0]), loc)
			if perr != nil {
				continue
			}
			n := NoteLine{At: at}
			if len(parts) > 1 {
				n.By = strings.TrimSpace(parts[1])
			}
			if len(parts) > 2 {
				n.Source = strings.TrimSpace(strings.Join(parts[2:], " · "))
			}
			cur = &n
			continue
		}
		if cur != nil {
			if t := strings.TrimSpace(line); t != "" {
				if cur.Text != "" {
					cur.Text += " "
				}
				cur.Text += t
			}
		}
	}
	flush()
	return out
}

func sameDay(a, b time.Time) bool {
	b = b.In(a.Location())
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

// oneLine collapses all whitespace runs, newlines included, to single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// attr makes a value safe inside a double-quoted tag attribute.
func attr(s string) string {
	return strings.NewReplacer(`"`, "'", "]", ")", "[", "(").Replace(oneLine(s))
}

func handleOf(s string) string {
	s = strings.TrimPrefix(oneLine(s), "@")
	if s == "" {
		return ""
	}
	return "@" + s
}

func clip(s string, maxRunes int) string {
	rs := []rune(s)
	if maxRunes <= 0 || len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes-1]) + "…"
}
