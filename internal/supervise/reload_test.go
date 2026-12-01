//go:build darwin

package supervise

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
)

// reloadAfter: the settings file "changes" once flip is set, to cfg/pool.
func reloadAfter(flip *atomic.Bool, cfg config.Config, pool []account.Account, err error) func() (config.Config, []account.Account, bool, error) {
	done := false
	return func() (config.Config, []account.Account, bool, error) {
		if !flip.Load() || done {
			return config.Config{}, nil, false, nil
		}
		done = true
		return cfg, pool, true, err
	}
}

func setFlag(f *atomic.Bool) func(string) { return func(string) { f.Store(true) } }

func TestReloadAppliesMode(t *testing.T) {
	// An advisory chat; the user switches to auto while it runs; then a hard
	// limit moves it.
	var flip atomic.Bool
	auto := reactive()
	scriptedReload = reloadAfter(&flip, auto, []account.Account{work, personal}, nil)
	t.Cleanup(func() { scriptedReload = nil })
	c := reactive()
	c.Mode = "advisory"
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, setFlag(&flip)}, {100 * time.Millisecond, hardLimit}})
	if accounts(l) != "work,personal" {
		t.Fatalf("mode change picked up without a restart: %s", accounts(l))
	}
}

func TestReloadAddsFallback(t *testing.T) {
	// A pinned chat; the user adds a fallback for work while it runs.
	var flip atomic.Bool
	scriptedReload = reloadAfter(&flip, reactive(), []account.Account{work, personal}, nil)
	t.Cleanup(func() { scriptedReload = nil })
	l, _, _, _ := scripted(t, reactive(), []account.Account{work}, nil,
		[]step{{10 * time.Millisecond, setFlag(&flip)}, {100 * time.Millisecond, hardLimit}})
	if accounts(l) != "work,personal" {
		t.Fatalf("a fallback added while running is used: %s", accounts(l))
	}
}

func TestReloadKeepsLastGood(t *testing.T) {
	// The file is mid-write / invalid: keep the settings the chat has (auto).
	var flip atomic.Bool
	bad := reactive()
	bad.Mode = "advisory"
	scriptedReload = reloadAfter(&flip, bad, []account.Account{work, personal}, errors.New("config.json: unexpected end of JSON input"))
	t.Cleanup(func() { scriptedReload = nil })
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, setFlag(&flip)}, {100 * time.Millisecond, hardLimit}})
	if accounts(l) != "work,personal" {
		t.Fatalf("an unreadable settings file must not change anything: %s", accounts(l))
	}
}

func TestReloadPoolWhileAway(t *testing.T) {
	// Away on personal, the user clears work's fallback: the chat stays where
	// it is (no panic, no move).
	workResetsAt3m(t, 100) // work stays full
	var flip atomic.Bool
	scriptedReload = reloadAfter(&flip, reactive(), []account.Account{work}, nil)
	t.Cleanup(func() { scriptedReload = nil })
	l, _, _, _ := scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)}, {0, when(launched(2), setFlag(&flip))}, {0, after(150, stopped)}})
	if accounts(l) != "work,personal" {
		t.Fatalf("a fallback change while away leaves the chat where it is: %s", accounts(l))
	}
}

func TestLabelFollowsTheChat(t *testing.T) {
	workResetsAt3m(t, 100)
	var atStart, afterMove string
	read := func(dst *string) func(string) {
		return func(d string) { b, _ := os.ReadFile(filepath.Join(d, hooks.LabelFile)); *dst = string(b) }
	}
	scripted(t, reactive(), []account.Account{work, personal}, nil,
		[]step{{0, read(&atStart)}, {10 * time.Millisecond, first(hardLimit)}, {0, when(launched(2), after(50, read(&afterMove)))}})
	if atStart != "work" || afterMove != "personal (from work)" {
		t.Fatalf("label: %q then %q", atStart, afterMove)
	}
}
