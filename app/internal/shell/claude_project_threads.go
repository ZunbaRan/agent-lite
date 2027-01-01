package shell

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"agentlite/internal/mcpserver"
	"agentlite/internal/project"
	"agentlite/internal/worktree"
)

// Rules for where a Project Thread runs, and what it is told.

// resolveProjectThreadTarget decides where a new thread runs. An explicit
// choice is honoured or refused, never quietly replaced: a caller that asked
// for the server must not find its work running on this Mac.
func (s *Shell) resolveProjectThreadTarget(projID string, cfg ClaudeProjectConfig, req mcpserver.ProjectThreadSpawnRequest) (string, error) {
	want := strings.ToLower(strings.TrimSpace(req.Target))
	switch want {
	case ProjTargetCloud, ProjTargetLocal:
	case "", ProjTargetAuto:
		want = ProjTargetAuto
	default:
		return "", fmt.Errorf("unknown target %q (use auto, cloud or local)", req.Target)
	}

	if s.isPrimaryServerTeamProject(projID) {
		switch want {
		case ProjTargetLocal:
			return ProjTargetLocal, nil
		case ProjTargetCloud:
			if strings.TrimSpace(req.WorkDir) != "" {
				return "", errors.New("work_dir names a folder on this Mac; use target \"local\" or omit work_dir for \"cloud\"")
			}
			if !s.teamConnected() {
				return "", errors.New("the team server is not connected; connect to the server or use target \"local\"")
			}
			return ProjTargetCloud, nil
		default: // ProjTargetAuto
			if cfg.DefaultTarget == ProjTargetLocal || strings.TrimSpace(req.WorkDir) != "" {
				return ProjTargetLocal, nil
			}
			if strings.TrimSpace(cfg.ActiveLocalFolder) != "" && cfg.DefaultTarget != ProjTargetCloud {
				return ProjTargetLocal, nil
			}
			if !s.teamConnected() {
				return "", errors.New("the team server is not connected; connect to the server or choose target \"local\"")
			}
			return ProjTargetCloud, nil
		}
	}
	if project.TeamProjectID(projID) {
		if want == ProjTargetCloud {
			return "", errors.New("this LAN-shared project is hosted on a peer Mac, not on the cloud server; use target \"local\"")
		}
		return ProjTargetLocal, nil
	}

	isolated := veScopeOf(s, projID) == "isolated"
	connected := s.connectedDevice() != nil
	switch {
	case want == ProjTargetCloud && isolated:
		return "", errors.New("this project is isolated to this Mac: its threads cannot run in the cloud")
	case want == ProjTargetCloud && !connected:
		return "", errors.New("no server is connected, so the thread cannot run in the cloud; connect one, or use target \"local\"")
	case want == ProjTargetCloud && strings.TrimSpace(req.WorkDir) != "":
		return "", errors.New("work_dir names a folder on this Mac; use target \"local\" or omit work_dir for \"cloud\"")
	case want != ProjTargetAuto:
		return want, nil
	case isolated || !connected || cfg.DefaultTarget == ProjTargetLocal:
		return ProjTargetLocal, nil
	case cfg.DefaultTarget == ProjTargetCloud:
		return ProjTargetCloud, nil
	case strings.TrimSpace(req.WorkDir) != "" || strings.TrimSpace(cfg.ActiveLocalFolder) != "":
		return ProjTargetLocal, nil
	}
	return ProjTargetCloud, nil
}

// ---------- One checkout per local thread ----------

// projectWorktreeMax is how many managed worktrees may exist at once.
const projectWorktreeMax = 20

// gitCheckoutOf returns the root of the Git checkout dir is in, or "".
func gitCheckoutOf(dir string) string {
	if dir = strings.TrimSpace(dir); dir == "" || !dirExists(dir) {
		return ""
	}
	top, err := gitIn(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	return top
}

// isolateThreadWorkDir gives a new local thread its own Git worktree when
// another active thread of the project already works in the same checkout.
// The returned Info is empty when workDir can be used as it is. release must
// be called once the thread is recorded in the project's configuration; until
// then its checkout counts as taken.
func (s *Shell) isolateThreadWorkDir(projID, childID, workDir string) (tree worktree.Info, release func(), err error) {
	release = func() {}
	root := ""
	if s.mem != nil {
		root = strings.TrimSpace(s.mem.Root())
	}
	if root != "" {
		// The project's own folder is shared by design, also when the user
		// keeps the whole workspace in Git.
		if rel, rerr := filepath.Rel(root, workDir); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return tree, release, nil
		}
	}
	top := gitCheckoutOf(workDir)
	if top == "" {
		return tree, release, nil
	}

	st := cpStore(s)
	st.spawnMu.Lock()
	busy := false
	for _, taken := range st.spawning {
		busy = busy || taken == top
	}
	if !busy {
		for _, th := range s.GetClaudeProjectConfig(projID).Threads {
			if th.Target != ProjTargetCloud && (th.Status == ProjThreadWorking || th.Status == ProjThreadWaiting) && gitCheckoutOf(th.WorkDir) == top {
				busy = true
				break
			}
		}
	}
	if !busy {
		st.spawning[childID] = top
	}
	st.spawnMu.Unlock()
	if !busy {
		return tree, func() {
			st.spawnMu.Lock()
			delete(st.spawning, childID)
			st.spawnMu.Unlock()
		}, nil
	}

	// The shell's own worktree folder comes first: deleting a session removes
	// its worktree from there.
	base := s.sessionWorktreeBaseDir()
	if base == "" && root != "" {
		base = filepath.Join(root, "_worktrees")
	}
	tree, err = worktree.NewManager(base, projectWorktreeMax).Create(workDir, childID, "", false)
	if err != nil {
		return worktree.Info{}, release, fmt.Errorf("another thread of this project is working in %s, and a separate worktree could not be created: %w", top, err)
	}
	return tree, release, nil
}

// ---------- MEMORY.md in the prompt ----------

// autoMemoryBudget is how many characters of MEMORY.md a turn carries.
const autoMemoryBudget = 2000

const autoMemoryOmitted = "…（较早的记录已省略，完整内容见 MEMORY.md）"

var memoryStampRE = regexp.MustCompile(`\[(\d{4}-\d{2}-\d{2} \d{2}:\d{2})\]`)

// budgetAutoMemory shortens MEMORY.md to max runes. It keeps the heading and
// the [PIN] entries, then the newest entries, then older text while there is
// room, all in the order of the file. A local file has its newest entry last;
// one rendered by the server has it first: the time stamps tell.
func budgetAutoMemory(text string, max int) string {
	text = strings.TrimSpace(text)
	if len([]rune(text)) <= max {
		return text
	}
	type block struct {
		text          string
		bullet, pin   bool
		stamp         string
		keep, heading bool
	}
	var blocks []block
	for _, line := range strings.Split(text, "\n") {
		bullet := strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ")
		n := len(blocks)
		switch {
		case strings.TrimSpace(line) == "":
			continue
		case bullet, n == 0, strings.HasPrefix(line, "#"), blocks[n-1].heading,
			blocks[n-1].bullet && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t"):
			b := block{text: line, bullet: bullet, pin: strings.Contains(line, "[PIN]"), heading: strings.HasPrefix(line, "#")}
			if m := memoryStampRE.FindStringSubmatch(line); bullet && m != nil {
				b.stamp = m[1]
			}
			blocks = append(blocks, b)
		default:
			blocks[n-1].text += "\n" + line
		}
	}

	first, last := "", ""
	for _, b := range blocks {
		if b.stamp != "" && !b.pin {
			if first == "" {
				first = b.stamp
			}
			last = b.stamp
		}
	}
	newestFirst := first > last
	var order []int
	add := func(want func(block) bool, reverse bool) {
		var idx []int
		for i, b := range blocks {
			if want(b) {
				idx = append(idx, i)
			}
		}
		if reverse {
			slices.Reverse(idx)
		}
		slices.SortStableFunc(idx, func(a, b int) int { return strings.Compare(blocks[b].stamp, blocks[a].stamp) })
		order = append(order, idx...)
	}
	isHead := func(b block) bool { return b.heading && b.text == blocks[0].text }
	entry := func(b block) bool { return b.bullet && !b.pin }
	add(isHead, false)
	add(func(b block) bool { return b.pin }, !newestFirst)
	add(func(b block) bool { return entry(b) && b.stamp != "" }, !newestFirst)
	add(func(b block) bool { return entry(b) && b.stamp == "" }, !newestFirst)
	add(func(b block) bool { return !b.bullet && !b.pin && !isHead(b) }, false)

	left := max - len([]rune(autoMemoryOmitted)) - 1
	for _, i := range order {
		size, room := len([]rune(blocks[i].text))+1, left
		if blocks[i].pin {
			room -= max / 5 // pins never push out the newest entry
		}
		if size > room {
			// What comes next is less important, so a long block is cut
			// rather than skipped, unless only a scrap of it would fit.
			if room >= 80 {
				blocks[i].text = string([]rune(blocks[i].text)[:room-2]) + "…"
				blocks[i].keep = true
				left -= room
			}
			if blocks[i].pin {
				continue
			}
			break
		}
		left -= size
		blocks[i].keep = true
	}
	var out []string
	for _, b := range blocks {
		if b.keep {
			out = append(out, b.text)
		}
	}
	return strings.Join(append(out, autoMemoryOmitted), "\n")
}

// appendTeamMemory records a note in the memory log of a Team Project.
func (s *Shell) appendTeamMemory(ctx context.Context, projID, threadID, note string) error {
	if note = strings.TrimSpace(note); note == "" {
		return nil
	}
	if !s.GetClaudeProjectConfig(projID).AutoMemory {
		return fmt.Errorf("auto-memory is disabled for project %q", projID)
	}
	t := s.teamProjects()
	if t == nil {
		return project.ErrOffline
	}
	in := project.MemoryEntryInput{Text: note, ThreadID: threadID}
	if rest, ok := strings.CutPrefix(note, "[PIN]"); ok && strings.TrimSpace(rest) != "" {
		in.Text, in.Pinned = strings.TrimSpace(rest), true
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := t.AppendMemory(ctx, projID, in)
	return err
}

// ---------- Views ----------

type threadTargetOption struct{ id, lbl string }

// newThreadTargets lists where a thread of the project can run, and which of
// them applies given the user's choice.
func (s *Shell) newThreadTargets(projID, choice string) (opts []threadTargetOption, picked string) {
	if project.TeamProjectID(projID) && !s.isPrimaryServerTeamProject(projID) {
		return []threadTargetOption{{ProjTargetLocal, s.tr("💻 本机运行（局域网共享项目）", "💻 This Mac (LAN shared project)")}}, ProjTargetLocal
	}
	local := threadTargetOption{ProjTargetLocal, s.tr("💻 此 Mac", "💻 This Mac")}
	if veScopeOf(s, projID) == "isolated" {
		return []threadTargetOption{local}, ProjTargetLocal
	}
	if choice == "" {
		choice = ProjTargetAuto
	}
	return []threadTargetOption{
		{ProjTargetAuto, s.tr("自动", "Auto")},
		{ProjTargetCloud, s.tr("☁️ 云端环境", "☁️ Cloud")},
		local,
	}, choice
}

// sendToThreadFromUI sends a reply typed or clicked in the cockpit.
func (s *Shell) sendToThreadFromUI(projID, sessionID, text string) {
	s.sendMediaToThreadFromUI(projID, sessionID, text, promptMedia{})
}

// sendMediaToThreadFromUI reports whether the reply was taken; if not, it told
// the user why.
func (s *Shell) sendMediaToThreadFromUI(projID, sessionID, text string, media promptMedia) bool {
	isCloud := s.isCloudSession(s.sessionByID(sessionID))
	if ok, msg := s.checkCloudSendAllowed(isCloud); !ok {
		s.viewsSetNotice(msg)
		s.consoleToast(s.tr("云端服务器不可达，当前无法发送对话", "Cloud server unreachable — cannot send message"))
		s.invalidate()
		return false
	}
	if _, err := s.sendProjectThreadMessage(mcpserver.ProjectThreadSendRequest{
		ProjectID: projID, SessionID: sessionID, Prompt: text,
	}, media); err != nil {
		s.viewsSetNotice(err.Error())
		return false
	}
	return true
}
