package supervise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/notice"
)

// Hot upgrade: when a new switcch is installed, a running chat's supervisor
// saves its state and execs the new binary at a quiet moment. exec keeps the
// PID, so Claude stays its child and never notices; the new binary adopts it.

// StateSchema is the version of the saved state this switcch writes. A newer
// switcch must read every schema up to its own (`switcch __handoff-schema`).
const StateSchema = 1

// Handoff is returned by Run when the chat should continue under exe: the
// caller execs exe with the same arguments and SWITCCH_ADOPT=State.
type Handoff struct{ Exe, State string }

func (h *Handoff) Error() string { return "switcch: handing this chat over to " + h.Exe }

// Seams.
var (
	// schemaOf asks a switcch binary which state schema it reads.
	schemaOf = func(exe string) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "__handoff-schema")
		cmd.WaitDelay = time.Second // a stray child holding stdout can't hang it
		b, err := cmd.Output()
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(string(b)))
	}
	// adoptWait waits for a Claude this process didn't start (it was started by
	// the switcch that exec'd into this one, or — when exec failed — by this
	// same process, whose waiter is still running).
	adoptWait = func(pid int) (*os.Process, <-chan error) {
		if v, ok := handedOff.LoadAndDelete(pid); ok {
			w := v.(waiter)
			return w.proc, w.exited
		}
		p, _ := os.FindProcess(pid) // never fails on Unix
		ch := make(chan error, 1)
		go func() {
			st, err := p.Wait()
			switch {
			case errors.Is(err, syscall.ECHILD):
				err = nil // already reaped (it ended as the chat was handed over)
			case err == nil && !st.Success():
				err = &exec.ExitError{ProcessState: st}
			}
			ch <- err
		}()
		return p, ch
	}
)

// handedOff keeps the waiter of a Claude handed over within this process
// (the in-process fallback when exec fails).
var handedOff sync.Map // pid → waiter

type waiter struct {
	proc   *os.Process
	exited <-chan error
}

// Passthrough watches an adopted Claude to its end when the chat can't be
// supervised (the handover couldn't be completed): Claude is never stranded,
// and its exit status is passed through.
func Passthrough(pid int) error {
	if pid <= 1 {
		return errors.New("switcch: lost track of this chat's Claude")
	}
	_, ch := adoptWait(pid)
	return exitErr(<-ch)
}

type savedAway struct {
	Window   string    `json:"window"`
	ResetsAt time.Time `json:"resetsAt"`
	Since    time.Time `json:"since"`
	Sticky   bool      `json:"sticky"`
	Left     float64   `json:"left,omitempty"`
}

// state is what crosses a hot upgrade (JSON; add fields, never repurpose).
type state struct {
	Schema          int               `json:"schema"`
	SigDir          string            `json:"sigDir"`
	Root            string            `json:"root"`
	Active          account.Account   `json:"active"`
	Sid             string            `json:"sid"`
	Pid             int               `json:"pid"`
	Failed          map[int]bool      `json:"failed,omitempty"`
	Model           string            `json:"model,omitempty"`
	TriedModels     map[string]bool   `json:"triedModels,omitempty"`
	Capped          map[int]time.Time `json:"capped,omitempty"`
	Away            *savedAway        `json:"away,omitempty"`
	Returning       bool              `json:"returning,omitempty"`
	AnnouncedOver   bool              `json:"announcedOver,omitempty"`
	Holding         bool              `json:"holding,omitempty"`
	ReserveSlot     int               `json:"reserveSlot,omitempty"`
	ReserveOpen     bool              `json:"reserveOpen,omitempty"`
	ReserveUntil    time.Time         `json:"reserveUntil"`
	WaitUntil       time.Time         `json:"waitUntil"`
	WaitSince       time.Time         `json:"waitSince"`
	WaitFor         account.Account   `json:"waitFor"`
	WaitLeft        float64           `json:"waitLeft,omitempty"`
	WaitFrom        time.Time         `json:"waitFrom"`
	HasConversation bool              `json:"hasConversation,omitempty"`
	Started         time.Time         `json:"started"`
	Cwd             string            `json:"cwd"`
	RecordedSid     string            `json:"recordedSid,omitempty"`
	RecordedFor     int               `json:"recordedFor,omitempty"`
	ArmedTo         int               `json:"armedTo,omitempty"` // slot; 0 = not armed
	ArmedLim        float64           `json:"armedLim,omitempty"`
	ArmedAt         time.Time         `json:"armedAt"`
	ManualStay      bool              `json:"manualStay,omitempty"`
	BgTasks         []bgTask          `json:"bgTasks,omitempty"`
	BgDone          []bgTask          `json:"bgDone,omitempty"`
	BgDoneNoted     bool              `json:"bgDoneNoted,omitempty"`
	BgNotedIDs      []string          `json:"bgNotedIds,omitempty"`
	Idle            time.Time         `json:"idle"`
	Baseline        map[int]bool      `json:"baseline,omitempty"`
	Carried         string            `json:"carried,omitempty"`
	MovedAt         time.Time         `json:"movedAt"`

	// The launch itself, for when the new switcch can't re-resolve it.
	Pool       []account.Account `json:"pool,omitempty"`
	Config     *config.Config    `json:"config,omitempty"`
	ClaudeArgs []string          `json:"claudeArgs,omitempty"`
	Claude     string            `json:"claude,omitempty"`
	Exe        string            `json:"exe,omitempty"`     // the installed (stable) path
	NextExe    string            `json:"nextExe,omitempty"` // the verified binary that was exec'd
}

// ReadHandoff returns the launch a previous switcch handed over (pool,
// settings, claude args, installed path) and its Claude's pid.
func ReadHandoff(p string) (Options, int, error) {
	s, err := readState(p)
	if err != nil {
		return Options{}, s.Pid, err
	}
	o := Options{Pool: s.Pool, ClaudeArgs: s.ClaudeArgs, Exe: s.Exe}
	if s.Config != nil {
		o.Config = *s.Config
	}
	if len(o.Pool) == 0 {
		o.Pool = []account.Account{s.Active}
	}
	return o, s.Pid, nil
}

func (c *chat) save() state {
	s := state{Schema: StateSchema, SigDir: c.sigDir, Active: c.active, Sid: c.sid, Pid: c.pid, Failed: c.failed,
		Model: c.model, TriedModels: c.triedModels, Capped: c.capped, Returning: c.returning, AnnouncedOver: c.announcedOver,
		Holding: c.holding, ReserveSlot: c.reserveSlot, ReserveUntil: c.reserveUntil, ReserveOpen: c.reserveOpen,
		WaitUntil: c.waitUntil, WaitSince: c.waitSince, WaitFor: c.waitFor, WaitLeft: c.waitLeft, WaitFrom: c.waitFrom, HasConversation: c.hasConversation,
		Started: c.started, Cwd: c.cwd, RecordedSid: c.recordedSid, RecordedFor: c.recordedFor,
		ArmedLim: c.armedLim, ArmedAt: c.armedAt, ManualStay: c.manualStay, BgTasks: c.bgTasks, BgDone: c.bgDone, BgDoneNoted: c.bgDoneNoted, BgNotedIDs: c.bgNotedIDs, Idle: c.idle, Baseline: c.baseline, Carried: c.carried, MovedAt: c.movedAt}
	if c.armedTo != nil {
		s.ArmedTo = c.armedTo.Slot
	}
	if a := c.away; a != nil {
		s.Away = &savedAway{Window: a.window, ResetsAt: a.resetsAt, Since: a.since, Sticky: a.sticky, Left: a.left}
	}
	return s
}

// restore loads s into c (whose Options — the launch re-resolved by the new
// binary — are already set).
func (c *chat) restore(s state) error {
	if s.Schema < 1 || s.Schema > StateSchema {
		return fmt.Errorf("switcch: can't take over this chat (state version %d)", s.Schema)
	}
	c.active, c.sid, c.pid = s.Active, s.Sid, s.Pid
	c.failed, c.model, c.triedModels, c.capped = orEmpty(s.Failed), s.Model, orEmpty(s.TriedModels), orEmpty(s.Capped)
	c.returning, c.announcedOver = s.Returning, s.AnnouncedOver
	c.holding, c.reserveSlot, c.reserveUntil, c.reserveOpen = s.Holding, s.ReserveSlot, s.ReserveUntil, s.ReserveOpen
	c.waitUntil, c.waitSince, c.waitFor, c.waitLeft, c.waitFrom = s.WaitUntil, s.WaitSince, s.WaitFor, s.WaitLeft, s.WaitFrom
	c.hasConversation, c.started, c.cwd, c.recordedSid, c.recordedFor = s.HasConversation, s.Started, s.Cwd, s.RecordedSid, s.RecordedFor
	c.armedLim, c.armedAt, c.idle, c.baseline, c.carried, c.movedAt = s.ArmedLim, s.ArmedAt, s.Idle, s.Baseline, s.Carried, s.MovedAt
	c.manualStay = s.ManualStay
	c.bgTasks, c.bgDone, c.bgDoneNoted, c.bgNotedIDs = s.BgTasks, s.BgDone, s.BgDoneNoted, s.BgNotedIDs
	if !s.Returning && s.ArmedLim > 0 && s.ArmedLim < 100 {
		c.armedLim = soft // armed by a v0.1.8 or older switcch (threshold line): the new rules
	}
	c.away = nil
	if a := s.Away; a != nil {
		c.away = &away{window: a.Window, resetsAt: a.ResetsAt, since: a.Since, sticky: a.Sticky, left: a.Left}
	}
	c.armedTo = nil
	for i := range c.o.Pool {
		if c.o.Pool[i].Slot == s.ArmedTo {
			c.armedTo = &c.o.Pool[i]
		}
		if c.o.Pool[i].Slot == s.Active.Slot {
			c.active = c.o.Pool[i] // the account as it is now (limit, alias)
		}
	}
	if s.ArmedTo != 0 && c.armedTo == nil && !c.returning {
		_ = os.Remove(filepath.Join(c.sigDir, hooks.ArmedFile)) // its target left the pool
	}
	return nil
}

func orEmpty[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return m
}

func readState(p string) (state, error) {
	var s state
	b, err := os.ReadFile(p)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	if s.Pid <= 1 || s.SigDir == "" {
		return s, errors.New("switcch: incomplete handoff state")
	}
	return s, nil
}

// upgradeReady (once per usage poll) reports a newly installed switcch that
// can take this chat over — as a hard link pinned in the signal dir, so the
// binary that's checked is exactly the one exec'd. The check runs in the
// background: a slow or broken binary never holds up the chat. One that can't
// take over (or can't answer) is reported once, then ignored.
func (c *chat) upgradeReady() (string, bool) {
	if c.o.Exe == "" {
		return "", false
	}
	if c.upgrade != nil { // a check is running
		select {
		case r := <-c.upgrade:
			c.upgrade = nil
			return c.upgradeResult(r)
		default:
			return "", false
		}
	}
	if time.Since(c.lastUpgradeCheck) < usagePollInterval {
		return "", false
	}
	c.lastUpgradeCheck = time.Now()
	fi, err := os.Stat(c.o.Exe)
	if err != nil || c.exeID == nil || os.SameFile(fi, c.exeID) || (c.skipExe != nil && os.SameFile(fi, c.skipExe)) {
		return "", false
	}
	next := filepath.Join(c.sigDir, "switcch-next")
	_ = os.Remove(next)
	if err := os.Link(c.o.Exe, next); err != nil {
		next = c.o.Exe // another filesystem: check and exec the path itself
	}
	pinned, err := os.Stat(next)
	if err != nil {
		return "", false
	}
	ch := make(chan upgradeCheck, 1)
	c.upgrade = ch
	check := schemaOf
	go func() {
		n, err := check(next)
		ch <- upgradeCheck{exe: next, fi: pinned, schema: n, err: err}
	}()
	return "", false
}

type upgradeCheck struct {
	exe    string
	fi     os.FileInfo
	schema int
	err    error
}

func (c *chat) upgradeResult(r upgradeCheck) (string, bool) {
	if r.err == nil && r.schema >= StateSchema {
		return r.exe, true
	}
	if r.err != nil {
		c.upgradeFails++
		if c.upgradeFails < 3 {
			return "", false // maybe still being written: try again next time
		}
	}
	c.upgradeFails, c.skipExe = 0, r.fi
	if c.o.Config.Notify != "off" {
		notice.Post(c.mroot, notice.Event{Key: "upgrade-skip:" + r.fi.ModTime().String(), Text: "A new switcch is installed but can't take over running chats from this version — restart a chat to use it."}, send)
	}
	return "", false
}

// handoff saves the chat's state for the new binary.
func (c *chat) handoff(exe string) (*Handoff, error) {
	s := c.save()
	s.Root = filepath.Dir(c.sigDir)
	cfg := c.o.Config
	s.Pool, s.Config, s.ClaudeArgs, s.Claude, s.Exe, s.NextExe = c.o.Pool, &cfg, c.o.ClaudeArgs, c.claude, c.o.Exe, exe
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	p := filepath.Join(c.sigDir, "handoff.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(p+".tmp", p); err != nil {
		return nil, err
	}
	return &Handoff{Exe: exe, State: p}, nil
}

// noteUpgrade counts this chat as updated by the new install; one
// notification with the total goes out once the count settles.
func (c *chat) noteUpgrade() {
	if c.o.Config.Notify == "off" || c.o.Config.Notify == "limits" || c.o.Version == "" {
		return
	}
	key := "upgraded:" + c.o.Version
	if c.exeID != nil {
		if s, ok := c.exeID.Sys().(*syscall.Stat_t); ok {
			key += ":" + strconv.FormatUint(s.Ino, 10) // this install, not every build of the version
		}
	}
	notice.Bump(c.mroot, key, time.Time{})
	v := c.o.Version
	c.reports = append(c.reports, pendingReport{key: key, last: -1, since: time.Now(), thread: "switcch",
		text: func(n int) string {
			return fmt.Sprintf("switcch %s — %s updated in place, no restart needed.", v, chats(n))
		}})
}
