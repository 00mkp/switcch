// Package notice makes a notification about an account go out once, however
// many switcch chats notice the same thing: every supervisor records what it
// announced in one locked state file in the runtime dir, keyed by event and by
// the usage window the event belongs to.
package notice

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Event is one thing worth telling the user about an account.
type Event struct {
	Key    string    // e.g. "limit:2" — what happened, to which account
	Window time.Time // reset time of the usage window it belongs to (zero = unknown)
	Text   string
	ID     string // notification identifier: a later post with the same ID replaces it ("" = unique)
	Thread string // grouping in Notification Center (the account)
}

type entry struct {
	Window time.Time `json:"window"`
	At     time.Time `json:"at"`
	Count  int       `json:"count,omitempty"`
}

var now = time.Now

const (
	unknownWindowTTL = 5 * time.Hour      // an event with no known reset counts once per 5h
	keepFor          = 8 * 24 * time.Hour // entries older than this are pruned
)

// Post sends e unless it was already announced for the same window, and records
// it. It returns whether it sent. Any trouble with the state file errs on the
// side of notifying (a duplicate beats silence).
func Post(root string, e Event, send func(title, body, id, thread string)) bool {
	posted := false
	err := update(root, func(m map[string]entry) bool {
		if old, ok := m[e.Key]; ok && same(old, e.Window) {
			return false
		}
		m[e.Key] = entry{Window: e.Window, At: now()}
		posted = true
		return true
	})
	if err != nil {
		posted = true // couldn't coordinate: tell the user anyway
	}
	if posted {
		send("switcch", e.Text, e.ID, e.Thread)
	}
	return posted
}

// Bump adds one to key's counter for window (restarting for a new window) and
// returns the new count — e.g. how many chats moved in this window.
func Bump(root, key string, window time.Time) int {
	n := 1
	_ = update(root, func(m map[string]entry) bool {
		old, ok := m[key]
		if ok && same(old, window) {
			n = old.Count + 1
		}
		m[key] = entry{Window: window, At: now(), Count: n}
		return true
	})
	return n
}

// Count returns key's counter for window (0 if none).
func Count(root, key string, window time.Time) int {
	n := 0
	_ = update(root, func(m map[string]entry) bool {
		if old, ok := m[key]; ok && same(old, window) {
			n = old.Count
		}
		return false
	})
	return n
}

func same(old entry, window time.Time) bool {
	if window.IsZero() || old.Window.IsZero() {
		return window.IsZero() && old.Window.IsZero() && now().Sub(old.At) < unknownWindowTTL
	}
	// The same window, read at different times: the reported reset moves by
	// microseconds to seconds between readings.
	d := old.Window.Sub(window)
	return d < sameWindow && d > -sameWindow
}

// sameWindow: resets this close together belong to one usage window.
const sameWindow = 10 * time.Minute

// update runs fn on the state under the lock; fn returns whether to save.
func update(root string, fn func(map[string]entry) bool) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(root, "notices.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)

	path := filepath.Join(root, "notices.json")
	m := map[string]entry{}
	if b, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(b, &m) != nil {
			m = map[string]entry{} // corrupt: start over
		}
	}
	if !fn(m) {
		return nil
	}
	for k, v := range m {
		if now().Sub(v.At) > keepFor {
			delete(m, k)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, ".notices-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	return os.Rename(tmp.Name(), path)
}
