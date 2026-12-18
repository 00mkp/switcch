package supervise

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/usage"
)

// The reserve: an account with its own limit that a chat can't leave (pinned,
// or every other account is full too) holds the chat's new messages there
// instead of spending past the limit. Running turns always finish; held
// messages are kept and sent, in order, when the hold lifts — at the reset,
// when another account has room, or on "switcch use-reserve".

// writeLabel is the status line's account label: "work", "personal (from
// work)", plus " (at limit)" while holding.
func (c *chat) writeLabel() {
	label := name(c.active)
	switch {
	case c.armedTo != nil && c.armedTo.Slot != c.active.Slot:
		label += " → " + name(*c.armedTo) // waiting to move there
	case c.active.Slot != c.home().Slot:
		label += " (from " + name(c.home()) + ")"
	}
	if c.holding {
		label += " (at limit)"
	}
	_ = os.WriteFile(filepath.Join(c.sigDir, hooks.LabelFile), []byte(label), 0o600)
}

func (c *chat) hold() {
	c.holding = true
	_ = os.WriteFile(filepath.Join(c.sigDir, hooks.HoldFile), []byte(name(c.active)), 0o600)
	c.writeLabel()
	a := c.active
	win, _ := c.bindingWindow(a, a.Limit)
	c.announce("reserve", a, win, fmt.Sprintf(`%s reached its %.0f%% limit — chats on it hold new messages and send them when it resets. To keep going in one chat, send "switcch use-reserve" there.`, name(a), a.Limit))
}

func (c *chat) unhold() {
	c.holding = false
	_ = os.Remove(filepath.Join(c.sigDir, hooks.HoldFile))
	c.writeLabel()
}

// pastOwnLimit: a has its own limit and a current reading at/over it — a
// window whose reset has already passed doesn't count (a stale reading must not
// hold a chat past the reset) — and this chat hasn't been given a's reserve.
func (c *chat) pastOwnLimit(a account.Account, now time.Time) bool {
	if a.Limit <= 0 || (c.reserveSlot == a.Slot && !c.reserveOpen && now.Before(c.reserveUntil)) {
		return false
	}
	u, err := usageOf(a)
	if err != nil {
		return false
	}
	if c.reserveSlot == a.Slot && c.reserveOpen { // use-reserve before usage could be read: until this reset
		if at, _ := c.bindingWindow(a, a.Limit); at.After(now) {
			c.reserveUntil, c.reserveOpen = at, false
		} else {
			c.reserveUntil, c.reserveOpen = now.Add(limitedTTL), false
		}
		return false
	}
	for _, w := range []usage.Window{u.FiveHour, u.SevenDay} {
		if w.Utilization >= a.Limit && !(w.HasReset && !w.ResetsAt.After(now)) {
			return true
		}
	}
	return false
}

// release lifts the hold and delivers the held messages on to. With nothing
// held, a chat bound elsewhere is armed instead, so it moves at its next
// message rather than starting a turn nobody asked for.
func (c *chat) release(to account.Account, returning bool) *move {
	// Arm first: from here a new message is intercepted (and carried) rather
	// than reaching a Claude about to be restarted.
	_ = os.WriteFile(filepath.Join(c.sigDir, hooks.ArmedFile), []byte(name(to)), 0o600)
	c.unhold()
	ps, sid := hooks.TakeHeldSession(c.sigDir)
	c.sid = cmp.Or(sid, c.sid)
	if len(ps) == 0 && to.Slot != c.active.Slot {
		for i := range c.o.Pool {
			if c.o.Pool[i].Slot == to.Slot {
				c.armedTo, c.armedLim, c.armedAt = &c.o.Pool[i], soft, clock()
			}
		}
		c.returning = returning
		c.writeLabel()
		return nil
	}
	return c.deliver(to, returning, ps)
}

func (c *chat) deliver(to account.Account, returning bool, prompts []string) *move {
	if len(prompts) == 0 && to.Slot == c.active.Slot {
		if c.armedTo == nil && !c.returning {
			_ = os.Remove(filepath.Join(c.sigDir, hooks.ArmedFile))
		}
		return nil
	}
	m := &move{to: to, limit: c.line(), fresh: !c.hasConversation}
	if returning {
		c.returning = true
	}
	if len(prompts) > 0 {
		m.prompt, m.hasPrompt = strings.Join(prompts, "\n\n"), true
	}
	return m
}

// useReserve: the user typed "switcch use-reserve" in this chat. The chat may
// use its account past its limit until the reset — whether it's held already
// or not yet (sent ahead of the limit, or before the hold reached it).
func (c *chat) useReserve(now time.Time, busy bool) *move {
	a := c.active
	if a.Limit <= 0 {
		notify("switcch", fmt.Sprintf("%s has no limit set (switcch limit), so there's no reserve to use.", name(a)))
		return nil
	}
	at, label := c.bindingWindow(a, a.Limit)
	c.reserveSlot, c.reserveUntil, c.reserveOpen = a.Slot, at, !at.After(now) // open: set once usage is read
	if !c.holding {
		until := "its next reset"
		if !c.reserveOpen {
			until = "the " + label + " reset (" + at.Local().Format("Mon 3:04 PM") + ")"
		}
		notify("switcch", fmt.Sprintf("This chat can use %s's reserve (past its %.0f%% limit) until %s.", name(a), a.Limit, until))
		return nil
	}
	if busy || c.backgroundWork() {
		c.unhold() // the held messages follow once the running work is done
		return nil
	}
	return c.release(c.active, false)
}

// checkHold (once per usage poll) holds a chat whose account is at its own
// limit with nowhere to go, and lifts the hold once there's room again.
func (c *chat) checkHold(now time.Time, busy bool) *move {
	safe := !busy && !c.backgroundWork()
	if !c.holding && safe {
		// Messages left in the held list (use-reserve mid-turn, or one that
		// slipped in as a hold lifted).
		if ps, sid := hooks.TakeHeldSession(c.sigDir); len(ps) > 0 {
			c.sid = cmp.Or(sid, c.sid)
			return c.deliver(c.active, false, ps)
		}
	}
	if time.Since(c.lastHoldCheck) < c.pollEvery() {
		return nil
	}
	c.lastHoldCheck = time.Now()
	a := c.active
	over := c.pastOwnLimit(a, now)
	if !c.holding {
		if over && c.armedTo == nil && c.next(soft) == nil {
			c.hold()
		}
		return nil
	}
	if !safe {
		return nil // a turn (or background work) that started before the hold finishes first
	}
	switch {
	case !over: // reset, limit raised or cleared
		return c.release(a, false)
	case c.away != nil && c.homeReady(now):
		return c.release(c.home(), true)
	}
	if c.o.Config.Mode != "advisory" { // advisory: the user moves it ("switcch move")
		if tgt := c.next(soft); tgt != nil {
			return c.release(*tgt, false)
		}
	}
	return nil
}

// printHeld shows messages still held when the chat ends, so none is lost.
func printHeld(sigDir string) {
	ps := slices.DeleteFunc(hooks.TakeHeld(sigDir), func(p string) bool { return strings.HasPrefix(p, "[switcch] ") })
	if len(ps) > 0 {
		fmt.Fprintf(stderr, "\nswitcch: these messages were held (the account was at its limit) and not sent:\n\n%s\n\n", strings.Join(ps, "\n\n"))
	}
}

// checkCut (turnOverrun): a running turn that has taken its account past its
// line plus the allowed margin is stopped — and the conversation continues on
// an account with room, told to pick up where it left off. With nowhere to go
// (or in advisory mode) an account with its own limit holds the chat instead.
func (c *chat) checkCut(now time.Time, busy bool) *move {
	// (A hold only stops new messages: a turn already running past the line is
	// stopped here too.)
	if !busy || c.sid == "" || time.Since(c.lastCutCheck) < c.pollEvery() {
		return nil
	}
	c.lastCutCheck = time.Now()
	a := c.active
	margin, on := c.overrunFor(a)
	if !on || (c.reserveSlot == a.Slot && now.Before(c.reserveUntil)) {
		return nil
	}
	u, err := usageOf(a)
	if err != nil {
		return nil
	}
	c.setHot(u)
	line := c.lineFor(a)
	if peakNow(u, now) < line+margin {
		return nil
	}
	note := fmt.Sprintf("[switcch] Your last turn was stopped at %s's %g%% limit — continue where you left off.", name(a), line)
	if c.o.Config.Mode != "advisory" {
		if tgt := c.next(soft); tgt != nil {
			return &move{to: *tgt, limit: soft, prompt: note, hasPrompt: true, cut: true}
		}
	}
	if a.Limit > 0 {
		return &move{to: a, limit: soft, quiet: true, holdNote: note, cut: true}
	}
	return nil // no limit of its own to hold at: the turn finishes
}
