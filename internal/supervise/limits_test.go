//go:build darwin

package supervise

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/usage"
)

func limited(a account.Account, l float64) account.Account { a.Limit = l; return a }

// busySid: a turn starts (the hook records the session as it marks busy).
func busySid(d string) { _ = os.WriteFile(filepath.Join(d, hooks.BusyFile), []byte("sid-1"), 0o600) }

func at(pct *atomic.Int64, slot int, others float64) func(account.Account) (usage.Usage, error) {
	return func(a account.Account) (usage.Usage, error) {
		v := others
		if a.Slot == slot {
			v = float64(pct.Load()) / 10
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: v, HasReset: true, ResetsAt: clock().Add(time.Hour)}}, nil
	}
}

func TestPrepareZoneMovesBeforeTheLimit(t *testing.T) {
	w := limited(work, 95) // prepare 5 (default): moves from 90
	l, _, _, _ := scripted(t, withRules(), []account.Account{w, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}, {100 * time.Millisecond, stopped}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("91%% is inside work's prepare zone (90–95): moves at turn end, got %+v", l)
	}
	l, _, _, _ = scripted(t, withRules(), []account.Account{w, personal}, map[int]float64{1: 89},
		[]step{{10 * time.Millisecond, busy}, {100 * time.Millisecond, stopped}})
	if len(l) != 1 {
		t.Fatalf("89%%: below the prepare zone, stays, got %+v", l)
	}
}

func TestAccountInItsPrepareZoneTakesNoChats(t *testing.T) {
	w, p := limited(work, 95), limited(personal, 90) // personal's zone starts at 85
	l, _, _, _ := scripted(t, withRules(), []account.Account{w, p}, map[int]float64{1: 92, 2: 87},
		[]step{{10 * time.Millisecond, busy}, {100 * time.Millisecond, stopped}})
	if len(l) != 1 {
		t.Fatalf("personal at 87%% is in its own prepare zone: no move onto it, got %+v", l)
	}
}

func TestHardLimitMoveStillUsesTheTargetsLimit(t *testing.T) {
	p := limited(personal, 90)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, p}, map[int]float64{2: 87},
		[]step{{10 * time.Millisecond, first(hardLimit)}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("a hard limit may still move onto personal under its 90%% limit, got %+v", l)
	}
}

func TestOverrunZeroStopsARunningTurnAtTheLimit(t *testing.T) {
	w := limited(work, 95)
	l, _, _, _ := scripted(t, withRules(), []account.Account{w, personal}, map[int]float64{1: 95.5},
		[]step{{10 * time.Millisecond, busySid}, {0, when(launched(2), after(50, func(string) {}))}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("a running turn at work's limit is stopped and continues on personal, got %+v", l)
	}
	if sid, msg, ok := resumeOf(l[1].Args); !ok || sid != "sid-1" || !strings.Contains(msg, "continue where you left off") {
		t.Fatalf("same conversation, told to pick up where it left off: %q", l[1].Args)
	}
}

func TestOverrunMarginLetsATurnRunThenStopsIt(t *testing.T) {
	c := withRules()
	c.TurnOverrun = "2"
	var pct atomic.Int64
	pct.Store(960) // 96.0: past the limit, within the 2-point margin
	scriptedUsage = at(&pct, 1, 0)
	t.Cleanup(func() { scriptedUsage = nil })
	var during int
	l, _, _, _ := scripted(t, c, []account.Account{limited(work, 95), personal}, nil,
		[]step{{10 * time.Millisecond, busySid}, {0, after(200, func(string) { during = countLines(scriptedLog); pct.Store(975) })},
			{0, when(launched(2), after(50, func(string) {}))}})
	if during != 1 {
		t.Fatalf("within the margin the turn keeps running (launches then: %d)", during)
	}
	if len(l) != 2 {
		t.Fatalf("past limit+margin it's stopped, got %+v", l)
	}
}

func TestOverrunOffLetsTurnsFinish(t *testing.T) {
	c := withRules()
	c.TurnOverrun = "off"
	l, _, _, _ := scripted(t, c, []account.Account{limited(work, 95), personal}, map[int]float64{1: 99},
		[]step{{10 * time.Millisecond, busySid}, {0, after(300, func(string) {})}})
	if len(l) != 1 {
		t.Fatalf("turnOverrun off: a running turn is never stopped, got %+v", l)
	}
}

func TestPerAccountOverrunWins(t *testing.T) {
	w := limited(work, 95)
	w.Overrun = "off"
	l, _, _, _ := scripted(t, withRules(), []account.Account{w, personal}, map[int]float64{1: 99},
		[]step{{10 * time.Millisecond, busySid}, {0, after(300, func(string) {})}})
	if len(l) != 1 {
		t.Fatalf("work's own overrun (off) overrides the global 0, got %+v", l)
	}
}

func TestStoppedTurnWithNowhereToGoHolds(t *testing.T) {
	p := limited(personal, 90)
	scriptedAct, scriptedWait = "block-always", "1s" // the reopened Claude keeps running
	t.Cleanup(func() { scriptedAct, scriptedWait = "", "" })
	var held []string
	var holding bool
	l, _, _, _ := scripted(t, withRules(), []account.Account{p}, map[int]float64{2: 90.5},
		[]step{{10 * time.Millisecond, busySid}, {0, when(launched(2), func(d string) {
			holding = exists(filepath.Join(d, hooks.HoldFile))
			b, _ := os.ReadFile(filepath.Join(d, hooks.HeldFile))
			held = strings.Split(strings.TrimSpace(string(b)), "\n")
		})}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("pinned: the turn is stopped and the chat reopens on personal, got %+v", l)
	}
	if a := l[1].Args; len(a) != 2 || a[0] != "--resume" || a[1] != "sid-1" {
		t.Fatalf("reopened quietly (no message, no turn): %q", a)
	}
	if !holding || len(held) != 1 || !strings.Contains(held[0], "continue where you left off") {
		t.Fatalf("held, with the note to continue waiting as a held message: holding=%v held=%q", holding, held)
	}
}

func TestMarkedChatShowsItsTargetInTheStatusLine(t *testing.T) {
	var label string
	scripted(t, withRules(), []account.Account{limited(work, 95), personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, stopped}, {0, when(armed, func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, hooks.LabelFile))
			label = string(b)
		})}})
	if label != "work → personal" {
		t.Fatalf("label while waiting to move: %q", label)
	}
}

// claudeSays stubs Claude's own state for the chat (its sessions/<pid>.json).
func claudeSays(t *testing.T, st *atomic.Value) {
	t.Cleanup(func() { scriptedState = nil })
	scriptedState = func(account.Account, int) (string, string, bool) {
		v, _ := st.Load().(string)
		return v, "sid-1", v != ""
	}
}

// Esc: Claude fires no Stop hook, so switcch's busy marker stays — but Claude
// itself says idle. An interrupted chat must never be "stopped and told to
// continue" the work the user stopped.
func TestInterruptedChatIsNeverCut(t *testing.T) {
	var st atomic.Value
	st.Store("idle")
	claudeSays(t, &st)
	l, _, _, _ := scripted(t, withRules(), []account.Account{limited(work, 95), personal}, map[int]float64{1: 97},
		[]step{{10 * time.Millisecond, busySid}, {0, after(300, func(string) {})}})
	for _, r := range l[1:] {
		if _, msg, ok := resumeOf(r.Args); ok && strings.Contains(msg, "continue where you left off") {
			t.Fatalf("an interrupted (idle) chat was told to continue: %q", r.Args)
		}
	}
}

// A turn started by another chat's message (no prompt hook, so no busy
// marker): Claude says busy — an idle move must not kill it.
func TestTurnFromAnotherChatBlocksIdleMove(t *testing.T) {
	var st atomic.Value
	st.Store("busy")
	claudeSays(t, &st)
	c := withRules()
	c.TurnOverrun = "off"
	scriptedArgs = []string{"--resume", "sid-1"} // a known conversation, no prompt hook ever fires
	t.Cleanup(func() { scriptedArgs = nil })
	during := -1
	l, _, _, _ := scripted(t, c, []account.Account{limited(work, 95), personal}, map[int]float64{1: 92},
		[]step{{0, after(400, func(string) { during = countLines(scriptedLog); st.Store("idle") })},
			{0, when(launched(2), after(50, func(string) {}))}})
	if during != 1 {
		t.Fatalf("Claude busy: no idle move (launches during the turn: %d)", during)
	}
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("once Claude is idle, the idle move happens: %+v", l)
	}
}

// A chat you moved yourself onto an account inside its prepare zone stays
// there until that account reaches its actual limit.
func TestManualMoveIntoPrepareZoneStays(t *testing.T) {
	scriptedAct, scriptedWait = "block-always", "1s" // the chat lives on after the move
	t.Cleanup(func() { scriptedAct, scriptedWait = "", "" })
	moveTo := func(d string) {
		_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.MoveRequest, SessionID: "sid-1", Target: "work"})
	}
	l, _, _, _ := scripted(t, withRules(), []account.Account{personal, limited(work, 95)}, map[int]float64{1: 91}, // work (slot 1) at 91
		[]step{{10 * time.Millisecond, stopped}, {30 * time.Millisecond, moveTo}, {0, when(launched(2), after(400, func(string) {}))}})
	if accounts(l) != "personal,work" {
		t.Fatalf("moved by hand to work (91%%, inside its prepare zone): it stays, got %s", accounts(l))
	}
}

// Claude Code 2.1.339 stops a conversation reopened under another account at
// "This session belongs to another account" — every switcch move. Claude is
// always started with that screen off; the conversation (and its id) carry on.
func TestClaudeStartsWithTheAccountScreenOff(t *testing.T) {
	env := childEnv([]string{"PATH=/bin", "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=0"}, "/sig")
	n := 0
	for _, e := range env {
		if strings.HasPrefix(e, "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=") {
			n++
			if e != "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1" {
				t.Fatalf("the account screen must be off: %q", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("exactly one setting, got %d: %q", n, env)
	}
}

// A Claude waiting on a dialog (a permission prompt, the account screen) can
// still be handed to a new switcch: handing over never touches Claude.
func TestHandoffWhileClaudeWaitsOnADialog(t *testing.T) {
	replace := installed(t, StateSchema)
	t.Cleanup(func() { scriptedState = nil })
	scriptedState = func(account.Account, int) (string, string, bool) { return "waiting", "sid-1", true }
	scripted(t, withRules(), []account.Account{work, personal}, map[int]float64{1: 10},
		[]step{{10 * time.Millisecond, busySid}, {0, replace}, {0, when(handedOver(1), func(string) {})}})
	if scriptedHandoffs.Load() != 1 {
		t.Fatal("a chat waiting on a dialog must still be able to upgrade")
	}
}

// A brand-new chat on an account past its line is marked to move at once, so
// its first message is caught before it reaches Claude — no conversation
// exists yet. The move must START the conversation on the new account with
// that message (resuming a conversation that was never saved fails: "No
// conversation found"). Seen live: `switcch work` with work at 91%.
func TestNewChatMovedBeforeItsFirstMessageStartsFresh(t *testing.T) {
	scriptedArgs = nil // a new chat, no --resume
	firstMsg := func(d string) {
		_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.Intercept, SessionID: "sid-new", Prompt: "dig around, read only"})
	}
	l, _, _, _ := scripted(t, withRules(), []account.Account{limited(work, 95), personal}, map[int]float64{1: 91},
		[]step{{0, when(armed, firstMsg)}, {0, when(launched(2), after(30, func(string) {}))}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("moved to personal: %+v", l)
	}
	a := l[1].Args
	if slices.Contains(a, "--resume") || slices.Contains(a, "--continue") {
		t.Fatalf("no conversation exists yet: start one, don't resume: %q", a)
	}
	if len(a) < 2 || a[len(a)-2] != "--" || a[len(a)-1] != "dig around, read only" {
		t.Fatalf("the new conversation starts with the user's first message: %q", a)
	}
}
