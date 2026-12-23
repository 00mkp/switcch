//go:build darwin

package supervise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
)

// installed sets up a fake installed switcch for hot-upgrade tests; replace()
// installs a "new version" over it (as go install does: new file, renamed in).
func installed(t *testing.T, schema int) (replace func(string)) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "switcch")
	_ = os.WriteFile(exe, []byte("v1"), 0o755)
	o1, o2, o3, o4 := scriptedExe, schemaOf, reportSettle, reportEvery
	t.Cleanup(func() {
		scriptedExe, schemaOf, reportSettle, reportEvery = o1, o2, o3, o4
		scriptedHandoffs.Store(0)
	})
	reportSettle, reportEvery = 20*time.Millisecond, 0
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
			{0, when(handedOver(1), after(150, first(hardLimit)))}, {0, when(launched(2), after(50, func(string) {}))}})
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
		"lastReload": true, "lastHomeCheck": true, "lastHoldCheck": true, "lastPoll": true, "exeID": true, "lastUpgradeCheck": true, "skipExe": true,
		"upgrade": true, "upgradeFails": true, "reports": true, "lastReportCheck": true,
		"lastCutCheck": true, "hot": true, "lastBgCheck": true, "lastWaitCheck": true, "stateWritten": true}
	ts := time.Unix(1_800_000_000, 0)
	pool := []account.Account{work, personal}
	c := &chat{o: Options{Pool: pool, Config: config.Defaults()}, active: personal, sid: "s", pid: 42,
		failed: map[int]bool{3: true}, model: "sonnet", triedModels: map[string]bool{"opus": true}, capped: map[int]time.Time{1: ts},
		away: &away{window: "weekly", resetsAt: ts, since: ts, sticky: true, left: 93}, returning: true, announcedOver: true,
		holding: true, reserveSlot: 2, reserveUntil: ts, reserveOpen: true, waitUntil: ts, waitSince: ts, waitFor: work, waitLeft: 100, waitFrom: ts, lastWaitCheck: ts,
		hasConversation: true, started: ts, cwd: "/x", recordedSid: "r", recordedFor: 2,
		armedLim: 95, armedAt: ts, manualStay: true, idle: ts,
		bgTasks: []bgTask{{ID: "b1", Command: "make", Output: "/o", PID: 7}}, bgDone: []bgTask{{ID: "b0", PID: 6}}, bgDoneNoted: true, bgNotedIDs: []string{"b0"}, baseline: map[int]bool{7: true}, carried: "msg", movedAt: ts}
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

// A Claude this process can't wait for (already reaped, or not our child) is
// treated as ended — not as an error printed into the terminal.
func TestAdoptWaitNotOurChild(t *testing.T) {
	_, ch := adoptWait(1)
	select {
	case err := <-ch:
		if err != nil {
			t.Fatalf("ECHILD must read as a quiet end, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("adoptWait blocked on a pid that isn't our child")
	}
}

// The new switcch can't restore the state: it still watches Claude to the end
// and passes its exit status through — Claude is never stranded.
func TestAdoptFailurePassesThrough(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "sleep 0.2; exit 3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "handoff.json")
	b, _ := json.Marshal(map[string]any{"schema": StateSchema + 1, "sigDir": dir, "pid": cmd.Process.Pid})
	_ = os.WriteFile(p, b, 0o600)
	err := Run(context.Background(), Options{Pool: []account.Account{work}, Config: config.Defaults(), Adopt: p})
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 3 {
		t.Fatalf("Claude's own exit status, got %v", err)
	}
}

func TestSchemaCheckDoesNotStallTheChat(t *testing.T) {
	// The check takes 3 s; the fake Claude lives 700 ms. A supervisor stuck
	// in the check would miss the hard limit until Claude had exited.
	replace := installed(t, StateSchema)
	schemaOf = func(string) (int, error) { time.Sleep(3 * time.Second); return StateSchema, nil }
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 50},
		[]step{{10 * time.Millisecond, busy}, {10 * time.Millisecond, stopped}, {0, replace},
			{100 * time.Millisecond, first(hardLimit)}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("a slow compatibility check must not hold up the chat: %+v", l)
	}
}

func TestUnanswerableSwitcchNotifiedOnce(t *testing.T) {
	replace := installed(t, StateSchema)
	schemaOf = func(string) (int, error) { return 0, errors.New("not a switcch") }
	_, _, notes, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 50},
		[]step{{10 * time.Millisecond, busy}, {10 * time.Millisecond, stopped}, {0, replace}, {0, after(400, func(string) {})}})
	if scriptedHandoffs.Load() != 0 || strings.Count(strings.Join(notes, "\n"), "restart") != 1 {
		t.Fatalf("handoffs=%d; one restart notice expected: %q", scriptedHandoffs.Load(), notes)
	}
}

func TestRestoreClearsArmedTargetThatIsGone(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, hooks.ArmedFile), []byte("other"), 0o600)
	c := &chat{o: Options{Pool: []account.Account{work, personal}}, sigDir: dir}
	if err := c.restore(state{Schema: StateSchema, Active: work, Pid: 9, ArmedTo: other.Slot}); err != nil {
		t.Fatal(err)
	}
	if c.armedTo != nil || exists(filepath.Join(dir, hooks.ArmedFile)) {
		t.Fatal("an armed target no longer in the pool: disarmed, marker removed")
	}
}

// Every chat taking over after an install: ONE notification with the total,
// once the count has settled — not a banner per chat.
func TestUpgradeNotifiesOnceWithTheTotal(t *testing.T) {
	o1, o2 := send, reportSettle
	t.Cleanup(func() { send, reportSettle = o1, o2 })
	var notes []string
	send = func(_, body, _, _ string) { notes = append(notes, body) }
	reportSettle = 50 * time.Millisecond
	root := t.TempDir()
	cs := make([]*chat, 3)
	for i := range cs {
		cs[i] = &chat{o: Options{Config: config.Defaults(), Version: "v9"}, mroot: root}
		cs[i].noteUpgrade()
	}
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		for _, c := range cs {
			c.lastReportCheck = time.Time{}
			c.flushReports()
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "3 chats updated in place") {
		t.Fatalf("one notification with the total: %q", notes)
	}
}
