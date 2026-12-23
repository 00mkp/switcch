//go:build darwin

package supervise

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/notice"
)

// away records why a chat is off its home (launch) account, so it can go
// back once that account's limit has reset.
type away struct {
	window   string    // "5-hour" | "weekly" | "" — the limit it left for
	resetsAt time.Time // when that window resets (zero = unknown)
	since    time.Time // when it left (clock())
	sticky   bool      // a deliberate manual move: stays unless returnAfterManualMove
	left     float64   // home's usage when it left (0 = not recorded: older switcch)
}

// earlyResetDrop: within a window usage only ever goes up, so a reading this
// many points under where it was means the window was reset early (e.g. a
// limit reset granted mid-week: usage back to 0, the reset time unchanged).
const earlyResetDrop = 20.0

// earlyReset: a, which was at `left` (0 = unknown: its leave line) as of
// `since`, has a reading taken after that showing it reset before its
// scheduled reset `due` — far under where it was and under its leave line —
// and it hasn't refused a chat (a limit, or a model cap) lately. From `due`
// on, the scheduled-reset checks decide.
func (c *chat) earlyReset(a account.Account, left float64, since, due, now time.Time) bool {
	if due.IsZero() || !now.Before(due) || c.limitedFresh(a) {
		return false
	}
	u, readAt, err := usageFresh(a)
	if err != nil || !readAt.After(since) {
		return false
	}
	if left <= 0 {
		left = c.leaveLine(a)
	}
	if p := peakNow(u, now); p > left-earlyResetDrop || p >= c.leaveLine(a) {
		return false
	}
	t, ok := c.capped[a.Slot]
	return !ok || time.Since(t) >= limitedTTL
}

func (c *chat) home() account.Account { return c.o.Pool[0] }

// line is the usage level at which switcch considers an account full: the
// threshold when proactive, 100% when reactive.
func (c *chat) line() float64 {
	if c.o.Config.Trigger == "proactive" {
		return c.o.Config.Threshold
	}
	return 100
}

// lineFor is a's own usage line: its limit if set, else the global line.
func (c *chat) lineFor(a account.Account) float64 {
	if a.Limit > 0 {
		return a.Limit
	}
	return c.line()
}

// prepareFor is a's prepare margin (its own, else the global one).
func (c *chat) prepareFor(a account.Account) float64 {
	if a.Prepare != nil {
		return *a.Prepare
	}
	return c.o.Config.Prepare
}

// hasLine: a has a usage line switcch keeps it under (its own limit, or the
// threshold when proactive). Reactive accounts without a limit have none.
func (c *chat) hasLine(a account.Account) bool {
	return a.Limit > 0 || c.o.Config.Trigger == "proactive"
}

// leaveLine is where a's chats start moving (its line minus prepare); an
// account at/over it takes in no chats from other accounts. 100 = no line.
func (c *chat) leaveLine(a account.Account) float64 {
	if !c.hasLine(a) {
		return 100
	}
	return max(c.lineFor(a)-c.prepareFor(a), 1)
}

// overrunFor is how far past its line a running turn may take a (on=false:
// turns always finish).
func (c *chat) overrunFor(a account.Account) (float64, bool) {
	if !c.hasLine(a) {
		return 0, false
	}
	v := a.Overrun
	if v == "" {
		v = c.o.Config.TurnOverrun
	}
	return config.ParseOverrun(v)
}

// bindingWindow is the window of a that must reset before a has room again:
// the latest-resetting window at/over line; failing that (a just hit a limit
// but its cached reading is still under it), its fullest window with a reset
// still to come.
func (c *chat) bindingWindow(a account.Account, line float64) (time.Time, string) {
	if at, label := windowOf(a, line); !at.IsZero() {
		return at, label
	}
	u, err := usageOf(a)
	if err != nil {
		return time.Time{}, ""
	}
	var at time.Time
	label, top := "", -1.0
	if w := u.FiveHour; w.HasReset && w.ResetsAt.After(clock()) && w.Utilization > top {
		at, label, top = w.ResetsAt, "5-hour", w.Utilization
	}
	if w := u.SevenDay; w.HasReset && w.ResetsAt.After(clock()) && w.Utilization > top {
		at, label = w.ResetsAt, "weekly"
	}
	return at, label
}

// homeOverLine: the home account is full right now (over the line, or just
// hard-limited) — a move away from it then is a failover, not a whim.
func (c *chat) homeOverLine() bool {
	h := c.home()
	if c.limitedFresh(h) {
		return true
	}
	u, err := usageOf(h)
	return err == nil && peak(u) >= c.leaveLine(h)
}

// leaving returns the away record for a move about to happen if it takes the
// chat off its home account (nil otherwise). Call it when the move is decided —
// before Claude is stopped — so a reset in the meantime can't make the chat
// wait for the next window instead.
func (c *chat) leaving(m *move) *away {
	h := c.home()
	if c.active.Slot != h.Slot || m.to.Slot == h.Slot {
		return nil
	}
	at, label := c.bindingWindow(h, c.leaveLine(h))
	left := 0.0
	if u, err := usageOf(h); err == nil {
		left = peakNow(u, clock())
	}
	return &away{window: label, resetsAt: at, since: clock(), sticky: m.manual && !c.homeOverLine(), left: left}
}

// arrived updates the away record once the move is done.
func (c *chat) arrived(m *move, leave *away) {
	switch {
	case m.to.Slot == c.home().Slot:
		c.away = nil // home again (automatically, or the user moved it back)
	case leave != nil:
		c.away = leave
	}
}

// homeReady: the chat is away and its home account has room again — the
// limit it left for has reset (plus a grace for clock skew; with no known reset,
// it has been away at least limitedTTL), a reading taken after that reset shows
// home under the line, and home hasn't refused a chat since its reset.
// Checked when arming and again at the moment of the move.
func (c *chat) homeReady(now time.Time) bool {
	a := c.away
	if a == nil || c.o.Config.ReturnHome != "auto" || (a.sticky && !c.o.Config.ReturnAfterManualMove) {
		return false
	}
	if !c.failed[c.home().Slot] && c.earlyReset(c.home(), a.left, a.since, a.resetsAt, now) {
		return true // reset before its scheduled time
	}
	freshAfter := a.resetsAt
	if a.resetsAt.IsZero() {
		if now.Before(a.since.Add(limitedTTL)) {
			return false
		}
		freshAfter = a.since
	} else if now.Before(a.resetsAt.Add(resetGrace)) {
		return false
	}
	h := c.home()
	if c.failed[h.Slot] || c.limitedFresh(h) {
		return false
	}
	u, readAt, err := usageFresh(h)
	return err == nil && readAt.After(freshAfter) && peakNow(u, now) < c.leaveLine(h)
}

// checkReturn arms a chat that is away to go home once homeReady (checked at
// most once per usage poll). The move itself happens at a safe point (turn
// end or the next message), regardless of mode: returning only ever reduces
// use of the fallback.
func (c *chat) checkReturn(now time.Time) {
	if c.away == nil || c.returning || time.Since(c.lastHomeCheck) < usagePollInterval {
		return
	}
	c.lastHomeCheck = time.Now()
	if !c.homeReady(now) {
		return
	}
	c.returning = true
	c.armedTo, c.armedLim, c.armedAt = &c.o.Pool[0], 100, clock()
	_ = os.WriteFile(filepath.Join(c.sigDir, hooks.ArmedFile), []byte(name(c.home())), 0o600)
	c.writeLabel()
}

// returnText is the in-chat note for a return home.
func returnText(home account.Account, window string) string {
	if window == "" {
		return fmt.Sprintf("[switcch] %s has usage again — back on %s.", name(home), name(home))
	}
	return fmt.Sprintf("[switcch] %s's %s limit reset — back on %s.", name(home), window, name(home))
}

// announceReturn updates the one "N chats moved back" notification for this
// reset (same id, replaced in place).
func (c *chat) announceReturn(a *away) {
	if c.o.Config.Notify == "off" || a == nil {
		return
	}
	h := c.home()
	// One notification as chats start coming home (the first to move posts it).
	text := fmt.Sprintf("%s has usage again — its chats are moving back to %s.", name(h), name(h))
	if a.window != "" {
		text = fmt.Sprintf("%s's %s limit reset — its chats are moving back to %s.", name(h), a.window, name(h))
	}
	notice.Post(c.mroot, notice.Event{Key: fmt.Sprintf("returned:%d", h.Slot), Window: a.resetsAt, Text: text, Thread: name(h)}, send)
}

// stateLine says where the chat stands, for "switcch list": away from its
// home account (and whether and when it goes back), waiting for a reset,
// held at a limit. "" when it's simply on its home account.
func (c *chat) stateLine(now time.Time) string {
	h := c.home()
	var parts []string
	if c.active.Slot != h.Slot {
		a := c.away
		switch {
		case c.returning:
			parts = append(parts, fmt.Sprintf("going back to %s (at its next message, or when idle)", name(h)))
		case a == nil:
			parts = append(parts, fmt.Sprintf(`away from %s with no record of leaving: won't go back on its own (send "switcch move %s")`, name(h), name(h)))
		default:
			s := fmt.Sprintf("away from %s since %s", name(h), a.since.Local().Format("Mon 3:04 PM"))
			switch {
			case a.sticky && !c.o.Config.ReturnAfterManualMove:
				s += fmt.Sprintf(`, moved by hand: stays (send "switcch move %s" to go back)`, name(h))
			case c.o.Config.ReturnHome != "auto":
				s += ": stays (returnHome off)"
			case c.failed[h.Slot]:
				s += fmt.Sprintf(": stays (%s failed to start for this chat)", name(h))
			case a.resetsAt.IsZero():
				s += fmt.Sprintf(": goes back once %s has usage again", name(h))
			case now.Before(a.resetsAt):
				s += fmt.Sprintf(": goes back at %s's %s reset (%s) or an earlier one", name(h), cmp.Or(a.window, "limit"), a.resetsAt.Local().Format("Mon 3:04 PM"))
			default:
				s += fmt.Sprintf(": the %s reset it waited for was due %s — goes back once a fresh reading shows %s under %.0f%%", cmp.Or(a.window, "limit"), a.resetsAt.Local().Format("Mon 3:04 PM"), name(h), c.leaveLine(h))
			}
			parts = append(parts, s)
		}
	}
	if !c.waitUntil.IsZero() {
		parts = append(parts, fmt.Sprintf("waiting for %s's reset (%s)", name(c.waitFor), c.waitUntil.Local().Format("Mon 3:04 PM")))
	}
	if c.holding {
		parts = append(parts, fmt.Sprintf(`held at %s's limit (send "switcch use-reserve" to go on)`, name(c.active)))
	}
	return strings.Join(parts, "; ")
}

// writeState keeps the state file current (written only when it changes).
func (c *chat) writeState(now time.Time) {
	s := c.stateLine(now)
	if s == c.stateWritten && c.stateWritten != "" {
		return
	}
	p := filepath.Join(c.sigDir, hooks.StateFile)
	if s == "" {
		_ = os.Remove(p)
	} else {
		_ = os.WriteFile(p, []byte(s), 0o600)
	}
	c.stateWritten = s
}
