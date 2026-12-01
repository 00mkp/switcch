package supervise

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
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
	if c.active.Slot != c.home().Slot {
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

// release lifts the hold and delivers the held messages on to (nil: nothing
// to do — no messages, same account).
func (c *chat) release(to account.Account, returning bool) *move {
	// Arm first: from here a new message is intercepted (and carried) rather
	// than reaching a Claude about to be restarted.
	_ = os.WriteFile(filepath.Join(c.sigDir, hooks.ArmedFile), []byte(name(to)), 0o600)
	c.unhold()
	return c.deliver(to, returning, hooks.TakeHeld(c.sigDir))
}

func (c *chat) deliver(to account.Account, returning bool, prompts []string) *move {
	if len(prompts) == 0 && to.Slot == c.active.Slot {
		_ = os.Remove(filepath.Join(c.sigDir, hooks.ArmedFile))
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

// useReserve: the user typed "switcch use-reserve" in this chat.
func (c *chat) useReserve(now time.Time) *move {
	if !c.holding {
		notify("switcch", fmt.Sprintf("This chat isn't holding — %s is under its limit.", name(c.active)))
		return nil
	}
	at, _ := c.bindingWindow(c.active, c.active.Limit)
	if !at.After(now) {
		at = now.Add(limitedTTL)
	}
	c.reserveUntil = at
	return c.release(c.active, false)
}

// checkHold (once per usage poll) holds a chat whose account is at its own
// limit with nowhere to go, and lifts the hold once there's room again.
func (c *chat) checkHold(now time.Time, busy bool) *move {
	if !c.holding {
		// A message that slipped into the held list as a hold lifted.
		if ps := hooks.TakeHeld(c.sigDir); len(ps) > 0 {
			return c.deliver(c.active, false, ps)
		}
	}
	if time.Since(c.lastHoldCheck) < usagePollInterval {
		return nil
	}
	c.lastHoldCheck = time.Now()
	a := c.active
	if a.Limit <= 0 { // no limit (or cleared while running)
		if c.holding {
			return c.release(a, false)
		}
		return nil
	}
	u, err := usageOf(a)
	if err != nil {
		return nil
	}
	over := peak(u) >= a.Limit && now.After(c.reserveUntil)
	if !c.holding {
		if over && c.armedTo == nil && c.next(c.line()) == nil {
			c.hold()
		}
		return nil
	}
	if busy {
		return nil // a turn that started before the hold finishes first
	}
	switch {
	case !over:
		return c.release(a, false)
	case c.away != nil && c.homeReady(now):
		return c.release(c.home(), true)
	}
	if tgt := c.next(c.line()); tgt != nil {
		return c.release(*tgt, false)
	}
	return nil
}
