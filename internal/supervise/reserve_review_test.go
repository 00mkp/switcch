//go:build darwin

package supervise

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/usage"
)

// P1: `switcch limit personal 90` while a personal chat runs: does it hold?
func TestLiveLimitReachesTheActiveAccount(t *testing.T) {
	var flip atomic.Bool
	scriptedReload = reloadAfter(&flip, proactive(), []account.Account{reservedPersonal()}, nil)
	t.Cleanup(func() { scriptedReload = nil })
	var sawHold bool
	scripted(t, proactive(), []account.Account{personal}, map[int]float64{2: 91},
		[]step{{10 * time.Millisecond, setFlag(&flip)}, {300 * time.Millisecond, func(d string) { sawHold = holding(d) }}})
	if !sawHold {
		t.Fatal("limit set while running is not applied to the active account (c.active is a stale copy)")
	}
}

// P2: `switcch limit personal --clear` while holding: does the hold lift?
func TestClearingTheLimitLiftsTheHold(t *testing.T) {
	var flip atomic.Bool
	scriptedReload = reloadAfter(&flip, proactive(), []account.Account{personal}, nil)
	t.Cleanup(func() { scriptedReload = nil })
	var stillHolding bool
	scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{0, when(holding, setFlag(&flip))}, {0, after(300, func(d string) { stillHolding = holding(d) })}})
	if stillHolding {
		t.Fatal("clearing the limit while holding does not lift the hold")
	}
}

// P3: personal pinned, limit 90: a running turn hits the 5h hard limit; 7d is
// at 92. Wait-for-reset resumes at the 5h reset — past personal's limit.
func TestWaitForResetNeverSpendsTheReserve(t *testing.T) {
	resetAnchor.Store(0)
	scriptedAct, scriptedWait = "block-always", "3s"
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		base := clock().Add(time.Hour)
		if v := resetAnchor.Load(); v != 0 {
			base = time.Unix(0, v)
		}
		at := base.Add(3 * time.Minute)
		sd := usage.Window{Utilization: 92, HasReset: true, ResetsAt: clock().Add(72 * time.Hour)}
		if clock().Before(at) {
			return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: at}, SevenDay: sd}, nil
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: 2, HasReset: true, ResetsAt: at.Add(5 * time.Hour)}, SevenDay: sd}, nil
	}
	t.Cleanup(func() { scriptedAct, scriptedWait, scriptedUsage = "", "", nil })
	c := proactive()
	c.WaitForReset = true
	l, _, _, _ := scripted(t, c, []account.Account{reservedPersonal()}, nil,
		[]step{{10 * time.Millisecond, busy}, {10 * time.Millisecond, first(hardLimit)}, {0, held("held msg")}, {0, after(800, func(string) {})}})
	if len(l) > 1 {
		_, msg, _ := resumeOf(l[1].Args)
		t.Fatalf("relaunched on personal (7d 92%% >= limit 90) without use-reserve: %q", msg)
	}
}

// P4: fresh chat (no turn yet), first message held, then use-reserve.
func TestUseReserveInAFreshChatStartsIt(t *testing.T) {
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{0, when(holding, held("first ever"))}, {0, useReserve},
			{0, when(launched(2), after(100, func(string) {}))}})
	if len(l) < 2 {
		t.Fatalf("no relaunch: %+v", l)
	}
	t.Logf("relaunch args: %q", l[1].Args)
	if a := l[1].Args; len(a) < 2 || a[len(a)-2] != "--" || a[len(a)-1] != "first ever" {
		t.Fatalf("the held message starts the chat: %q", a)
	}
	for _, a := range l[1].Args {
		if a == "--resume" || a == "--continue" {
			t.Fatalf("a chat with no conversation is relaunched with --resume <sid of a session whose only prompts were blocked>: %q", l[1].Args)
		}
	}
}

// P5: advisory mode: a held chat moves automatically when another account has room.
func TestAdvisoryHeldChatDoesNotMoveItself(t *testing.T) {
	w := work
	w.Limit = 95
	var pPct atomic.Int64
	pPct.Store(92)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		v := 96.0
		if a.Slot == 2 {
			v = float64(pPct.Load())
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: v, HasReset: true, ResetsAt: clock().Add(time.Hour)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
	c := proactive()
	c.Mode = "advisory"
	l, _, _, _ := scripted(t, c, []account.Account{w, reservedPersonal()}, nil,
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, func(string) { pPct.Store(10) })},
			{0, after(300, func(string) {})}})
	if accounts(l) != "work" {
		t.Fatalf("advisory chat moved automatically: %s", accounts(l))
	}
}

// P6: a held chat with NOTHING held is relaunched on another account the
// moment it has room (a turn started by switcch, not the user).
func TestReleaseWithNothingHeldWaitsForAMessage(t *testing.T) {
	w := work
	w.Limit = 95
	var pPct atomic.Int64
	pPct.Store(92)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		v := 96.0
		if a.Slot == 2 {
			v = float64(pPct.Load())
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: v, HasReset: true, ResetsAt: clock().Add(time.Hour)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
	l, _, _, _ := scripted(t, proactive(), []account.Account{w, reservedPersonal()}, nil,
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, func(string) { pPct.Store(10) })},
			{0, after(300, func(string) {})}})
	if len(l) > 1 {
		_, msg, _ := resumeOf(l[1].Args)
		t.Fatalf("nothing held, yet relaunched on %s with message %q", accounts(l), msg)
	}
}

// P7: held messages when the user quits Claude while holding.
func TestHeldMessagesPrintedOnExit(t *testing.T) {
	var buf strings.Builder
	o := stderr
	t.Cleanup(func() { stderr = o })
	stderr = &buf
	scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{0, when(holding, held("precious held message"))}})
	if !strings.Contains(buf.String(), "precious") {
		t.Fatalf("held message not printed on exit (stderr=%q)", buf.String())
	}
}

// A held prompt carries its session: a chat started with --continue (no sid
// from a hook yet) resumes that exact session, not "the latest in this folder".
func TestHeldPromptCarriesItsSession(t *testing.T) {
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, func(d string) { _ = hooks.AppendHeldFor(d, "sid-held", "x") })}, {0, useReserve},
			{0, when(launched(2), after(100, func(string) {}))}})
	if len(l) < 2 {
		t.Fatalf("no relaunch: %+v", l)
	}
	if sid, _, ok := resumeOf(l[1].Args); !ok || sid != "sid-held" {
		t.Fatalf("resume the held prompt's own session: %q", l[1].Args)
	}
}

// Several messages typed while a chat is armed are all carried, in order.
func TestInterceptsAllDelivered(t *testing.T) {
	// Both arrive before the supervisor looks (built aside, then moved in).
	both := func(d string) {
		tmp := t.TempDir()
		_ = hooks.AppendIntercept(tmp, "sid-1", "first")
		_ = hooks.AppendIntercept(tmp, "sid-1", "second")
		_ = os.Rename(filepath.Join(tmp, hooks.InterceptsFile), filepath.Join(d, hooks.InterceptsFile))
	}
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}, {0, when(armed, both)}, {0, when(launched(2), after(50, func(string) {}))}})
	if len(l) < 2 {
		t.Fatalf("no move: %+v", l)
	}
	if _, msg, ok := resumeOf(l[1].Args); !ok || !strings.HasSuffix(msg, "first\n\nsecond") {
		t.Fatalf("both messages, in order: %q", l[1].Args)
	}
}
