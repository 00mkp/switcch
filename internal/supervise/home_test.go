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
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/usage"
)

// The fake clock runs 1000x: 3 fake minutes ≈ 180ms real. Steps below wait on
// conditions (launch counts, an armed return) rather than fixed sleeps, so
// they hold under -race and load.

// resetAnchor is the fake time of the run's first event (the limit, or the
// move away); work's window resets 3 fake minutes after it. Anchoring to the
// event, not the test start, keeps the order right however slow startup is.
var resetAnchor atomic.Int64

func workReset() time.Time {
	if a := resetAnchor.Load(); a != 0 {
		return time.Unix(0, a).Add(3 * time.Minute)
	}
	return clock().Add(time.Hour) // nothing happened yet: work is simply full
}

// first marks the run's first event, then runs it.
func first(f func(string)) func(string) {
	return func(d string) {
		resetAnchor.CompareAndSwap(0, clock().UnixNano())
		f(d)
	}
}

// workResetsAt3m: work is full (5-hour window, resets at +3 fake minutes)
// until the reset, then at `after` %; personal has room.
func workResetsAt3m(t *testing.T, after float64) {
	t.Helper()
	scriptedAct, scriptedWait = "block-always", "3s" // every relaunched Claude keeps running
	resetAnchor.Store(0)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		if a.Slot != work.Slot {
			return usage.Usage{FiveHour: usage.Window{Utilization: 10}}, nil
		}
		if clock().Before(workReset()) {
			return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: workReset()}}, nil
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: after, HasReset: true, ResetsAt: workReset().Add(5 * time.Hour)}}, nil
	}
	t.Cleanup(func() { scriptedAct, scriptedWait, scriptedUsage, scriptedArgs, scriptedReadAt = "", "", nil, nil, nil })
}

// when waits (≤5s) for cond, then runs then.
func when(cond func(d string) bool, then func(string)) func(string) {
	return func(d string) {
		for end := time.Now().Add(8 * time.Second); time.Now().Before(end) && !cond(d); {
			if stepsStopped.Load() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !stepsStopped.Load() {
			then(d)
		}
	}
}

func launched(n int) func(string) bool {
	return func(string) bool { return countLines(scriptedLog) >= n }
}

func armed(d string) bool { return exists(filepath.Join(d, hooks.ArmedFile)) }

// armedHome: armed to go back to work (a move out writes "personal" there too,
// while it stops the old Claude).
func armedHome(d string) bool {
	b, err := os.ReadFile(filepath.Join(d, hooks.ArmedFile))
	return err == nil && string(b) == "work"
}

func both(a, b func(string) bool) func(string) bool {
	return func(d string) bool { return a(d) && b(d) }
}

func pastReset(string) bool { return clock().After(workReset().Add(resetGrace + time.Minute)) }

// then pauses briefly (so a would-be move has its chance), then runs f.
func after(ms int, f func(string)) func(string) {
	return func(d string) {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		if !stepsStopped.Load() {
			f(d)
		}
	}
}

func moveCmd(target string) func(string) {
	return func(d string) {
		_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.MoveRequest, SessionID: "sid-1", Target: target})
	}
}

func typed(prompt string) func(string) {
	return func(d string) {
		_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.Intercept, SessionID: "sid-1", Prompt: prompt})
	}
}

func accounts(l []launchRec) string {
	var out []string
	for _, x := range l {
		out = append(out, strings.TrimPrefix(x.ConfigDir, "/profiles/"))
	}
	return strings.Join(out, ",")
}

func reactive() config.Config { c := proactive(); c.Trigger = "reactive"; return c }

// back home: once work's reset has passed and a return is armed.
var homeArmed = both(launched(2), armedHome)

func TestReturnHomeAfterReset(t *testing.T) {
	workResetsAt3m(t, 10)
	l, _, notes, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)},
			{0, when(homeArmed, stopped)},
			// Back on work: later turn ends must NOT send it out again (the
			// pre-reset limit marker is stale now).
			{0, when(launched(3), after(150, stopped))},
			{0, after(150, stopped)}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("out on the limit, back after the reset, and it stays: %s", accounts(l))
	}
	sid, msg, ok := resumeOf(l[2].Args)
	if !ok || sid != "sid-1" || msg != "[switcch] work's 5-hour limit reset — back on work." {
		t.Fatalf("same conversation, with a note: %q", l[2].Args)
	}
	var back, movedToWork, headsUp int
	for _, n := range notes {
		switch {
		case n == "work's 5-hour limit reset — its chats are moving back to work.":
			back++
		case strings.Contains(n, "moved from personal to work"):
			movedToWork++
		case strings.Contains(n, "work is at"):
			headsUp++
		}
	}
	if back != 1 || movedToWork != 0 || headsUp != 0 {
		t.Fatalf("exactly one 'moved back' and no other notice about the return, got %q", notes)
	}
}

func TestReturnHomeWaitsForUsage(t *testing.T) {
	workResetsAt3m(t, 95) // the reset time passed, but work is still over 90%
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)}, {0, when(both(launched(2), pastReset), after(100, stopped))}})
	if accounts(l) != "work,personal" {
		t.Fatalf("must not return while work is still over the line: %s", accounts(l))
	}
}

func TestReturnHomeDoesNotFlap(t *testing.T) {
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)},
			{0, when(homeArmed, stopped)},
			{0, when(launched(3), after(50, hardLimit))}, // back on work, refused again
			{0, when(launched(4), after(150, stopped))}})
	if accounts(l) != "work,personal,work,personal" {
		t.Fatalf("after bouncing off work again, stay on personal: %s", accounts(l))
	}
}

func TestReturnAfterSameWindowLimits(t *testing.T) {
	// Several chats on work hit the limit seconds apart: a later chat's limit
	// (still before the reset) must not strand this chat away.
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)},
			{0, when(launched(2), func(d string) {
				// another chat's limit, 1 fake minute after ours — before the reset
				markLimited(filepath.Dir(d), work)
				at := time.Unix(0, resetAnchor.Load()).Add(time.Minute)
				_ = os.Chtimes(limitedMarker(filepath.Dir(d), work), at, at)
			})},
			{0, when(homeArmed, stopped)}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("a limit from the same (now reset) window must not block the return: %s", accounts(l))
	}
}

func TestReturnRecheckedAtMoveTime(t *testing.T) {
	// Armed to return, then (before the next turn end) work refuses another
	// chat: the move must not happen.
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)},
			{0, when(homeArmed, func(d string) { markLimited(filepath.Dir(d), work) })},
			{0, after(30, stopped)}})
	if accounts(l) != "work,personal" {
		t.Fatalf("home refused again after arming: stay away: %s", accounts(l))
	}
}

func TestReturnNeedsAFreshReading(t *testing.T) {
	// The cached reading says work has room, but it was taken before the
	// reset (a stale cache): no return on that basis.
	workResetsAt3m(t, 10)
	scriptedReadAt = func(account.Account) time.Time { return workReset().Add(-time.Minute) }
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)}, {0, when(both(launched(2), pastReset), after(100, stopped))}})
	if accounts(l) != "work,personal" {
		t.Fatalf("a reading from before the reset can't authorise the return: %s", accounts(l))
	}
}

func TestManualMoveSticky(t *testing.T) {
	workResetsAt3m(t, 10)
	scriptedUsage = func(account.Account) (usage.Usage, error) { // work has plenty left
		return usage.Usage{FiveHour: usage.Window{Utilization: 20}}, nil
	}
	scriptedArgs = []string{"--resume", "sid-1"}
	scriptedWait = "6s" // the return waits out limitedTTL (1.8s at 1000x)
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, nil,
		// wait past limitedTTL (1.8s at 1000x), when a non-sticky move would return
		[]step{{10 * time.Millisecond, first(moveCmd("personal"))}, {0, when(launched(2), after(2500, stopped))}})
	if accounts(l) != "work,personal" {
		t.Fatalf("a deliberate move stays put: %s", accounts(l))
	}
	c := proactive()
	c.ReturnAfterManualMove = true
	l, _, _, _ = scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(moveCmd("personal"))}, {0, when(homeArmed, stopped)}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("returnAfterManualMove: it goes home too (after a while): %s", accounts(l))
	}
}

func TestReturnHomeInAdvisory(t *testing.T) {
	// Advisory: leaving is the user's "switcch move" (made while work is over
	// its line) — and coming back is still automatic.
	workResetsAt3m(t, 10)
	scriptedArgs = []string{"--resume", "sid-1"}
	c := proactive()
	c.Mode = "advisory"
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(moveCmd(""))}, {0, when(homeArmed, stopped)}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("advisory: a move away from the limit comes back after the reset: %s", accounts(l))
	}
}

func TestReturnCarriesTypedPrompt(t *testing.T) {
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)}, {0, when(homeArmed, typed("hello there"))}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("an idle chat goes home with the next message: %s", accounts(l))
	}
	if _, msg, _ := resumeOf(l[2].Args); !strings.HasSuffix(msg, "\n\nhello there") {
		t.Fatalf("the typed message must be carried home: %q", l[2].Args)
	}
}

func TestReturnHomeOff(t *testing.T) {
	workResetsAt3m(t, 10)
	c := reactive()
	c.ReturnHome = "off"
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)}, {0, when(both(launched(2), pastReset), after(100, stopped))}})
	if accounts(l) != "work,personal" {
		t.Fatalf("returnHome off: stays on personal: %s", accounts(l))
	}
}

func TestWindowOfIgnoresPastReset(t *testing.T) {
	o := usageOf
	t.Cleanup(func() { usageOf = o })
	usageOf = func(account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: time.Now().Add(-time.Minute)}}, nil
	}
	if at, _ := windowOf(work, 100); !at.IsZero() {
		t.Fatalf("a reset already past (stale reading) is no window: %v", at)
	}
}

func TestStaleMarkerIgnoredAfterReset(t *testing.T) {
	// work's 5-hour window reset 10 minutes ago; a chat on work hit the limit
	// 20 minutes ago (before that reset). A chat started now must not be sent
	// away, nor told work is over its limit.
	root := t.TempDir()
	scriptedRoot = root
	t.Cleanup(func() { scriptedRoot, scriptedUsage = "", nil })
	markLimited(root, work)
	old := time.Now().Add(-20 * time.Minute)
	_ = os.Chtimes(limitedMarker(root, work), old, old)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: 10, HasReset: true, ResetsAt: scriptStart.Add(5*time.Hour - 10*time.Minute)}}, nil
	}
	l, _, notes, _ := scripted(t, proactive(), []account.Account{work, personal}, nil, []step{{100 * time.Millisecond, stopped}})
	if accounts(l) != "work" || len(notes) != 0 {
		t.Fatalf("stale marker: no move, no notice; got %s %q", accounts(l), notes)
	}
}

func TestOverCheckRunsPerPollNotPerTick(t *testing.T) {
	// Advisory, work limited, nowhere armed: the over-the-line check must not
	// hit the usage cache on every 5ms tick.
	root := t.TempDir()
	scriptedRoot = root
	t.Cleanup(func() { scriptedRoot = "" })
	markLimited(root, work)
	calls := 0
	scriptedUsage = func(account.Account) (usage.Usage, error) {
		calls++
		return usage.Usage{FiveHour: usage.Window{Utilization: 100}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
	c := advisory()
	scripted(t, c, []account.Account{work, personal}, nil, nil) // ~700ms, 5ms ticks, 20ms polls
	if calls > 120 {
		t.Fatalf("usage read %d times in ~700ms: the check must run per poll (20ms), not per tick (5ms)", calls)
	}
}

func TestMarkerDrivenNoStaleHeadsUp(t *testing.T) {
	// Another chat hit work's limit: this chat learns it from the marker and
	// must not announce a heads-up with a stale percentage.
	root := t.TempDir()
	scriptedRoot = root
	t.Cleanup(func() { scriptedRoot = "" })
	markLimited(root, work)
	_, _, notes, _ := scripted(t, advisory(), []account.Account{work, personal}, map[int]float64{1: 0}, nil)
	for _, n := range notes {
		if strings.Contains(n, "work is at") {
			t.Fatalf("no heads-up from a limit marker: %q", notes)
		}
	}
	_ = os.Remove(limitedMarker(root, work))
}

func TestReturnWaitsOutTheGrace(t *testing.T) {
	// Right after the reset (inside the grace for clock skew) the chat is not
	// armed yet; after the grace it is.
	workResetsAt3m(t, 10)
	o := resetGrace
	t.Cleanup(func() { resetGrace = o })
	resetGrace = 30 * time.Minute // 1.8s at 1000x
	scriptedWait = "8s"
	armedEarly := false
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)},
			{0, when(func(string) bool { return clock().After(workReset().Add(2 * time.Minute)) }, func(d string) {
				if a := armedHome(d); clock().Before(workReset().Add(resetGrace)) { // observed inside the grace
					armedEarly = a
				}
			})},
			{0, when(homeArmed, stopped)}})
	if armedEarly {
		t.Fatal("armed inside the grace after the reset")
	}
	if accounts(l) != "work,personal,work" {
		t.Fatalf("after the grace it returns: %s", accounts(l))
	}
}

// workWeekly: work's weekly window resets in 4 days; its usage is *pct
// (changeable mid-test, e.g. a mid-week limit reset that zeroes usage but
// keeps the reset time). Personal has room.
func workWeekly(t *testing.T, pct *atomic.Int64) {
	t.Helper()
	scriptedAct, scriptedWait = "block-always", "3s"
	resetAt := clock().Add(96 * time.Hour)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		if a.Slot != work.Slot {
			return usage.Usage{SevenDay: usage.Window{Utilization: 10, HasReset: true, ResetsAt: resetAt}}, nil
		}
		return usage.Usage{SevenDay: usage.Window{Utilization: float64(pct.Load()), HasReset: true, ResetsAt: resetAt}}, nil
	}
	t.Cleanup(func() { scriptedAct, scriptedWait, scriptedUsage = "", "", nil })
}

// A limit reset mid-week (usage back to ~0, same reset time): chats that left
// work come back without waiting for the scheduled reset.
func TestReturnHomeAfterAnEarlyReset(t *testing.T) {
	var pct atomic.Int64
	pct.Store(100)
	workWeekly(t, &pct)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit},
			{0, when(launched(2), after(100, func(string) { pct.Store(0) }))},
			{0, when(homeArmed, stopped)}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("work was reset early: back home, got %s", accounts(l))
	}
}

// No drop (a hard limit while the reading still showed room): no early return.
func TestNoEarlyReturnWithoutADrop(t *testing.T) {
	var pct atomic.Int64
	pct.Store(60)
	workWeekly(t, &pct)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit},
			{0, when(launched(2), after(400, stopped))}})
	if accounts(l) != "work,personal" {
		t.Fatalf("usage never dropped: wait for the scheduled reset, got %s", accounts(l))
	}
}

// Chats that left before switcch recorded usage at departure (older away
// records) also come back once home's usage is far under its line.
func TestEarlyResetForOlderAwayRecords(t *testing.T) {
	var pct atomic.Int64
	pct.Store(0)
	workWeekly(t, &pct)
	o := usageFresh
	t.Cleanup(func() { usageFresh = o })
	usageFresh = func(a account.Account) (usage.Usage, time.Time, error) { // never the real cache
		u, err := scriptedUsage(a)
		return u, clock(), err
	}
	c := &chat{o: Options{Config: proactive(), Pool: []account.Account{work, personal}}, active: personal, mroot: t.TempDir(),
		away: &away{window: "weekly", resetsAt: clock().Add(96 * time.Hour), since: clock().Add(-time.Hour)}}
	c.o.Config.ReturnHome = "auto"
	if !c.homeReady(clock()) {
		t.Fatal("home at 0% well before its scheduled reset (older record): ready")
	}
	pct.Store(int64(c.leaveLine(work)) - 10)
	if c.homeReady(clock()) {
		t.Fatal("home at 80% (just under the line): not a reset — wait")
	}
}

// Waiting for a reset with every account out: an early reset resumes the chat.
func TestWaitForResetResumesOnAnEarlyReset(t *testing.T) {
	var pct atomic.Int64
	pct.Store(100)
	scriptedAct, scriptedWait = "block-always", "3s"
	resetAt := clock().Add(96 * time.Hour)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		v := 100.0
		if a.Slot == work.Slot {
			v = float64(pct.Load())
		}
		return usage.Usage{SevenDay: usage.Window{Utilization: v, HasReset: true, ResetsAt: resetAt}}, nil
	}
	t.Cleanup(func() { scriptedAct, scriptedWait, scriptedUsage = "", "", nil })
	c := reactive()
	c.WaitForReset = true
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit},
			{0, after(150, func(string) { pct.Store(0) })},
			{0, when(launched(2), after(100, func(string) {}))}})
	if len(l) < 2 || l[1].ConfigDir != "/profiles/work" {
		t.Fatalf("work reset early: the waiting chat resumes on it, got %s", accounts(l))
	}
}

func TestStateLine(t *testing.T) {
	ts := clock().Add(48 * time.Hour)
	base := func() *chat {
		c := &chat{o: Options{Config: proactive(), Pool: []account.Account{work, personal}}, active: personal, mroot: t.TempDir()}
		c.o.Config.ReturnHome = "auto"
		return c
	}
	cases := map[string]struct {
		set  func(*chat)
		want string
	}{
		"home":      {func(c *chat) { c.active = work }, ""},
		"no record": {func(c *chat) {}, "no record of leaving"},
		"by hand":   {func(c *chat) { c.away = &away{since: clock(), sticky: true} }, "moved by hand"},
		"returning": {func(c *chat) { c.away = &away{since: clock()}; c.returning = true }, "going back to work"},
		"pending":   {func(c *chat) { c.away = &away{since: clock(), window: "weekly", resetsAt: ts} }, "goes back at work's weekly reset"},
		"overdue":   {func(c *chat) { c.away = &away{since: clock(), window: "weekly", resetsAt: clock().Add(-time.Hour)} }, "was due"},
		"held":      {func(c *chat) { c.active = work; c.holding = true }, "held at work's limit"},
	}
	for n, tc := range cases {
		c := base()
		tc.set(c)
		got := c.stateLine(clock())
		if (tc.want == "" && got != "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", n, got, tc.want)
		}
	}
}
