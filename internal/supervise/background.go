package supervise

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/00mkp/switcch/internal/hooks"
)

// Background work across a restart (keepBackgroundWork). Claude doesn't kill
// its background commands when switcch stops it, and their output keeps going
// to Claude's task file (<claude tmp>/…/tasks/<id>.output) — but the resumed
// Claude reports them as stopped and never hears that they finished. So
// switcch follows them across the restart:
//
//   - A background command is a shell child of Claude whose output (fd 1) is a
//     task file — exact, and it gives the task id and file. Hooks and the
//     status line write elsewhere and are never mistaken for one.
//   - Every Claude switcch (re)starts gets a note (SessionStart hook): which
//     commands are still running, which finished meanwhile.
//   - A command that finishes while Claude runs is told with the user's next
//     message (UserPromptSubmit hook) — no restart. Only a chat left idle past
//     idleMove is restarted to tell it, and never while it's holding, waiting
//     for a reset or about to move (those restarts carry the note anyway).
//   - Notes name the task and its output file; command output itself is never
//     pasted into the conversation.

// bgCheckEvery: how often followed commands are checked for having finished.
var bgCheckEvery = 5 * time.Second

// bgTask is one background command switcch is following.
type bgTask struct {
	ID      string `json:"id,omitempty"`      // Claude's task id
	Command string `json:"command,omitempty"` // what it runs (display only)
	Output  string `json:"output,omitempty"`  // its task output file
	PID     int    `json:"pid"`
	Start   string `json:"start,omitempty"` // the process's start time (pid reuse guard)
}

// Seams.
var (
	// taskFileOf is the file a process writes its output (fd 1) to.
	taskFileOf = func(pid int) string {
		out, _ := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "1", "-Fn").Output()
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, "n") {
				return l[1:]
			}
		}
		return ""
	}
	// procStart is a process's start time ("" if gone).
	procStart = func(pid int) string {
		out, _ := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
		return strings.TrimSpace(string(out))
	}
	// pidAlive: the process still exists.
	pidAlive = func(pid int) bool {
		err := syscall.Kill(pid, 0)
		return err == nil || errors.Is(err, syscall.EPERM)
	}
)

// alive: the same process is still running (not a reused pid).
func (t bgTask) alive() bool {
	return pidAlive(t.PID) && (t.Start == "" || procStart(t.PID) == t.Start)
}

// collectBackground lists the running Claude's background commands.
func (c *chat) collectBackground() []bgTask {
	var out []bgTask
	var cmds map[string]string
	for _, p := range childrenOf(c.pid) {
		if !shells[filepath.Base(procComm(p))] {
			continue
		}
		file, ok := taskOutputPath(taskFileOf(p))
		if !ok {
			continue // not writing to a task file: a hook, the status line, …
		}
		if cmds == nil {
			cmds = bgCommands(c.sid)
		}
		id := strings.TrimSuffix(filepath.Base(file), ".output")
		out = append(out, bgTask{ID: id, Command: cmds[id], Output: file, PID: p, Start: procStart(p)})
	}
	return out
}

// trackBackground (before Claude stops) adds the running Claude's background
// commands to the ones switcch follows, moving finished ones to bgDone.
func (c *chat) trackBackground() {
	seen := map[int]bool{}
	var keep []bgTask
	for _, t := range append(c.bgTasks, c.collectBackground()...) {
		if seen[t.PID] {
			continue
		}
		seen[t.PID] = true
		if t.alive() {
			keep = append(keep, t)
		} else if t.ID != "" && !c.bgDoneHas(t.ID) {
			c.bgDone = append(c.bgDone, t)
		}
	}
	c.bgTasks = keep
}

func (c *chat) bgDoneHas(id string) bool {
	for _, t := range c.bgDone {
		if t.ID == id {
			return true
		}
	}
	return false
}

// writeBgNote leaves the note the next Claude's SessionStart hook delivers:
// what's still running and what finished meanwhile. The finished ones are
// then told (cleared here, and from the next-message note).
func (c *chat) writeBgNote() {
	p := filepath.Join(c.sigDir, hooks.BgNoteFile)
	if len(c.bgTasks) == 0 && len(c.bgDone) == 0 {
		_ = os.Remove(p)
		return
	}
	var b strings.Builder
	b.WriteString("[switcch] switcch restarted this chat (to change accounts or deliver a message). Background commands from before:\n")
	for _, t := range c.bgTasks {
		b.WriteString("- still running (any notice that it stopped or didn't finish is wrong): " + describeBg(t) + "\n")
	}
	for _, t := range c.bgDone {
		b.WriteString("- finished since: " + describeBg(t) + " — read its output file to see how it went\n")
	}
	if len(c.bgTasks) > 0 {
		b.WriteString("Don't start the running ones again; follow them through their output files. switcch will say when each one finishes.")
	}
	_ = os.WriteFile(p, []byte(b.String()), 0o600)
	c.bgDone = nil
	_ = os.Remove(filepath.Join(c.sigDir, hooks.BgDoneFile))
	c.bgDoneNoted = false
}

func describeBg(t bgTask) string {
	s := "task " + clean(t.ID, 40)
	if t.Command != "" {
		s += ": `" + clean(t.Command, 200) + "`"
	}
	s += fmt.Sprintf(" (pid %d)", t.PID)
	if t.Output != "" {
		s += ", output in " + clean(t.Output, 300)
	}
	return s
}

// clean keeps text printable and short (it goes into an argv and a note).
func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}

// checkBackground (every few seconds): notices followed commands that have
// finished. They're told with the user's next message (a note the prompt hook
// adds) or with the next restart; a chat left idle past idleMove is restarted
// to tell it — unless it's holding, waiting for a reset or about to move.
func (c *chat) checkBackground(turn bool, now time.Time) *move {
	if len(c.bgTasks) == 0 && len(c.bgDone) == 0 {
		return nil
	}
	if time.Since(c.lastBgCheck) >= bgCheckEvery {
		c.lastBgCheck = time.Now()
		var still []bgTask
		for _, t := range c.bgTasks {
			if t.alive() {
				still = append(still, t)
			} else if !c.bgDoneHas(t.ID) {
				c.bgDone = append(c.bgDone, t)
			}
		}
		c.bgTasks = still
	}
	if len(c.bgDone) == 0 {
		return nil
	}
	notePath := filepath.Join(c.sigDir, hooks.BgDoneFile)
	if c.bgDoneNoted && !exists(notePath) {
		c.bgDone, c.bgDoneNoted = nil, false // the prompt hook told it
		return nil
	}
	text := c.bgDoneText()
	_ = os.WriteFile(notePath, []byte(text), 0o600)
	c.bgDoneNoted = true
	wait := time.Duration(max(c.o.Config.IdleMove, 2)) * time.Minute
	if turn || c.holding || !c.waitUntil.IsZero() || c.armedTo != nil || c.sid == "" || now.Sub(c.idle) < wait {
		return nil // told with the next message, or the next restart
	}
	return &move{to: c.active, limit: 100, prompt: text, hasPrompt: true, bgNotice: true}
}

func (c *chat) bgDoneText() string {
	var b strings.Builder
	for _, t := range c.bgDone {
		b.WriteString("[switcch] Background " + describeBg(t) + " finished. It kept running across a restart, so Claude didn't get its usual notice; read its output file to see how it went.\n")
	}
	return strings.TrimSpace(b.String())
}

// bgCommands maps the conversation's Bash task ids to their commands (display
// only). Only the results of Bash calls switcch saw count — text elsewhere (a
// fetched page) imitating Claude's lines is ignored.
func bgCommands(sid string) map[string]string {
	out := map[string]string{}
	if sid == "" {
		return out
	}
	paths, _ := filepath.Glob(filepath.Join(claudeProjects(), "*", sid+".jsonl"))
	if len(paths) == 0 {
		return out
	}
	f, err := os.Open(paths[0])
	if err != nil {
		return out
	}
	defer f.Close()
	cmds := map[string]string{} // Bash tool_use id → command
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && strings.Contains(string(line), "Bash") || strings.Contains(string(line), "tool_result") {
			scanBashLine(line, cmds, out)
		}
		if err != nil {
			break
		}
	}
	return out
}

// taskID finds Claude's task id in a Bash result: started in the background,
// or moved there after its timeout.
var taskID = regexp.MustCompile(`\A(?:Command running in background with ID: |Command did not complete within [^\n]*? and was moved to the background \(ID: )([A-Za-z0-9_-]+)`)

func scanBashLine(line []byte, cmds, out map[string]string) {
	var e struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"tool_use_id"`
		Input     json.RawMessage `json:"input"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			if b.Name != "Bash" {
				continue
			}
			var in struct {
				Command string `json:"command"`
			}
			if json.Unmarshal(b.Input, &in) == nil {
				cmds[b.ID] = in.Command
			}
		case "tool_result":
			cmd, ok := cmds[b.ToolUseID]
			if !ok {
				continue
			}
			var s string
			if json.Unmarshal(b.Content, &s) != nil {
				var parts []struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(b.Content, &parts)
				for _, p := range parts {
					s += p.Text
				}
			}
			if m := taskID.FindStringSubmatch(s); m != nil {
				out[m[1]] = cmd
			}
		}
	}
}

// claudeTasksRoot is Claude's temp folder for this user, where task output
// files live (…/claude-<uid>/<project>/<session>/tasks/<id>.output).
var claudeTasksRoot = func() string {
	base := "/tmp"
	if d := os.Getenv("CLAUDE_CODE_TMPDIR"); d != "" {
		base = d
	}
	return filepath.Join(base, fmt.Sprintf("claude-%d", os.Getuid()))
}

// taskOutputPath: p is a task output file in Claude's own temp folder
// (checked after resolving links).
func taskOutputPath(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	root, err := filepath.EvalSymlinks(claudeTasksRoot())
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	if filepath.Base(filepath.Dir(real)) != "tasks" || filepath.Ext(real) != ".output" {
		return "", false
	}
	return real, true
}
