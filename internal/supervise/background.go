package supervise

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// Background work across a move (keepBackgroundWork). Claude doesn't kill its
// background commands when switcch stops it, and their output keeps going to
// the file Claude named — but the resumed Claude reports them as stopped and
// never hears that they finished. So switcch tracks them across the restart:
// it tells the new Claude they're still running (a SessionStart note), and
// tells the chat when each one finishes.

// bgCheckEvery: how often followed commands are checked for having finished.
var bgCheckEvery = 5 * time.Second

// bgTask is one background command switcch is following.
type bgTask struct {
	ID      string `json:"id,omitempty"`      // Claude's task id ("" if unknown)
	Command string `json:"command,omitempty"` // what it runs
	Output  string `json:"output,omitempty"`  // the file its output goes to
	PID     int    `json:"pid"`
}

// Seams.
var (
	// procArgs is a process's command line.
	procArgs = func(pid int) string {
		out, _ := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
		return strings.TrimSpace(string(out))
	}
	// pidAlive: the process still exists.
	pidAlive = func(pid int) bool {
		err := syscall.Kill(pid, 0)
		return err == nil || errors.Is(err, syscall.EPERM)
	}
)

var (
	// Claude's own result for a background Bash call, from its start.
	bgStarted = regexp.MustCompile(`\ACommand running in background with ID: ([A-Za-z0-9_-]+)\. Output is being written to: (\S+)`)
	bgEnded   = regexp.MustCompile(`<task-id>([^<]+)</task-id>[\s\S]*?<status>(completed|failed|killed)</status>`)
)

// bgFromTranscript lists the background commands the conversation started and
// hasn't seen finish (by Claude's own notifications).
func bgFromTranscript(sid string) []bgTask {
	if sid == "" {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(claudeProjects(), "*", sid+".jsonl"))
	if len(paths) == 0 {
		return nil
	}
	f, err := os.Open(paths[0])
	if err != nil {
		return nil
	}
	defer f.Close()
	cmds := map[string]string{} // tool_use id → command
	var tasks []bgTask
	ended := map[string]bool{}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			scanBgLine(line, cmds, &tasks, ended)
		}
		if err != nil {
			break
		}
	}
	var open []bgTask
	for _, t := range tasks {
		if !ended[t.ID] {
			open = append(open, t)
		}
	}
	return open
}

func scanBgLine(line []byte, cmds map[string]string, tasks *[]bgTask, ended map[string]bool) {
	if !strings.Contains(string(line), "background") && !strings.Contains(string(line), "task-id") {
		return
	}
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
		Text      string          `json:"text"`
	}
	text := func(raw json.RawMessage) string {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		var parts []struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &parts)
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String()
	}
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		// A plain-text message (e.g. a task notification).
		for _, m := range bgEnded.FindAllStringSubmatch(text(e.Message.Content), -1) {
			ended[m[1]] = true
		}
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			var in struct {
				Command    string `json:"command"`
				Background bool   `json:"run_in_background"`
			}
			if json.Unmarshal(b.Input, &in) == nil && in.Background {
				cmds[b.ID] = in.Command
			}
		case "tool_result":
			// Only the result of a background Bash call switcch saw start: text
			// elsewhere (a fetched page, a file) imitating that line is ignored.
			cmd, isBg := cmds[b.ToolUseID]
			if !isBg {
				continue
			}
			if m := bgStarted.FindStringSubmatch(text(b.Content)); m != nil {
				*tasks = append(*tasks, bgTask{ID: m[1], Output: m[2], Command: cmd})
			}
		case "text":
			for _, m := range bgEnded.FindAllStringSubmatch(b.Text, -1) {
				ended[m[1]] = true
			}
		}
	}
}

// collectBackground lists the background commands of the running Claude:
// shells it started (Bash run_in_background, monitors), matched to the tasks
// in its transcript.
func (c *chat) collectBackground() []bgTask {
	if c.baseline == nil {
		return nil
	}
	var pids []int
	for _, p := range childrenOf(c.pid) {
		if !c.baseline[p] && shells[filepath.Base(procComm(p))] {
			pids = append(pids, p)
		}
	}
	if len(pids) == 0 {
		return nil
	}
	tasks := bgFromTranscript(c.sid)
	used := make([]bool, len(tasks))
	var out []bgTask
	for _, p := range pids {
		args := procArgs(p)
		t := bgTask{PID: p}
		for i, k := range tasks {
			if !used[i] && k.Command != "" && strings.Contains(args, k.Command) {
				t, used[i] = k, true
				t.PID = p
				break
			}
		}
		out = append(out, t) // unmatched: followed by pid only (no output file)
	}
	return out
}

// trackBackground (before Claude is stopped) adds the running Claude's
// background commands to the ones switcch follows, dropping finished ones.
func (c *chat) trackBackground() {
	seen := map[int]bool{}
	var keep []bgTask
	for _, t := range append(c.bgTasks, c.collectBackground()...) {
		if !seen[t.PID] && pidAlive(t.PID) {
			seen[t.PID] = true
			keep = append(keep, t)
		}
	}
	c.bgTasks = keep
}

// writeBgNote leaves the note the next Claude's SessionStart hook delivers.
func (c *chat) writeBgNote() {
	p := filepath.Join(c.sigDir, hooks.BgNoteFile)
	if len(c.bgTasks) == 0 {
		_ = os.Remove(p)
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[switcch] This chat was restarted on %s (an account move). These background commands from before are still running — any notice that they stopped or didn't finish is wrong, the processes are alive:\n", name(c.active))
	for _, t := range c.bgTasks {
		b.WriteString("- " + describeBg(t) + "\n")
	}
	b.WriteString("Follow them through their output files; don't start them again. switcch will post a message when each one finishes.")
	_ = os.WriteFile(p, []byte(b.String()), 0o600)
}

func describeBg(t bgTask) string {
	s := "a background command"
	if t.Command != "" {
		s = "`" + t.Command + "`"
	}
	if t.ID != "" {
		s = "task " + t.ID + ": " + s
	}
	s += fmt.Sprintf(" (pid %d)", t.PID)
	if t.Output != "" {
		s += ", output in " + t.Output
	}
	return s
}

// checkBackground (every few seconds) notices followed commands that have
// finished and, once no turn is running, tells the chat.
func (c *chat) checkBackground(turn bool) *move {
	if len(c.bgTasks) == 0 && len(c.bgDone) == 0 {
		return nil
	}
	if time.Since(c.lastBgCheck) >= bgCheckEvery || len(c.bgDone) > 0 {
		c.lastBgCheck = time.Now()
		var still []bgTask
		for _, t := range c.bgTasks {
			if pidAlive(t.PID) {
				still = append(still, t)
			} else {
				c.bgDone = append(c.bgDone, t)
			}
		}
		c.bgTasks = still
	}
	if len(c.bgDone) == 0 || turn || c.sid == "" {
		return nil
	}
	var b strings.Builder
	for _, t := range c.bgDone {
		fmt.Fprintf(&b, "[switcch] Background %s finished (it kept running across the account move; switcch can't see its exit status).", describeBg(t))
		if tail := fileTail(t.Output, 15); tail != "" {
			fmt.Fprintf(&b, " Last lines of its output:\n```\n%s\n```", tail)
		}
		b.WriteString("\n")
	}
	c.bgDone = nil
	return &move{to: c.active, limit: 100, prompt: strings.TrimSpace(b.String()), hasPrompt: true}
}

// claudeTasksRoot is Claude's temp folder for this user, where background
// task output files live (…/claude-<uid>/<project>/<session>/tasks/<id>.output).
var claudeTasksRoot = func() string {
	base := "/tmp"
	if d := os.Getenv("CLAUDE_CODE_TMPDIR"); d != "" {
		base = d
	}
	return filepath.Join(base, fmt.Sprintf("claude-%d", os.Getuid()))
}

// taskOutputPath: p is a background task output file in Claude's own temp
// folder (checked after resolving links) — the only files switcch reads.
func taskOutputPath(p string) (string, bool) {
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

// fileTail is the last n lines of a task output file (at most ~4 KB of it).
func fileTail(p string, n int) string {
	p, ok := taskOutputPath(p)
	if !ok {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > 4096 {
		_, _ = f.Seek(-4096, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
