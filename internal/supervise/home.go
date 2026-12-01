//go:build darwin

package supervise

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/notice"
)

// away records why a chat is off its home (launch) account, so it can go
// back once that account's limit has reset.
type away struct {
	window   string    // "5-hour" | "weekly" | "" — the limit it left for
	resetsAt time.Time // when that window resets (zero = unknown)
	since    time.Time // when it left (wall clock)
	sticky   bool      // a deliberate manual move: stays unless returnAfterManualMove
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
	if limitedRecently(c.mroot, h) {
		return true
	}
	u, err := usageOf(h)
	return err == nil && peak(u) >= c.line()
}

// noteMove updates the away record for a move about to happen (c.active is
// still the account being left).
func (c *chat) noteMove(m *move) {
	h := c.home()
	switch {
	case m.to.Slot == h.Slot:
		c.away = nil // home again (automatically, or the user moved it back)
	case c.active.Slot == h.Slot:
		at, label := c.bindingWindow(h, c.line())
		c.away = &away{window: label, resetsAt: at, since: time.Now(), sticky: m.manual && !c.homeOverLine()}
	}
}

// limitedSince: another hard limit on a was seen after t.
func (c *chat) limitedSince(a account.Account, t time.Time) bool {
	fi, err := os.Stat(limitedMarker(c.mroot, a))
	return err == nil && fi.ModTime().After(t)
}

// checkReturn arms a chat that is away to go home once the limit it left for
// has reset: the reset time has passed (plus a grace for clock skew), a fresh
// reading shows home under the line, and home hasn't been refused again since
// the chat left. The move itself happens at a safe point (turn end or the
// next message), regardless of mode: returning only ever reduces use of the
// fallback.
func (c *chat) checkReturn(now time.Time) {
	a := c.away
	if a == nil || c.returning || c.o.Config.ReturnHome != "auto" || (a.sticky && !c.o.Config.ReturnAfterManualMove) {
		return
	}
	if time.Since(c.lastHomeCheck) < usagePollInterval {
		return
	}
	c.lastHomeCheck = time.Now()
	if !a.resetsAt.IsZero() && now.Before(a.resetsAt.Add(resetGrace)) {
		return
	}
	h := c.home()
	if c.failed[h.Slot] || c.limitedSince(h, a.since) {
		return
	}
	if u, err := usageOf(h); err != nil || peak(u) >= c.line() {
		return
	}
	c.returning = true
	c.armedTo, c.armedLim = &c.o.Pool[0], 100
	_ = os.WriteFile(filepath.Join(c.sigDir, hooks.ArmedFile), []byte(name(h)), 0o600)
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
	key := fmt.Sprintf("returned:%d", h.Slot)
	n := notice.Bump(c.mroot, key, a.resetsAt)
	text := fmt.Sprintf("%s has usage again — %s moved back to %s.", name(h), chats(n), name(h))
	if a.window != "" {
		text = fmt.Sprintf("%s's %s limit reset — %s moved back to %s.", name(h), a.window, chats(n), name(h))
	}
	send("switcch", text, key, name(h))
}
