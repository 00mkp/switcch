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

func holding(d string) bool { return exists(filepath.Join(d, hooks.HoldFile)) }

func held(p string) func(string) { return func(d string) { _ = hooks.AppendHeld(d, p) } }

func useReserve(d string) {
	_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.UseReserve, SessionID: "sid-1"})
}

// reservedPersonal: personal, pinned, keeping a reserve above 90%.
func reservedPersonal() account.Account { p := personal; p.Limit = 90; return p }

// personalAt: personal's usage, changeable mid-test.
func personalAt(t *testing.T, pct *atomic.Int64) {
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: float64(pct.Load()), HasReset: true, ResetsAt: clock().Add(time.Hour)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
}

func TestHoldAtReserve(t *testing.T) {
	var sawHold bool
	var label string
	l, _, notes, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, func(d string) {
				sawHold = true
				b, _ := os.ReadFile(filepath.Join(d, hooks.LabelFile))
				label = string(b)
			})}, {0, held("please continue")}, {0, after(200, func(string) {})}})
	if !sawHold {
		t.Fatal("personal over its 90% limit with nowhere to go: the chat must hold")
	}
	if len(l) != 1 {
		t.Fatalf("a held message must not be sent while holding: %+v", l)
	}
	if !strings.Contains(label, "at limit") {
		t.Fatalf("status line label while holding: %q", label)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "switcch use-reserve") {
		t.Fatalf("one notification explaining the hold, got %q", notes)
	}
}

func TestUseReserveReleasesAndSendsInOrder(t *testing.T) {
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, held("a"))}, {0, held("b")}, {0, useReserve},
			{0, when(launched(2), after(300, func(string) {}))}})
	if len(l) < 2 {
		t.Fatalf("use-reserve must deliver the held messages, got %+v", l)
	}
	if sid, msg, ok := resumeOf(l[1].Args); !ok || sid != "sid-1" || msg != "a\n\nb" || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("held messages, in order, on the same chat and account: %v %s", l[1].Args, l[1].ConfigDir)
	}
	if len(l) != 2 {
		t.Fatalf("after use-reserve the chat stays released until the reset: %+v", l)
	}
}

func TestHoldLiftsAtReset(t *testing.T) {
	var pct atomic.Int64
	pct.Store(91)
	personalAt(t, &pct)
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, nil,
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, held("go on"))}, {0, func(string) { pct.Store(5) }},
			{0, when(launched(2), func(string) {})}})
	if len(l) != 2 {
		t.Fatalf("at the reset the hold lifts and the held message is sent: %+v", l)
	}
	if _, msg, ok := resumeOf(l[1].Args); !ok || msg != "go on" {
		t.Fatalf("held message: %v", l[1].Args)
	}
}

func TestHoldLiftsAtResetNothingHeld(t *testing.T) {
	var pct atomic.Int64
	pct.Store(91)
	personalAt(t, &pct)
	var lifted bool
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, nil,
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, when(holding, func(string) { pct.Store(5) })},
			{0, when(func(d string) bool { return !holding(d) }, func(string) { lifted = true })},
			{0, after(200, func(string) {})}})
	if !lifted || len(l) != 1 {
		t.Fatalf("nothing held: the hold just lifts, no restart (lifted=%v, %d launches)", lifted, len(l))
	}
}

func TestNoHoldWithoutAccountLimit(t *testing.T) {
	// The global threshold alone never holds a pinned chat (unchanged behaviour).
	var sawHold bool
	scripted(t, proactive(), []account.Account{personal}, map[int]float64{2: 99},
		[]step{{10 * time.Millisecond, busy}, {20 * time.Millisecond, stopped},
			{0, after(300, func(d string) { sawHold = holding(d) })}})
	if sawHold {
		t.Fatal("no account limit: no hold")
	}
}

func TestHeldWorkChatGoesWhereThereIsRoom(t *testing.T) {
	// work (limit 95) full, personal over its reserve: the work chat holds.
	// Once personal resets, it continues there with its held message.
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
			{0, when(holding, held("next"))}, {0, func(string) { pPct.Store(10) }},
			{0, when(launched(2), after(100, func(string) {}))}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("the held work chat continues on personal once it has room: %+v", l)
	}
	if _, msg, ok := resumeOf(l[1].Args); !ok || !strings.HasSuffix(msg, "next") {
		t.Fatalf("held message carried: %v", l[1].Args)
	}
}

// use-reserve sent before the chat is held (before its first message, or
// before the hold check got to it) still gives the chat the reserve: it's
// never held, and its next message goes through.
func TestUseReserveBeforeTheHold(t *testing.T) {
	var readable atomic.Bool // a just-started chat: usage not read yet
	scriptedUsage = func(account.Account) (usage.Usage, error) {
		if !readable.Load() {
			return usage.Usage{}, os.ErrNotExist
		}
		return usage.Usage{SevenDay: usage.Window{Utilization: 91, HasReset: true, ResetsAt: clock().Add(48 * time.Hour)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
	var everHeld bool
	l, _, notes, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, nil,
		[]step{{0, useReserve}, {20 * time.Millisecond, func(string) { readable.Store(true) }},
			{0, after(200, func(d string) { everHeld = holding(d) })}})
	if everHeld {
		t.Fatal("use-reserve first: the chat must not be held afterwards")
	}
	if len(l) != 1 {
		t.Fatalf("nothing held, nothing to deliver: no restart, got %+v", l)
	}
	if s := strings.Join(notes, "\n"); strings.Contains(s, "isn't being held") || !strings.Contains(s, "reserve") {
		t.Fatalf("says the chat now has the reserve: %q", notes)
	}
}

// Ahead of the limit: use-reserve is remembered until the reset.
func TestUseReserveAheadOfTheLimit(t *testing.T) {
	var pct atomic.Int64
	pct.Store(50)
	personalAt(t, &pct)
	var everHeld bool
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, nil,
		[]step{{0, useReserve}, {20 * time.Millisecond, func(string) { pct.Store(95) }},
			{0, after(200, func(d string) { everHeld = holding(d) })}})
	if everHeld || len(l) != 1 {
		t.Fatalf("reserve granted ahead of the limit: never held (held=%v, launches %d)", everHeld, len(l))
	}
}
