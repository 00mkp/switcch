//go:build darwin

// Package supervise runs Claude Code as a child of switcch so a chat can be moved
// to another account mid-conversation: on a limit (or an intercepted prompt) it
// stops Claude and relaunches `claude --resume <session>` under the next
// account's profile. Transcripts are shared across profiles, so the same
// conversation continues.
package supervise

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/credsync"
	"github.com/00mkp/switcch/internal/event"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/launch"
	"github.com/00mkp/switcch/internal/profile"
	"github.com/00mkp/switcch/internal/session"
	"github.com/00mkp/switcch/internal/usage"
)

// Options configures one supervised session.
type Options struct {
	Pool       []account.Account // pool[0] is the starting account
	Config     config.Config
	ClaudeArgs []string
	RuntimeDir string // parent of the per-session signal dir ("" = default)
	// Reload returns current settings and pool when either changed since the
	// last call (changed=false: nothing to do). Nil: settings are fixed.
	Reload func() (cfg config.Config, pool []account.Account, changed bool, err error)
	// Exe is the installed switcch (hot upgrade: a new binary there takes over
	// running chats; "" = off). Adopt is the state a previous switcch handed
	// over (exec'd into this one); Version is this switcch's version.
	Exe, Adopt, Version string
}

// ExitError carries Claude's exit status when it ended on its own, non-zero.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("claude exited with status %d", e.Code) }

// Test seams.
var (
	prepare = launch.Prepare
	share   = launch.Share
	usageOf = func(a account.Account) (usage.Usage, error) {
		var maxAge time.Duration // the cache's own age (minutes)…
		if v, ok := hotSlots.Load(a.Slot); ok && v.(bool) {
			maxAge = fastPoll // …or seconds when the account is near its line
		}
		u, _, err := usage.CachedMaxAge(context.Background(), a, maxAge)
		return u, err
	}
	captureBack             = func(a account.Account) { _, _ = credsync.Current(a) }
	command                 = exec.Command
	claudePath              = func() (string, error) { return exec.LookPath("claude") }
	claudeHelp              = runHelp
	childrenOf              = pgrepChildren
	recordSession           = session.Record
	emitEvent               = event.Emit
	pollInterval            = 100 * time.Millisecond
	killGrace               = 5 * time.Second
	stderr        io.Writer = os.Stderr

	usagePollInterval = 60 * time.Second                                     // proactive: how often the active account's usage is checked
	notify            = func(title, msg string) { send(title, msg, "", "") } // replies to what the user did in a chat
	clock             = time.Now                                             // idle-time measurement
	// markerRoot is where cross-chat "account hit a hard limit" markers live
	// (shared by every switcch session on this machine).
	markerRoot = func(root string) string { return root }
	limitedTTL = 30 * time.Minute
	resetGrace = 30 * time.Second // wait-for-reset resumes this long after the reset
	// earlyExit: a relaunched Claude that dies this soon gets its carried
	// message printed, so it is never silently lost.
	earlyExit = 15 * time.Second
)

func runHelp(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--help").Output()
	return string(out), err
}

func pgrepChildren(pid int) []int {
	out, _ := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output() // exit 1 = none
	var kids []int
	for _, f := range strings.Fields(string(out)) {
		if n, err := strconv.Atoi(f); err == nil {
			kids = append(kids, n)
		}
	}
	return kids
}

// limitedMarker is touched when a chat on a hits a hard limit, so other chats
// on a arm themselves without waiting for their own usage poll, and no chat
// moves back onto a for a while.
func limitedMarker(root string, a account.Account) string {
	return filepath.Join(root, fmt.Sprintf("limited-%d", a.Slot))
}

func markLimited(root string, a account.Account) {
	_ = os.WriteFile(limitedMarker(root, a), nil, 0o600)
	now := clock() // same clock as usage reset times, which markers are compared with
	_ = os.Chtimes(limitedMarker(root, a), now, now)
}

func limitedRecently(root string, a account.Account) bool {
	fi, err := os.Stat(limitedMarker(root, a))
	return err == nil && time.Since(fi.ModTime()) < limitedTTL
}

// lastReset is the most recent window reset of a that has already happened
// (zero when unknown): a window resetting at R started at R minus its length.
func lastReset(a account.Account) time.Time {
	u, err := usageOf(a)
	if err != nil {
		return time.Time{}
	}
	var last time.Time
	for _, w := range []struct {
		w   usage.Window
		len time.Duration
	}{{u.FiveHour, 5 * time.Hour}, {u.SevenDay, 7 * 24 * time.Hour}} {
		if !w.w.HasReset {
			continue
		}
		if prev := w.w.ResetsAt.Add(-w.len); !prev.After(clock()) && prev.After(last) {
			last = prev
		}
	}
	return last
}

// limitedFresh: a hit a hard limit recently AND after its last reset — a
// marker from before a reset says nothing about the new window.
func (c *chat) limitedFresh(a account.Account) bool {
	fi, err := os.Stat(limitedMarker(c.mroot, a))
	if err != nil || clock().Sub(fi.ModTime()) >= limitedTTL {
		return false
	}
	return fi.ModTime().After(lastReset(a))
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func name(a account.Account) string {
	if a.Alias != "" {
		return a.Alias
	}
	return a.Email
}

func peak(u usage.Usage) float64 {
	return max(u.FiveHour.Utilization, u.SevenDay.Utilization)
}

// peakNow is peak without windows whose reset has already passed (a reading
// from before the reset, served while it can't be refreshed).
func peakNow(u usage.Usage, now time.Time) float64 {
	p := 0.0
	for _, w := range []usage.Window{u.FiveHour, u.SevenDay} {
		if !(w.HasReset && !w.ResetsAt.After(now)) {
			p = max(p, w.Utilization)
		}
	}
	return p
}

// next returns the first pool account other than active that isn't skipped and
// whose usage is below limit (unknown usage counts as available), or nil.
// Requiring targets to be under the same line that triggered the switch, and
// skipping accounts that recently hit a hard limit, prevents ping-ponging.
func next(pool []account.Account, active account.Account, usageOf func(account.Account) (usage.Usage, error), limit float64, skip func(account.Account) bool) *account.Account {
	return nextCap(pool, active, usageOf, func(a account.Account) float64 {
		if a.Limit > 0 && a.Limit < limit {
			return a.Limit // the target's own line (e.g. a reserve) also applies
		}
		return limit
	}, skip)
}

// nextCap is next with a per-target cap: a target qualifies while under it.
func nextCap(pool []account.Account, active account.Account, usageOf func(account.Account) (usage.Usage, error), capFor func(account.Account) float64, skip func(account.Account) bool) *account.Account {
	for i := range pool {
		a := pool[i]
		if a.Slot == active.Slot || skip(a) {
			continue
		}
		if u, err := usageOf(a); err == nil && peakNow(u, clock()) >= capFor(a) {
			continue
		}
		return &pool[i]
	}
	return nil
}

// soft is the limit of a move made before an account is out (its prepare
// zone, a stopped turn, an idle move): targets must be under their own
// prepare line, so a chat never lands where it would have to move again.
const soft = -1.0

type action int

const (
	stay action = iota
	switchAcct
	switchWithPrompt
	done
)

type hookEvent struct {
	kind      hooks.Kind
	exited    bool
	hasTarget bool
	mode      string
}

func decide(e hookEvent) action {
	switch {
	case e.exited:
		return done
	case e.kind == hooks.Intercept:
		// The prompt was already blocked by the hook: always relaunch so it is
		// delivered (on the target, or the same account if there is none).
		return switchWithPrompt
	case e.kind == hooks.RateLimited && e.hasTarget && e.mode != "advisory":
		return switchAcct
	}
	return stay
}

func noticeText(tmpl string, from, to account.Account) string {
	return strings.NewReplacer("{from}", name(from), "{to}", name(to)).Replace(tmpl)
}

func childEnv(env []string, sigDir string) []string {
	out := make([]string, 0, len(env)+2)
	for _, e := range env {
		if strings.HasPrefix(e, "CLAUDE_CODE_RETRY_WATCHDOG=") || strings.HasPrefix(e, "SWITCCH_SIGNAL_DIR=") ||
			strings.HasPrefix(e, accountScreenOff+"=") {
			continue
		}
		out = append(out, e)
	}
	return append(out, "SWITCCH_SIGNAL_DIR="+sigDir, accountScreenOff+"=1")
}

// accountScreenOff: since Claude Code 2.1.339 a conversation reopened under
// another account stops at "This session belongs to another account" (its
// "Copy" choice branches the conversation) — which is every switcch move.
// With this set, the same conversation carries on, id and history intact.
const accountScreenOff = "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"

// take reads and consumes one signal file.
func take(dir string, k hooks.Kind) (hooks.Signal, bool) {
	s, err := hooks.ReadSignal(dir, k)
	if err != nil {
		return hooks.Signal{}, false
	}
	_ = os.Remove(filepath.Join(dir, string(k)))
	return s, true
}

func clearMarkers(dir string) {
	for _, f := range []string{hooks.ArmedFile, hooks.BusyFile, hooks.ChildPIDFile, string(hooks.RateLimited), string(hooks.Stopped), string(hooks.Intercept), hooks.InterceptsFile} {
		_ = os.Remove(filepath.Join(dir, f))
	}
	// What this supervisor understands, for the (possibly newer) hook.
	_ = os.WriteFile(filepath.Join(dir, hooks.CapsFile), []byte(hooks.CapIntercepts+"\n"), 0o600)
}

// takeIntercept takes the messages blocked while the chat was armed: the
// ordered list (current hooks) and the single signal (older hooks), as one.
func takeIntercept(dir string) (hooks.Signal, bool) {
	var ps []string
	s, ok := take(dir, hooks.Intercept)
	if ok {
		ps = append(ps, s.Prompt)
	}
	list, sid := hooks.TakeIntercepts(dir)
	ps = append(ps, list...)
	s.SessionID = cmp.Or(sid, s.SessionID)
	s.Kind, s.Prompt = hooks.Intercept, strings.Join(ps, "\n\n")
	return s, len(ps) > 0
}

// defaultRuntimeRoot is $XDG_DATA_HOME/switcch/runtime (signal dirs + markers).
func defaultRuntimeRoot() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "switcch", "runtime")
}

// LimitedRecently reports whether a switcch chat on a hit a hard limit within
// the marker window (status --json "limited").
func LimitedRecently(a account.Account) bool {
	return limitedRecently(markerRoot(defaultRuntimeRoot()), a)
}

// signalDir creates this supervisor's signal dir under root (default
// defaultRuntimeRoot) and returns both.
func signalDir(root string) (dir, resolvedRoot string, err error) {
	if root == "" {
		root = defaultRuntimeRoot()
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", "", err
	}
	dir, err = os.MkdirTemp(root, fmt.Sprintf("sess-%d-", os.Getpid()))
	return dir, root, err
}

func exitErr(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return &ExitError{Code: 128 + int(ws.Signal())} // shell convention
		}
		if c := ee.ExitCode(); c > 0 {
			return &ExitError{Code: c}
		}
		return nil
	}
	return err
}

func stopChild(p *os.Process, exited <-chan error) {
	_ = p.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(killGrace):
		_ = p.Kill()
		<-exited
	}
}

// chat is the supervisor's view of the running Claude process.
type chat struct {
	o      Options
	sigDir string
	mroot  string
	claude string
	active account.Account
	sid    string // last session id seen from a hook (or --resume)
	pid    int    // the running Claude
	failed map[int]bool
	// Model fallback on the current account: the override in force ("" = the
	// user's own) and the models already capped or tried there.
	model       string
	triedModels map[string]bool
	capped      map[int]time.Time // accounts where this chat ran out of models (chat-local)

	// Return home (see home.go).
	away          *away
	returning     bool // armed to go home at the next safe point
	announcedOver bool // this launch already announced its threshold crossing
	lastReload    time.Time
	lastHomeCheck time.Time

	// The reserve (see reserve.go).
	holding       bool      // at the account's own limit: new messages are held
	reserveSlot   int       // "switcch use-reserve": this account may be used…
	reserveOpen   bool      // use-reserve before usage was readable: its end is set at the next reading
	reserveUntil  time.Time // …past its limit until then
	lastHoldCheck time.Time

	// Wait-for-reset (per Claude process): resume on waitFor at waitUntil
	// unless the user sends a message after waitSince.
	waitUntil     time.Time
	waitSince     time.Time
	waitFor       account.Account
	waitLeft      float64   // waitFor's usage when the wait began (an early reset shows as a drop)
	waitFrom      time.Time // when it began (clock())
	lastWaitCheck time.Time
	stateWritten  string // the state file as last written

	hasConversation bool // a turn has finished (or the chat was resumed): there is something to move

	started     time.Time // first launch of this supervisor (registry)
	cwd         string
	recordedSid string
	recordedFor int // slot last recorded

	spec       optSpec
	specLoaded bool

	// Per Claude process:
	armedTo  *account.Account // switch target once armed
	armedLim float64          // the line that armed it (targets must be under it)
	armedAt  time.Time        // when it was armed (clock()): idle moves count from here
	idle     time.Time        // when the chat last became idle (clock())
	lastPoll time.Time
	baseline map[int]bool // Claude's child processes when a turn first started (MCP servers)

	carried string    // user message(s) handed to the current Claude via argv
	movedAt time.Time // when the current Claude was started by a move

	// Hot upgrade (see handoff.go).
	exeID            os.FileInfo // the installed switcch this supervisor runs as
	skipExe          os.FileInfo // an installed switcch that can't take over
	lastUpgradeCheck time.Time
	upgrade          chan upgradeCheck // a compatibility check in flight
	lastCutCheck     time.Time         // turnOverrun: last check of a running turn
	hot              bool              // the active account is near its line (faster checks)
	manualStay       bool              // moved here by hand: no early (prepare-zone) move

	// Background commands followed across restarts (background.go).
	bgTasks      []bgTask
	bgDone       []bgTask // finished, not yet told to the chat
	bgDoneNoted  bool     // a next-message note for bgDone waits for the prompt hook
	bgNotedIDs   []string // the task ids in that note
	lastBgCheck  time.Time
	upgradeFails int // checks of the current candidate that errored

	reports         []pendingReport // counts to report once they settle (announce.go)
	lastReportCheck time.Time
}

// move is a decided switch; to is provisional until commit prepares it.
type move struct {
	to        account.Account
	limit     float64 // replacement targets must be under this line
	prompt    string  // intercepted user message(s), sent verbatim
	hasPrompt bool
	hard      bool   // caused by a hard limit (no target left ⇒ pool exhausted)
	manual    bool   // the user asked for it ("switcch move")
	model     string // same-account model fallback: relaunch with --model model
	returning bool   // going back to the home account after its limit reset
	fromModel string // …because this model hit its cap
	fresh     bool   // no conversation yet: start one with the prompt (no --continue)
	quiet     bool   // reopen the conversation with no message (no turn)
	cut       bool   // stops a running turn (turnOverrun)
	holdNote  string // a stopped turn with nowhere to go: hold, with this note held
	bgNotice  bool   // tells an idle chat that background work finished
}

// record writes this chat to the session registry (best-effort) when its
// account or Claude session id changed since the last write.
func (c *chat) record() {
	if c.recordedFor == c.active.Slot && c.recordedSid == c.sid {
		return
	}
	pool := make([]int, 0, len(c.o.Pool))
	for _, a := range c.o.Pool {
		pool = append(pool, a.Slot) // configured failover order, as launched
	}
	_ = recordSession(session.Session{Slot: c.active.Slot, PID: os.Getpid(), Cwd: c.cwd, Started: c.started, SessionID: c.sid, Pool: pool})
	c.recordedFor, c.recordedSid = c.active.Slot, c.sid
}

func (c *chat) emit(reason string, a account.Account) {
	emitEvent(c.o.Config.EventCommand, event.Event{SessionID: c.sid, Account: a.Email, Reason: reason, Timestamp: time.Now()})
}

// resetLabel shows a reset time: "15:04" today, else with the date.
func resetLabel(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	if at.Format("2006-01-02") == now.Format("2006-01-02") {
		return at.Format("15:04")
	}
	return at.Format("Mon Jan 2 15:04")
}

// startWait schedules a resume at the pool's earliest reset (spec §5.6, opt-in).
func (c *chat) startWait() {
	a, at, ok := earliestReset(c.o.Pool, usageOf, clock(), c.skipWait, c.isLimited)
	if !ok {
		notify("switcch", "All accounts for this chat are at their limit — no reset time known; not waiting.")
		return
	}
	// A short grace absorbs clock skew between this Mac and the server.
	c.waitFor, c.waitUntil, c.waitSince = a, at.Add(resetGrace), time.Now()
	c.waitLeft, c.waitFrom = 100, clock() // unreadable: it's out, so full
	if u, err := usageOf(a); err == nil {
		c.waitLeft = peakNow(u, clock()) // usage can't fall within a window: a drop is a reset
	}
	notify("switcch", fmt.Sprintf("All accounts for this chat are at their limit — continuing on %s at %s.", name(a), resetLabel(at, time.Now())))
}

// waitResetEarly (once per usage poll): the account being waited for was reset
// before its scheduled time.
func (c *chat) waitResetEarly(now time.Time) bool {
	if time.Since(c.lastWaitCheck) < usagePollInterval {
		return false
	}
	c.lastWaitCheck = time.Now()
	return !c.failed[c.waitFor.Slot] && c.earlyReset(c.waitFor, c.waitLeft, c.waitFrom, c.waitUntil.Add(-resetGrace), now)
}

func (c *chat) skipWait(a account.Account) bool  { return c.failed[a.Slot] }
func (c *chat) isLimited(a account.Account) bool { return c.limitedFresh(a) }

// folder is the chat's folder name, for notifications.
func (c *chat) folder() string { return filepath.Base(c.cwd) }

// poolAccount finds ref (alias, email or slot) among this chat's accounts.
func (c *chat) poolAccount(ref string) *account.Account {
	for i := range c.o.Pool {
		a := c.o.Pool[i]
		if strings.EqualFold(ref, a.Alias) || strings.EqualFold(ref, a.Email) || ref == strconv.Itoa(a.Slot) {
			return &c.o.Pool[i]
		}
	}
	return nil
}

func (c *chat) poolNames() string {
	var n []string
	for _, a := range c.o.Pool {
		n = append(n, name(a))
	}
	return strings.Join(n, ", ")
}

// reload applies settings/fallback changes made while the chat runs (checked
// at most once per usage poll). An unreadable file keeps the current settings;
// the home account never changes; anything already armed proceeds as armed.
func (c *chat) reload() {
	if c.o.Reload == nil || time.Since(c.lastReload) < usagePollInterval {
		return
	}
	c.lastReload = time.Now()
	cfg, pool, changed, err := c.o.Reload()
	if !changed || err != nil {
		return
	}
	c.o.Config = cfg
	if len(pool) > 0 && pool[0].Slot == c.o.Pool[0].Slot {
		c.o.Pool = pool
		// The chat's own account, its target and its wait target are copies:
		// refresh them so a new limit (or alias) applies right away.
		for i := range pool {
			switch pool[i].Slot {
			case c.active.Slot:
				c.active = pool[i]
			}
			if c.armedTo != nil && pool[i].Slot == c.armedTo.Slot {
				c.armedTo = &c.o.Pool[i]
			}
			if !c.waitUntil.IsZero() && pool[i].Slot == c.waitFor.Slot {
				c.waitFor = pool[i]
			}
		}
		c.writeLabel()
	}
}

func (c *chat) skip(a account.Account) bool {
	if t, ok := c.capped[a.Slot]; ok && time.Since(t) < limitedTTL {
		return true
	}
	return c.failed[a.Slot] || c.limitedFresh(a)
}

func (c *chat) next(limit float64) *account.Account {
	if limit < 0 {
		return nextCap(c.o.Pool, c.active, usageOf, c.leaveLine, c.skip)
	}
	return next(c.o.Pool, c.active, usageOf, limit, c.skip)
}

// claudeState is Claude's own state for the chat — "idle", "busy", … and its
// session — from <config dir>/sessions/<pid>.json (ok=false: unknown).
// Unlike switcch's busy marker it's right after an Esc (no Stop hook fires)
// and for turns started by another chat's message (no prompt hook).
var claudeState = func(a account.Account, pid int) (status, sid string, ok bool) {
	b, err := os.ReadFile(filepath.Join(profile.Dir(a), "sessions", strconv.Itoa(pid)+".json"))
	if err != nil {
		return "", "", false
	}
	var s struct {
		Status    string `json:"status"`
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(b, &s) != nil || s.Status == "" {
		return "", "", false
	}
	return s.Status, s.SessionID, true
}

// quietForHandoff: no turn is running — or Claude is just waiting on a dialog
// (a permission prompt, the account screen). Handing over never touches
// Claude, so a waiting chat can upgrade too (and isn't stuck on old code).
func (c *chat) quietForHandoff(busy bool) bool {
	if st, _, ok := claudeState(c.active, c.pid); ok {
		return st == "idle" || st == "waiting" || st == "shell"
	}
	return !busy
}

// noTurn: Claude's statuses with no turn running — "shell" is a finished turn
// whose background commands still run (they survive a move).
func noTurn(st string) bool { return st == "idle" || st == "shell" }

// running: a turn is in progress — by Claude's own account when known, else
// by switcch's busy marker.
func (c *chat) running(busy bool) bool {
	if st, sid, ok := claudeState(c.active, c.pid); ok {
		c.sid = cmp.Or(sid, c.sid)
		return !noTurn(st)
	}
	return busy
}

// fastPoll: how often usage is checked once an account is near its line.
var fastPoll = 15 * time.Second

// hotSlots: accounts some chat found near their line (shorter cache age).
var hotSlots sync.Map // slot → bool

func (c *chat) pollEvery() time.Duration {
	if c.hot {
		return min(fastPoll, usagePollInterval)
	}
	return usagePollInterval
}

// setHot records whether the active account is within 10 points of its line.
func (c *chat) setHot(u usage.Usage) {
	// (Not while holding: the hold waits for a reset, nothing to catch early.)
	c.hot = !c.holding && c.hasLine(c.active) && peakNow(u, clock()) >= c.lineFor(c.active)-10
	hotSlots.Store(c.active.Slot, c.hot)
}

func (c *chat) optSpec() optSpec {
	if !c.specLoaded {
		c.specLoaded = true
		if txt, err := claudeHelp(c.claude); err == nil {
			if sp := parseHelp(txt); len(sp) > 0 {
				c.spec = sp
			}
		}
	}
	return c.spec
}

func (c *chat) arm(limit float64) {
	if tgt := c.next(limit); tgt != nil {
		c.armedTo, c.armedLim, c.armedAt = tgt, limit, clock()
		_ = os.WriteFile(filepath.Join(c.sigDir, hooks.ArmedFile), []byte(name(*tgt)), 0o600)
		c.writeLabel()
	}
}

func (c *chat) disarm() {
	c.armedTo = nil
	_ = os.Remove(filepath.Join(c.sigDir, hooks.ArmedFile))
	c.writeLabel()
}

// retarget re-checks an armed target at switch time (its usage may have moved).
func (c *chat) retarget() *account.Account {
	if c.returning {
		if c.homeReady(clock()) {
			return &c.o.Pool[0]
		}
		c.returning = false // home filled up or refused again since arming
		c.disarm()
		return nil
	}
	tgt := c.next(c.armedLim)
	if tgt == nil {
		c.disarm()
	}
	return tgt
}

// backgroundWork reports whether Claude has child processes it didn't have
// when its first turn started (a background Bash task or subagent), which a
// restart would kill.
func (c *chat) backgroundWork() bool {
	if c.baseline == nil || c.o.Config.KeepBackgroundWork { // kept across the move instead
		return false
	}
	for _, p := range childrenOf(c.pid) {
		if !c.baseline[p] && shells[filepath.Base(procComm(p))] {
			return true
		}
	}
	return false
}

// shells: Claude runs a background command (Bash run_in_background, a
// monitor, …) in a shell, and that's work a restart would kill. Its other
// helpers — language servers (gopls, pyright, …) and tool servers — live as
// long as the chat and are restarted by Claude after a move: not background
// work, so they never keep a chat from moving.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true}

// procComm is a process's executable (test seam).
var procComm = func(pid int) string {
	out, _ := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}

// tick processes pending hook signals and timers; non-nil = move the chat.
func (c *chat) tick() *move {
	if exists(filepath.Join(c.sigDir, hooks.BusyFile)) {
		c.hasConversation = true // a turn started: its message is saved (counted before anything else this tick)
	}
	c.reload() // settings or fallback lists changed while running
	c.flushReports()
	cfg := c.o.Config
	auto := cfg.Mode != "advisory"
	now := clock()

	// 0. The user typed "switcch move [account]": move now, in any mode — but
	// only within this chat's own accounts (a pin never moves).
	if s, ok := take(c.sigDir, hooks.MoveRequest); ok {
		c.sid = cmp.Or(s.SessionID, c.sid)
		if len(c.o.Pool) < 2 {
			notify("switcch", fmt.Sprintf("This chat is pinned to %s, so it can't move.", name(c.active)))
		} else if !c.hasConversation {
			notify("switcch", "This chat has nothing to move yet — send a first message, then switcch move.")
		} else if s.Target == "" {
			if tgt := c.next(100); tgt != nil {
				return &move{to: *tgt, limit: 100, manual: true}
			}
			notify("switcch", "No other account for this chat has usage left.")
		} else if tgt := c.poolAccount(s.Target); tgt != nil && tgt.Slot != c.active.Slot {
			return &move{to: *tgt, limit: 100, manual: true}
		} else {
			notify("switcch", fmt.Sprintf("Can't move to %q: this chat can use %s.", s.Target, c.poolNames()))
		}
	}
	// A chat away from home: arm it to go back once home's limit has reset.
	c.checkReturn(now)
	c.writeState(now)
	// 1. An intercepted prompt (chat was armed and the user sent a message).
	if s, ok := takeIntercept(c.sigDir); ok {
		c.sid = cmp.Or(s.SessionID, c.sid)
		lim := cmp.Or(c.armedLim, 100)
		tgt := c.next(lim)
		if c.returning {
			tgt = nil // home not ready after all: deliver the message here
			if c.homeReady(clock()) {
				tgt = &c.o.Pool[0]
			}
			c.returning = tgt != nil
		}
		if decide(hookEvent{kind: hooks.Intercept, hasTarget: tgt != nil, mode: cfg.Mode}) == switchWithPrompt {
			m := &move{to: c.active, limit: lim, prompt: s.Prompt, hasPrompt: true}
			if tgt != nil {
				m.to = *tgt
			}
			return m
		}
	}
	// 2. A hard limit: always switches in auto mode; tells other chats on this account.
	if s, ok := take(c.sigDir, hooks.RateLimited); ok {
		c.sid = cmp.Or(s.SessionID, c.sid)
		c.hasConversation = true
		// A model-specific cap: try another model on this account first.
		// The account itself isn't exhausted, so no limited marker.
		if s.Model != "" && auto {
			c.triedModels[s.Model] = true
			for _, fm := range cfg.ModelFallback {
				if fm != s.Model && !c.triedModels[fm] {
					c.triedModels[fm] = true
					c.emit(event.LimitHit, c.active)
					return &move{to: c.active, limit: 100, model: fm, fromModel: s.Model}
				}
			}
		}
		if s.Model != "" {
			// Only one model is capped: other chats on this account (maybe on
			// another model) stay put, so no shared marker — but this chat
			// won't come back here for a while (no ping-pong).
			c.capped[c.active.Slot] = time.Now()
		} else {
			markLimited(c.mroot, c.active)
		}
		c.emit(event.LimitHit, c.active)
		tgt := c.next(100)
		if decide(hookEvent{kind: hooks.RateLimited, hasTarget: tgt != nil, mode: cfg.Mode}) == switchAcct {
			return &move{to: *tgt, limit: 100, hard: true}
		}
		if tgt == nil {
			c.emit(event.PoolExhausted, c.active)
			if auto && cfg.WaitForReset {
				c.startWait()
			}
		}
		// Not moving: tell the user once for this account (an automatic move
		// is announced as a move instead).
		win, _ := c.bindingWindow(c.active, 100)
		text := fmt.Sprintf("%s hit its usage limit — %s on it.", name(c.active), chats(chatsOn(c.active.Slot)))
		if tgt != nil && !auto {
			text += fmt.Sprintf(` Send "switcch move" in a chat to continue it on %s.`, name(*tgt))
		}
		c.announce("limit", c.active, win, text)
		// No viable account: leave Claude showing its limit (ration).
	}
	busy := false
	if b, err := os.ReadFile(filepath.Join(c.sigDir, hooks.BusyFile)); err == nil {
		busy = true
		c.sid = cmp.Or(strings.TrimSpace(string(b)), c.sid) // the hook records the session
	}
	turn := c.running(busy) // a turn is in progress (Claude's own state when known)
	if turn {
		c.hasConversation = true // a turn started: its message is saved (a caught message never starts one)
	}
	if busy && c.baseline == nil {
		c.baseline = map[int]bool{}
		for _, p := range childrenOf(c.pid) {
			c.baseline[p] = true
		}
	}
	// 3. Turn end: an armed chat moves now — unless background work would be
	// killed, in which case it stays armed and moves on the next prompt.
	if s, ok := take(c.sigDir, hooks.Stopped); ok {
		c.sid = cmp.Or(s.SessionID, c.sid)
		c.hasConversation = true
		c.idle = now
		if c.armedTo != nil && (auto || c.returning) && !c.backgroundWork() {
			if tgt := c.retarget(); tgt != nil {
				return &move{to: *tgt, limit: c.armedLim}
			}
		}
	}
	if turn {
		c.idle = now
	}
	// 4. Arming: another chat hit a hard limit on this account (a marker newer
	// than its last reset), or (proactive) this account crossed the threshold.
	// Checked once per usage poll, not every tick.
	if c.armedTo == nil && time.Since(c.lastPoll) >= c.pollEvery() {
		c.lastPoll = time.Now()
		over, lim, byMarker := false, 100.0, false
		var reading usage.Usage
		if c.limitedFresh(c.active) {
			over, byMarker = true, true
		} else if c.hasLine(c.active) {
			// From the prepare line on, chats move at their next safe point.
			if u, err := usageOf(c.active); err == nil {
				c.setHot(u)
				leave := c.leaveLine(c.active)
				if c.manualStay {
					leave = c.lineFor(c.active) // moved here by hand: stays until the actual limit
				}
				if peakNow(u, now) >= leave {
					over, lim, reading = true, soft, u
				}
			}
		}
		if over && auto {
			c.arm(lim)
		}
		// A marker means another chat already hit the limit — that chat's limit
		// notice covers it. Announce only a threshold crossing, once per launch.
		willHold := c.active.Limit > 0 && c.armedTo == nil && c.next(soft) == nil
		if over && !byMarker && !c.announcedOver && !willHold {
			c.announcedOver = true
			pct := peak(reading)
			win, _ := c.bindingWindow(c.active, c.leaveLine(c.active))
			text := fmt.Sprintf("%s is at %.0f%% — %s on it.", name(c.active), pct, chats(chatsOn(c.active.Slot)))
			switch {
			case auto && c.armedTo != nil:
				text = fmt.Sprintf("%s is at %.0f%% — its %s will continue on %s as each turn ends.", name(c.active), pct, chats(chatsOn(c.active.Slot)), name(*c.armedTo))
			case !auto:
				if tgt := c.next(100); tgt != nil {
					text += fmt.Sprintf(` Send "switcch move" in a chat to continue it on %s.`, name(*tgt))
				}
			}
			c.announce("threshold", c.active, win, text)
		}
	}
	// The user typed "switcch use-reserve" (handled after turn-end signals, so
	// the chat's conversation state is current).
	if s, ok := take(c.sigDir, hooks.UseReserve); ok {
		c.sid = cmp.Or(s.SessionID, c.sid)
		if m := c.useReserve(now, turn); m != nil {
			return m
		}
	}
	// The account's own limit: hold the chat's messages, or lift the hold.
	if m := c.checkHold(now, turn); m != nil {
		return m
	}
	// turnOverrun: a running turn that took its account past the limit (plus
	// the allowed margin) is stopped and continued elsewhere — or held.
	if m := c.checkCut(now, turn); m != nil {
		return m
	}
	// Background commands that kept running across a restart: tell the chat
	// when they finish.
	if m := c.checkBackground(turn, now); m != nil {
		return m
	}
	// Waiting for a reset: the user typing takes over; otherwise resume on time.
	if !c.waitUntil.IsZero() {
		if fi, err := os.Stat(filepath.Join(c.sigDir, hooks.BusyFile)); err == nil && fi.ModTime().After(c.waitSince) {
			c.waitUntil = time.Time{}
		} else if !now.Before(c.waitUntil) || c.waitResetEarly(now) {
			to := c.waitFor
			c.waitUntil = time.Time{}
			_ = os.Remove(limitedMarker(c.mroot, to))
			// An account still past its own limit (a reserve) isn't free: the
			// hold covers the chat instead (its reset, or "switcch use-reserve").
			if !c.holding && !c.pastOwnLimit(to, now) {
				return &move{to: to, limit: 100, prompt: cfg.ResumeMessage, hasPrompt: true}
			}
		}
	}
	// 5. idleMove: a chat marked to move that has been idle long enough —
	// counted from the later of being marked and its last turn ending —
	// reopens on its target quietly (no message, no turn).
	idleSince := c.idle
	if c.armedAt.After(idleSince) {
		idleSince = c.armedAt
	}
	if c.armedTo != nil && (auto || c.returning) && !turn && c.sid != "" && cfg.IdleMove > 0 &&
		now.Sub(idleSince) >= time.Duration(cfg.IdleMove)*time.Minute && !c.backgroundWork() {
		if tgt := c.retarget(); tgt != nil {
			return &move{to: *tgt, limit: c.armedLim, quiet: true}
		}
	}
	return nil
}

// commit prepares the move's target BEFORE the running Claude is stopped. A
// target that can't be prepared (e.g. its login broke) is skipped for the rest
// of the session and the next one is tried; with none left, a carried prompt
// is delivered on the current account and anything else stays put.
func (c *chat) commit(m *move) ([]string, bool) {
	for {
		if m.to.Slot == c.active.Slot && !m.hasPrompt && m.model == "" && m.holdNote == "" {
			return nil, false
		}
		_, env, err := prepare(m.to)
		if err == nil {
			return env, true
		}
		if m.to.Slot == c.active.Slot {
			return nil, false
		}
		notify("switcch", fmt.Sprintf("Can't switch to %s (%v) — skipping it this session", name(m.to), err))
		c.failed[m.to.Slot] = true
		if tgt := c.next(m.limit); tgt != nil {
			m.to = *tgt
			continue
		}
		if !m.hasPrompt || m.cut {
			// (A stopped turn isn't restarted on the account it had to leave:
			// it carries on, and the next check holds it or finds a target.)
			c.disarm()
			if m.hard {
				c.emit(event.PoolExhausted, c.active)
			}
			return nil, false
		}
		m.to = c.active
	}
}

// message is the relaunch's first message: the notice (when changing account)
// and any carried prompt, verbatim.
func (c *chat) message(m *move) string {
	if m.quiet {
		return "" // reopen the conversation: no message, no turn
	}
	if m.fresh && m.hasPrompt {
		return m.prompt // a new conversation: the user's message as is
	}
	var msg string
	switch {
	case m.returning:
		window := ""
		if c.away != nil {
			window = c.away.window
		}
		msg = returnText(m.to, window)
	case m.manual:
		msg = fmt.Sprintf("[switcch] Continuing on %s (moved from %s).", name(m.to), name(c.active))
	case m.model != "":
		msg = strings.NewReplacer("{account}", name(c.active), "{from}", m.fromModel, "{to}", m.model).Replace(c.o.Config.ModelNotice)
	case m.to.Slot == c.active.Slot:
		return m.prompt
	default:
		msg = noticeText(c.o.Config.Notice, c.active, m.to)
	}
	if m.hasPrompt {
		msg += "\n\n" + m.prompt
	}
	return msg
}

// Run supervises one chat until the user ends it.
func Run(ctx context.Context, o Options) error {
	if len(o.Pool) == 0 {
		return errors.New("supervise: empty account pool")
	}
	var adopt *state
	var sigDir, root string
	var err error
	if o.Adopt != "" { // a previous switcch handed this chat over (hot upgrade)
		st, err := readState(o.Adopt)
		if err != nil {
			return fmt.Errorf("switcch: couldn't take over this chat after an upgrade: %w", err)
		}
		adopt, sigDir, root = &st, st.SigDir, st.Root
		_ = os.Remove(o.Adopt)
	} else if sigDir, root, err = signalDir(o.RuntimeDir); err != nil {
		return err
	}
	handedOver := false // the signal dir lives on in the new switcch
	defer func() {
		if !handedOver {
			os.RemoveAll(sigDir)
		}
	}()
	claude, err := claudePath()
	if err != nil && adopt != nil && adopt.Claude != "" {
		claude, err = adopt.Claude, nil // e.g. Claude Code mid-update: use the path it had
	}
	if err != nil {
		if adopt != nil {
			return Passthrough(adopt.Pid) // can never relaunch: just see Claude through
		}
		return fmt.Errorf("claude not found in PATH: %w", err)
	}

	// Ctrl-C/quit belong to Claude. CATCH (not ignore) them: an ignored signal
	// would be inherited across exec and Claude would stop responding to Ctrl-C.
	// Kept caught through a handover (until the exec), so Ctrl-C then can't
	// kill the supervisor.
	quiet := make(chan os.Signal, 4)
	signal.Notify(quiet, os.Interrupt, syscall.SIGQUIT)
	defer func() {
		if !handedOver {
			signal.Stop(quiet)
		}
	}()
	go func() {
		for range quiet {
		}
	}()
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(term)

	c := &chat{o: o, sigDir: sigDir, mroot: markerRoot(root), claude: claude, active: o.Pool[0],
		sid: resumeID(o.ClaudeArgs), hasConversation: resumeID(o.ClaudeArgs) != "" || slices.Contains(o.ClaudeArgs, "--continue") || slices.Contains(o.ClaudeArgs, "-c"), failed: map[int]bool{}, triedModels: map[string]bool{}, capped: map[int]time.Time{}, started: time.Now()}
	c.cwd, _ = os.Getwd()
	if o.Exe != "" {
		c.exeID, _ = os.Stat(o.Exe)
	}
	var env []string // the next Claude's environment (set by every launch)
	if adopt != nil {
		if err := c.restore(*adopt); err != nil {
			return Passthrough(adopt.Pid) // can't supervise it: just see Claude through
		}
		if adopt.NextExe != "" && adopt.NextExe != o.Exe {
			// This binary is the verified one exec'd from a pinned link: that's
			// what this supervisor runs as, even if another install landed since.
			if fi, err := os.Stat(adopt.NextExe); err == nil {
				c.exeID = fi
			}
			_ = os.Remove(adopt.NextExe)
		}
	} else if _, env, err = prepare(c.active); err != nil {
		return err
	}
	args := o.ClaudeArgs
	for {
		var proc *os.Process
		var exited <-chan error
		if adopt != nil { // Claude is already running: watch it, don't start one
			adopt = nil
			proc, exited = adoptWait(c.pid)
			// Newly shared items (e.g. sessions, so chats on other accounts can
			// reach this one) apply to the running chat too.
			_ = share(c.active)
			_ = os.WriteFile(filepath.Join(sigDir, hooks.CapsFile), []byte(hooks.CapIntercepts+"\n"), 0o600)
			c.writeLabel()
			c.record()
			c.noteUpgrade()
		} else {
			clearMarkers(sigDir)
			c.armedTo, c.armedLim, c.lastPoll, c.idle, c.baseline = nil, 0, time.Time{}, clock(), nil
			c.armedAt, c.lastCutCheck = time.Time{}, time.Time{}
			c.returning, c.announcedOver = false, false
			c.waitUntil = time.Time{}
			c.writeBgNote() // the next Claude hears about background work still running
			if c.o.Config.StampOwner {
				// The conversation Claude is about to reopen belongs to the account
				// it runs on (safety net for Claude's account check; see owner.go).
				_ = stampOwner(resumeID(args), c.active)
			}
			launch := args
			if c.o.Config.RealMemoryDir {
				launch = memoryDirArgs(args, profile.Dir(c.active), c.cwd, sigDir) // memory writes not stopped by the projects link
			}
			cmd := command(claude, launch...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			cmd.Env = childEnv(env, sigDir)
			if err := cmd.Start(); err != nil {
				return err
			}
			proc, c.pid = cmd.Process, cmd.Process.Pid
			_ = os.WriteFile(filepath.Join(sigDir, hooks.ChildPIDFile), []byte(strconv.Itoa(c.pid)), 0o600)
			c.writeLabel()
			c.record()
			ch := make(chan error, 1)
			go func() { ch <- cmd.Wait() }()
			exited = ch
		}

		var m *move
		var nextEnv []string
		for m == nil {
			select {
			case err := <-exited:
				captureBack(c.active)
				e := exitErr(err)
				if e != nil && c.carried != "" && time.Since(c.movedAt) < earlyExit {
					fmt.Fprintf(stderr, "\nswitcch: Claude exited right after this chat moved to %s, so your message may not have been sent. Here it is:\n\n%s\n\n", name(c.active), c.carried)
				}
				printHeld(sigDir)
				return e
			case s := <-term:
				_ = proc.Signal(s)
				<-exited
				captureBack(c.active)
				printHeld(sigDir)
				if sig, ok := s.(syscall.Signal); ok {
					return &ExitError{Code: 128 + int(sig)}
				}
				return nil
			case <-ctx.Done():
				stopChild(proc, exited)
				captureBack(c.active)
				return ctx.Err()
			case <-time.After(pollInterval):
				mv := c.tick()
				c.record()
				if mv == nil {
					// A new switcch is installed: hand this chat over at a quiet
					// moment (no turn running). Claude keeps running.
					if c.quietForHandoff(exists(filepath.Join(sigDir, hooks.BusyFile))) {
						if exe, ok := c.upgradeReady(); ok && len(exited) == 0 { // Claude still running
							if h, err := c.handoff(exe); err == nil {
								handedOver = true
								handedOff.Store(c.pid, waiter{proc, exited})
								return h
							}
						}
					}
					continue
				}
				if e, ok := c.commit(mv); ok {
					m, nextEnv = mv, e
					if mv.bgNotice { // told by this restart's message
						c.bgDone, c.bgDoneNoted = nil, false
						_ = os.Remove(filepath.Join(sigDir, hooks.BgDoneFile))
					}
				} else if mv.bgNotice {
					c.bgNoticeFailed() // not the user's message: retry later, quietly
				} else if mv.hasPrompt {
					notify("switcch", "Couldn't deliver your message — please send it again: "+mv.prompt)
				}
				if m == nil && c.armedTo == nil && !c.returning {
					_ = os.Remove(filepath.Join(sigDir, hooks.ArmedFile))
				}
			}
		}

		// A stopped turn that has just finished on its own needs no "continue"
		// note: reopen quietly instead (and hold without one).
		if m.cut && !c.running(exists(filepath.Join(sigDir, hooks.BusyFile))) {
			if m.holdNote != "" {
				m.holdNote = "\x00" // hold, no note
			} else {
				m.prompt, m.hasPrompt, m.quiet = "", false, true
			}
		}
		if m.holdNote != "" {
			// Holding: messages typed while Claude shuts down are held, after
			// the note to continue.
			if m.holdNote != "\x00" {
				_ = hooks.AppendHeldFor(sigDir, c.sid, m.holdNote)
			}
			if !c.holding {
				c.hold()
			}
		} else {
			// Arm before stopping, so a message typed while Claude shuts down is
			// blocked by the hook and handed over rather than lost.
			_ = os.WriteFile(filepath.Join(sigDir, hooks.ArmedFile), []byte(name(m.to)), 0o600)
		}
		if m.to.Slot != c.active.Slot {
			fmt.Fprintf(stderr, "\nswitcch: moving this chat %s → %s…\n", name(c.active), name(m.to))
		}
		// Automatic moves to another account are announced (one notification
		// per account pair and window, counting up); a move the user typed or a
		// model fallback (its in-chat note suffices) is not.
		if c.returning && m.to.Slot == c.home().Slot {
			m.returning = true
		}
		leave := c.leaving(m) // what it leaves for, read before stopping Claude
		if !m.manual && !m.returning && m.model == "" && m.to.Slot != c.active.Slot {
			wl := m.limit
			if wl < 0 {
				wl = c.leaveLine(c.active)
			}
			win, _ := c.bindingWindow(c.active, wl)
			c.announceMove(c.active, m.to, win, m.limit < 0 && !m.cut)
		}
		var freshBg map[int]bool
		if c.o.Config.KeepBackgroundWork {
			freshBg = c.trackBackground() // before Claude stops: what's running in the background
		}
		stopChild(proc, exited)
		if c.o.Config.KeepBackgroundWork {
			c.pruneAfterStop(freshBg) // what died with the stop isn't "still running"
		}
		if m.holdNote != "" {
			// A stopped turn with nowhere to go: held (note and messages queued
			// before the stop); Claude reopens quietly.
			if s, ok := takeIntercept(sigDir); ok {
				_ = hooks.AppendHeldFor(sigDir, cmp.Or(s.SessionID, c.sid), s.Prompt)
			}
		} else {
			if s, ok := takeIntercept(sigDir); ok {
				c.sid = cmp.Or(s.SessionID, c.sid)
				if m.hasPrompt {
					m.prompt += "\n\n" + s.Prompt
				} else {
					m.prompt, m.hasPrompt = s.Prompt, true
				}
			}
			// Messages held while the move was being made go along too.
			if ps, sid := hooks.TakeHeldSession(sigDir); len(ps) > 0 {
				c.sid = cmp.Or(sid, c.sid)
				if m.hasPrompt {
					m.prompt += "\n\n" + strings.Join(ps, "\n\n")
				} else {
					m.prompt, m.hasPrompt = strings.Join(ps, "\n\n"), true
				}
			}
			if c.holding {
				c.unhold()
			}
		}
		if m.hasPrompt {
			m.quiet = false // a message to deliver: not a quiet reopen
		}
		if !c.hasConversation {
			// Nothing was ever saved (e.g. a new chat's first message was caught
			// before reaching Claude): start the conversation there instead of
			// resuming one that doesn't exist ("No conversation found").
			m.fresh = true
		}
		captureBack(c.active)
		c.carried, c.movedAt = "", time.Now()
		if m.hasPrompt && !m.bgNotice { // switcch's own notice isn't "your message"
			c.carried = m.prompt
		}
		msg := c.message(m)
		if m.returning {
			c.announceReturn(c.away)
		}
		c.arrived(m, leave)
		c.returning = false
		if !m.bgNotice { // a restart to tell the chat keeps how it got here
			c.manualStay = m.manual && m.to.Slot != c.active.Slot
		}
		if m.to.Slot != c.active.Slot { // new account: its own model allowances
			c.model, c.triedModels = "", map[string]bool{}
		}
		if m.model != "" {
			c.model = m.model
		}
		sid := c.sid
		if m.fresh {
			sid = "" // no conversation to resume (its only prompts were held)
		}
		args = relaunchArgs(o.ClaudeArgs, c.optSpec(), c.model, sid, msg)
		if m.fresh { // start the chat with the message (--continue could pick up another chat)
			args = slices.DeleteFunc(args, func(a string) bool { return a == "--continue" })
		}
		c.hasConversation = true // resumed, or the carried message starts it
		c.active, env = m.to, nextEnv
	}
}

// earliestReset returns the pool account that frees up first, and when.
// An account is free when every window at/over 100% has reset (its time is the
// latest such reset). An account that recently hit a hard limit (limited) but
// whose cached reading is still under 100% is bound by its fullest window.
// Resets at or before now (stale readings) and skipped accounts don't count;
// an account at 100% with an unknown reset time is ignored.
func earliestReset(pool []account.Account, usageOf func(account.Account) (usage.Usage, error), now time.Time, skip, limited func(account.Account) bool) (account.Account, time.Time, bool) {
	var best account.Account
	var bestAt time.Time
	for _, a := range pool {
		if skip(a) {
			continue
		}
		u, err := usageOf(a)
		if err != nil {
			continue
		}
		windows := []usage.Window{u.FiveHour, u.SevenDay}
		var at time.Time
		known, full := true, false
		for _, w := range windows {
			if w.Utilization < 100 {
				continue
			}
			full = true
			if !w.HasReset {
				known = false
				break
			}
			if w.ResetsAt.After(at) {
				at = w.ResetsAt
			}
		}
		if !known {
			continue
		}
		if !full && limited(a) {
			var top *usage.Window
			for i := range windows {
				w := &windows[i]
				if w.HasReset && w.ResetsAt.After(now) && (top == nil || w.Utilization > top.Utilization) {
					top = w
				}
			}
			if top != nil {
				at = top.ResetsAt
			}
		}
		if !at.After(now) {
			continue // nothing to wait for, or a stale reset already past
		}
		if bestAt.IsZero() || at.Before(bestAt) {
			best, bestAt = a, at
		}
	}
	return best, bestAt, !bestAt.IsZero()
}
