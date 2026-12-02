//go:build darwin

package supervise

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/notice"
	"github.com/00mkp/switcch/internal/notifier"
	"github.com/00mkp/switcch/internal/session"
	"github.com/00mkp/switcch/internal/usage"
)

// Seams.
var (
	// usageFresh is an account's usage and when that reading was taken (the
	// shared cache can serve readings minutes old).
	usageFresh = func(a account.Account) (usage.Usage, time.Time, error) {
		return usage.Cached(context.Background(), a)
	}
	// send is the one path to the user's notifications (title, body, id, thread).
	send = notifier.Post
	// chatsOn counts the running switcch chats on an account (slot).
	chatsOn = func(slot int) int {
		l, _ := session.List()
		n := 0
		for _, s := range l {
			if s.Slot == slot {
				n++
			}
		}
		return n
	}
)

// chats renders "1 chat" / "3 chats".
func chats(n int) string {
	if n == 1 {
		return "1 chat"
	}
	return strconv.Itoa(n) + " chats"
}

// windowOf is the usage window of a that is at/over line — the one that has
// to reset before a has room again — as its reset time and a label ("5-hour",
// "weekly"). Zero time when unknown or nothing is over the line.
func windowOf(a account.Account, line float64) (time.Time, string) {
	u, err := usageOf(a)
	if err != nil {
		return time.Time{}, ""
	}
	var at time.Time
	label := ""
	for _, w := range []struct {
		w     usage.Window
		label string
	}{{u.FiveHour, "5-hour"}, {u.SevenDay, "weekly"}} {
		if w.w.Utilization >= line && w.w.HasReset && w.w.ResetsAt.After(clock()) && w.w.ResetsAt.After(at) {
			at, label = w.w.ResetsAt, w.label
		}
	}
	return at, label
}

// announce tells the user about an account event once, however many chats
// notice it (kinds: "threshold", "limit"). Respects the notify setting:
// "threshold" only with notify=all; nothing with notify=off.
func (c *chat) announce(kind string, a account.Account, window time.Time, text string) {
	switch c.o.Config.Notify {
	case "off":
		return
	case "limits":
		if kind == "threshold" {
			return
		}
	}
	notice.Post(c.mroot, notice.Event{
		Key:    fmt.Sprintf("%s:%d", kind, a.Slot),
		Window: window,
		Text:   text,
		Thread: name(a),
	}, send)
}

// announceMove: one notification when chats start moving off a full account
// (the first chat to move posts it; the rest don't — macOS shows a new banner
// for every post, even one that replaces the last).
func (c *chat) announceMove(from, to account.Account, window time.Time, early bool) {
	if c.o.Config.Notify == "off" {
		return
	}
	state := "is full"
	if early {
		state = "is near its limit" // its prepare zone
	}
	notice.Post(c.mroot, notice.Event{
		Key:    fmt.Sprintf("moved:%d:%d", from.Slot, to.Slot),
		Window: window,
		Text:   fmt.Sprintf("%s %s — its chats are continuing on %s (same conversations).", name(from), state, name(to)),
		Thread: name(from),
	}, send)
}

// reportSettle: how long a count (chats updated by an install) must stay the
// same before its one notification goes out.
var (
	reportSettle = 90 * time.Second
	reportEvery  = 5 * time.Second // how often pending counts are checked
)

// pendingReport is a count this chat contributed to, waiting to be reported
// once — by whichever chat sees it settle first.
type pendingReport struct {
	key    string
	window time.Time
	last   int
	since  time.Time
	text   func(n int) string
	thread string
}

// flushReports (every few seconds) posts each settled count once.
func (c *chat) flushReports() {
	if len(c.reports) == 0 || time.Since(c.lastReportCheck) < reportEvery {
		return
	}
	c.lastReportCheck = time.Now()
	keep := c.reports[:0]
	for _, r := range c.reports {
		n := notice.Count(c.mroot, r.key, r.window)
		switch {
		case n != r.last:
			r.last, r.since = n, time.Now()
			keep = append(keep, r)
		case time.Since(r.since) >= reportSettle:
			notice.Post(c.mroot, notice.Event{Key: "report:" + r.key, Window: r.window, Text: r.text(n), Thread: r.thread}, send)
		default:
			keep = append(keep, r)
		}
	}
	c.reports = keep
}
