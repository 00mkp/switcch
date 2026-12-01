//go:build darwin

package supervise

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/usage"
)

// workResetsAt3m: work is full (5-hour window, resets at +3 fake minutes)
// until the reset, then at `after` %; personal has room.
func workResetsAt3m(t *testing.T, after float64) {
	t.Helper()
	scriptedAct = "block-always" // every relaunched Claude keeps running
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		if a.Slot != work.Slot {
			return usage.Usage{FiveHour: usage.Window{Utilization: 10}}, nil
		}
		reset := scriptStart.Add(3 * time.Minute)
		if clock().Before(reset) {
			return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: reset}}, nil
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: after, HasReset: true, ResetsAt: reset.Add(5 * time.Hour)}}, nil
	}
	t.Cleanup(func() { scriptedAct, scriptedUsage, scriptedArgs = "", nil, nil })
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

func TestReturnHomeAfterReset(t *testing.T) {
	workResetsAt3m(t, 10)
	l, _, notes, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit}, {400 * time.Millisecond, stopped}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("out on the limit, back after the reset: %s", accounts(l))
	}
	sid, msg, ok := resumeOf(l[2].Args)
	if !ok || sid != "sid-1" || msg != "[switcch] work's 5-hour limit reset — back on work." {
		t.Fatalf("same conversation, with a note: %q", l[2].Args)
	}
	found := false
	for _, n := range notes {
		found = found || n == "work's 5-hour limit reset — 1 chat moved back to work."
	}
	if !found {
		t.Fatalf("one 'moved back' notification expected, got %q", notes)
	}
}

func TestReturnHomeWaitsForUsage(t *testing.T) {
	workResetsAt3m(t, 95) // the reset time passed, but work is still over 90%
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit}, {400 * time.Millisecond, stopped}})
	if accounts(l) != "work,personal" {
		t.Fatalf("must not return while work is still over the line: %s", accounts(l))
	}
}

func TestReturnHomeDoesNotFlap(t *testing.T) {
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit}, {400 * time.Millisecond, stopped},
			{150 * time.Millisecond, hardLimit}, // back on work, refused again
			{250 * time.Millisecond, stopped}})
	if accounts(l) != "work,personal,work,personal" {
		t.Fatalf("after bouncing off work again, stay on personal: %s", accounts(l))
	}
}

func TestManualMoveSticky(t *testing.T) {
	workResetsAt3m(t, 10)
	scriptedUsage = func(account.Account) (usage.Usage, error) { // work has plenty left
		return usage.Usage{FiveHour: usage.Window{Utilization: 20}}, nil
	}
	scriptedArgs = []string{"--resume", "sid-1"}
	steps := []step{{10 * time.Millisecond, moveCmd("personal")}, {250 * time.Millisecond, stopped}}
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, nil, steps)
	if accounts(l) != "work,personal" {
		t.Fatalf("a deliberate move stays put: %s", accounts(l))
	}
	c := proactive()
	c.ReturnAfterManualMove = true
	l, _, _, _ = scripted(t, c, []account.Account{work, personal}, nil, steps)
	if accounts(l) != "work,personal,work" {
		t.Fatalf("returnAfterManualMove: it goes home too: %s", accounts(l))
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
		[]step{{10 * time.Millisecond, moveCmd("")}, {400 * time.Millisecond, stopped}})
	if accounts(l) != "work,personal,work" {
		t.Fatalf("advisory: a move away from the limit comes back after the reset: %s", accounts(l))
	}
}

func TestReturnCarriesTypedPrompt(t *testing.T) {
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit}, {400 * time.Millisecond, typed("hello there")}})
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
		[]step{{10 * time.Millisecond, hardLimit}, {400 * time.Millisecond, stopped}})
	if accounts(l) != "work,personal" {
		t.Fatalf("returnHome off: stays on personal: %s", accounts(l))
	}
}

func TestReturnHomeNotAfterAnotherLimit(t *testing.T) {
	// While this chat is away, another chat on work is refused again: work isn't
	// really free, whatever the (cached) reading says after the reset.
	workResetsAt3m(t, 10)
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, hardLimit},
			{90 * time.Millisecond, func(d string) { markLimited(filepath.Dir(d), work) }},
			{300 * time.Millisecond, stopped}})
	if accounts(l) != "work,personal" {
		t.Fatalf("work was refused again since the chat left: stay away: %s", accounts(l))
	}
}
