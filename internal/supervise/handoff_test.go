//go:build darwin

package supervise

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
)

// installed sets up a fake installed switcch for hot-upgrade tests; replace()
// installs a "new version" over it (as go install does: new file, renamed in).
func installed(t *testing.T, schema int) (replace func(string)) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "switcch")
	_ = os.WriteFile(exe, []byte("v1"), 0o755)
	o1, o2 := scriptedExe, schemaOf
	t.Cleanup(func() { scriptedExe, schemaOf = o1, o2; scriptedHandoffs.Store(0) })
	scriptedExe = exe
	scriptedHandoffs.Store(0)
	schemaOf = func(string) (int, error) { return schema, nil }
	return func(string) {
		tmp := exe + ".new"
		_ = os.WriteFile(tmp, []byte("v2"), 0o755)
		_ = os.Rename(tmp, exe)
	}
}

func handedOver(n int32) func(string) bool {
	return func(string) bool { return scriptedHandoffs.Load() >= n }
}

func TestHotUpgradeKeepsClaudeRunning(t *testing.T) {
	replace := installed(t, StateSchema)
	l, _, notes, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 50},
		[]step{{10 * time.Millisecond, busy}, {10 * time.Millisecond, stopped}, {0, replace},
			{0, when(handedOver(1), first(hardLimit))}, {0, when(launched(2), after(50, func(string) {}))}})
	if scriptedHandoffs.Load() != 1 {
		t.Fatalf("one hot upgrade expected, got %d", scriptedHandoffs.Load())
	}
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("Claude kept running through the upgrade (one launch), and the new switcch still moves it: %+v", l)
	}
	if sid, _, ok := resumeOf(l[1].Args); !ok || sid != "sid-1" {
		t.Fatalf("the adopted chat keeps its session: %v", l[1].Args)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "updated") {
		t.Fatalf("one notification about the in-place update: %q", notes)
	}
}

func TestHandoffKeepsHoldAndHeldMessages(t *testing.T) {
	replace := installed(t, StateSchema)
	before := -1
	l, _, _, _ := scripted(t, proactive(), []account.Account{reservedPersonal()}, map[int]float64{2: 91},
		[]step{{10 * time.Millisecond, busy}, {10 * time.Millisecond, stopped},
			{0, when(holding, held("kept across the upgrade"))}, {0, replace},
			{0, when(handedOver(1), after(150, func(d string) { before = countLines(scriptedLog); useReserve(d) }))},
			{0, when(launched(2), after(50, func(string) {}))}})
	if before != 1 {
		t.Fatalf("still holding after the upgrade: nothing sent before use-reserve (launches then: %d)", before)
	}
	if scriptedHandoffs.Load() != 1 || len(l) != 2 {
		t.Fatalf("handoffs=%d launches=%+v", scriptedHandoffs.Load(), l)
	}
	if sid, msg, ok := resumeOf(l[1].Args); !ok || sid != "sid-1" || msg != "kept across the upgrade" {
		t.Fatalf("hold + held message survive the upgrade: %v", l[1].Args)
	}
}

func TestNoHandoffWhileATurnRuns(t *testing.T) {
	replace := installed(t, StateSchema)
	var duringTurn int32 = -1
	scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 50},
		[]step{{10 * time.Millisecond, busy}, {0, replace},
			{0, after(150, func(string) { duringTurn = scriptedHandoffs.Load() })}, {0, stopped},
			{0, when(handedOver(1), func(string) {})}})
	if duringTurn != 0 {
		t.Fatalf("no handoff while a turn runs, got %d", duringTurn)
	}
	if scriptedHandoffs.Load() != 1 {
		t.Fatal("the handoff happens once the turn ends")
	}
}

func TestNoHandoffToIncompatibleSwitcch(t *testing.T) {
	replace := installed(t, StateSchema-1)
	_, _, notes, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 50},
		[]step{{10 * time.Millisecond, busy}, {10 * time.Millisecond, stopped}, {0, replace}, {0, after(200, func(string) {})}})
	if scriptedHandoffs.Load() != 0 {
		t.Fatal("a switcch that can't read this state must not take over")
	}
	n := strings.Count(strings.Join(notes, "\n"), "restart")
	if n != 1 {
		t.Fatalf("one notification to restart the chat, got %d: %q", n, notes)
	}
}

// Every field of chat is either carried across a hot upgrade or rebuilt —
// a new field fails here until it's classified (and saved if it must survive).
func TestHandoffStateCoversChat(t *testing.T) {
	rebuilt := map[string]bool{"o": true, "sigDir": true, "mroot": true, "claude": true, "spec": true, "specLoaded": true,
		"lastReload": true, "lastHomeCheck": true, "lastHoldCheck": true, "lastPoll": true, "exeID": true, "lastUpgradeCheck": true, "skipExe": true}
	ts := time.Unix(1_800_000_000, 0)
	pool := []account.Account{work, personal}
	c := &chat{o: Options{Pool: pool, Config: config.Defaults()}, active: personal, sid: "s", pid: 42,
		failed: map[int]bool{3: true}, model: "sonnet", triedModels: map[string]bool{"opus": true}, capped: map[int]time.Time{1: ts},
		away: &away{window: "weekly", resetsAt: ts, since: ts, sticky: true}, returning: true, announcedOver: true,
		holding: true, reserveSlot: 2, reserveUntil: ts, waitUntil: ts, waitSince: ts, waitFor: work,
		hasConversation: true, started: ts, cwd: "/x", recordedSid: "r", recordedFor: 2,
		armedLim: 95, idle: ts, baseline: map[int]bool{7: true}, carried: "msg", movedAt: ts}
	c.armedTo = &c.o.Pool[1]
	st := c.save()
	d := &chat{o: Options{Pool: pool, Config: config.Defaults()}}
	if err := d.restore(st); err != nil {
		t.Fatal(err)
	}
	cv, dv := reflect.ValueOf(c).Elem(), reflect.ValueOf(d).Elem()
	for i := 0; i < cv.NumField(); i++ {
		f := cv.Type().Field(i).Name
		if rebuilt[f] {
			continue
		}
		if a, b := fmt.Sprintf("%+v", cv.Field(i)), fmt.Sprintf("%+v", dv.Field(i)); a != b {
			t.Errorf("chat.%s is not carried across a hot upgrade (%s → %s): save/restore it, or list it as rebuilt", f, a, b)
		}
	}
}
