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
	"time"

	"github.com/00mkp/switcch/internal/account"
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
		b, err := exec.CommandContext(ctx, exe, "__handoff-schema").Output()
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(strings.TrimSpace(string(b)))
	}
	// adoptWait waits for a Claude this process didn't start (it was started by
	// the switcch that exec'd into this one, or — when exec failed — by this
	// same process, whose waiter is still running).
	adoptWait = func(pid int) <-chan error {
		if ch, ok := handedOff.LoadAndDelete(pid); ok {
			return ch.(<-chan error)
		}
		ch := make(chan error, 1)
		go func() {
			p, err := os.FindProcess(pid)
			if err != nil {
				ch <- err
				return
			}
			st, err := p.Wait()
			if err == nil && !st.Success() {
				err = &exec.ExitError{ProcessState: st}
			}
			ch <- err
		}()
		return ch
	}
)

// handedOff keeps the waiter of a Claude handed over within this process.
var handedOff sync.Map // pid → <-chan error

type savedAway struct {
	Window   string    `json:"window"`
	ResetsAt time.Time `json:"resetsAt"`
	Since    time.Time `json:"since"`
	Sticky   bool      `json:"sticky"`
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
	ReserveUntil    time.Time         `json:"reserveUntil"`
	WaitUntil       time.Time         `json:"waitUntil"`
	WaitSince       time.Time         `json:"waitSince"`
	WaitFor         account.Account   `json:"waitFor"`
	HasConversation bool              `json:"hasConversation,omitempty"`
	Started         time.Time         `json:"started"`
	Cwd             string            `json:"cwd"`
	RecordedSid     string            `json:"recordedSid,omitempty"`
	RecordedFor     int               `json:"recordedFor,omitempty"`
	ArmedTo         int               `json:"armedTo,omitempty"` // slot; 0 = not armed
	ArmedLim        float64           `json:"armedLim,omitempty"`
	Idle            time.Time         `json:"idle"`
	Baseline        map[int]bool      `json:"baseline,omitempty"`
	Carried         string            `json:"carried,omitempty"`
	MovedAt         time.Time         `json:"movedAt"`
}

func (c *chat) save() state {
	s := state{Schema: StateSchema, SigDir: c.sigDir, Active: c.active, Sid: c.sid, Pid: c.pid, Failed: c.failed,
		Model: c.model, TriedModels: c.triedModels, Capped: c.capped, Returning: c.returning, AnnouncedOver: c.announcedOver,
		Holding: c.holding, ReserveSlot: c.reserveSlot, ReserveUntil: c.reserveUntil,
		WaitUntil: c.waitUntil, WaitSince: c.waitSince, WaitFor: c.waitFor, HasConversation: c.hasConversation,
		Started: c.started, Cwd: c.cwd, RecordedSid: c.recordedSid, RecordedFor: c.recordedFor,
		ArmedLim: c.armedLim, Idle: c.idle, Baseline: c.baseline, Carried: c.carried, MovedAt: c.movedAt}
	if c.armedTo != nil {
		s.ArmedTo = c.armedTo.Slot
	}
	if a := c.away; a != nil {
		s.Away = &savedAway{Window: a.window, ResetsAt: a.resetsAt, Since: a.since, Sticky: a.sticky}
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
	c.holding, c.reserveSlot, c.reserveUntil = s.Holding, s.ReserveSlot, s.ReserveUntil
	c.waitUntil, c.waitSince, c.waitFor = s.WaitUntil, s.WaitSince, s.WaitFor
	c.hasConversation, c.started, c.cwd, c.recordedSid, c.recordedFor = s.HasConversation, s.Started, s.Cwd, s.RecordedSid, s.RecordedFor
	c.armedLim, c.idle, c.baseline, c.carried, c.movedAt = s.ArmedLim, s.Idle, s.Baseline, s.Carried, s.MovedAt
	c.away = nil
	if a := s.Away; a != nil {
		c.away = &away{window: a.Window, resetsAt: a.ResetsAt, since: a.Since, sticky: a.Sticky}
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
// can take this chat over. One that can't is reported once, then ignored.
func (c *chat) upgradeReady() (string, bool) {
	if c.o.Exe == "" || time.Since(c.lastUpgradeCheck) < usagePollInterval {
		return "", false
	}
	c.lastUpgradeCheck = time.Now()
	fi, err := os.Stat(c.o.Exe)
	if err != nil || c.exeID == nil || os.SameFile(fi, c.exeID) || (c.skipExe != nil && os.SameFile(fi, c.skipExe)) {
		return "", false
	}
	n, err := schemaOf(c.o.Exe)
	if err != nil {
		return "", false // e.g. still being written: try again next time
	}
	if n < StateSchema {
		c.skipExe = fi
		if c.o.Config.Notify != "off" {
			notice.Post(c.mroot, notice.Event{Key: "upgrade-skip:" + fi.ModTime().String(), Text: "A new switcch is installed but can't take over running chats from this version — restart a chat to use it."}, send)
		}
		return "", false
	}
	return c.o.Exe, true
}

// handoff saves the chat's state for the new binary.
func (c *chat) handoff(exe string) (*Handoff, error) {
	s := c.save()
	s.Root = filepath.Dir(c.sigDir)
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

// announceUpgrade: one notification per new version, counting the chats.
func (c *chat) announceUpgrade() {
	if c.o.Config.Notify == "off" || c.o.Config.Notify == "limits" || c.o.Version == "" {
		return
	}
	key := "upgraded:" + c.o.Version
	n := notice.Bump(c.mroot, key, time.Time{})
	send("switcch", fmt.Sprintf("switcch %s — %s updated in place, no restart needed.", c.o.Version, chats(n)), key, "switcch")
}
