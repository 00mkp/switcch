//go:build darwin

package supervise

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/event"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/session"
	"github.com/00mkp/switcch/internal/usage"
)

var (
	work     = account.Account{Slot: 1, Email: "w@x.com", Alias: "work"}
	personal = account.Account{Slot: 2, Email: "p@x.com", Alias: "personal"}
	other    = account.Account{Slot: 3, Email: "o@x.com", Alias: "other"}
)

func usageMap(m map[int]float64) func(account.Account) (usage.Usage, error) {
	return func(a account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: m[a.Slot]}}, nil
	}
}

func TestNextSkipsExhaustedAndPins(t *testing.T) {
	pool := []account.Account{work, personal, other}
	none := func(account.Account) bool { return false }
	got := next(pool, work, usageMap(map[int]float64{2: 100, 3: 10}), 100, none)
	if got == nil || got.Slot != other.Slot {
		t.Fatalf("next = %+v, want other (personal is exhausted)", got)
	}
	if got := next([]account.Account{personal}, personal, usageMap(nil), 100, none); got != nil {
		t.Fatalf("a pin has no next account, got %+v", got)
	}
	if got := next(pool, work, usageMap(map[int]float64{2: 95, 3: 95}), 90, none); got != nil {
		t.Fatalf("proactive limit must exclude accounts already over it, got %+v", got)
	}
	skipPersonal := func(a account.Account) bool { return a.Slot == personal.Slot }
	if got := next(pool, work, usageMap(nil), 100, skipPersonal); got == nil || got.Slot != other.Slot {
		t.Fatalf("a skipped (recently limited / unusable) account must not be chosen, got %+v", got)
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		ev   hookEvent
		want action
	}{
		{hookEvent{kind: hooks.RateLimited, hasTarget: true, mode: "auto"}, switchAcct},
		{hookEvent{kind: hooks.RateLimited, hasTarget: false, mode: "auto"}, stay},
		{hookEvent{kind: hooks.RateLimited, hasTarget: true, mode: "advisory"}, stay},
		{hookEvent{kind: hooks.RateLimited, hasTarget: true, mode: ""}, switchAcct}, // one predicate for "auto"
		{hookEvent{kind: hooks.Intercept, hasTarget: true, mode: "auto"}, switchWithPrompt},
		{hookEvent{exited: true}, done},
	}
	for _, c := range cases {
		if got := decide(c.ev); got != c.want {
			t.Errorf("decide(%+v) = %v, want %v", c.ev, got, c.want)
		}
	}
}

const sampleHelp = `Usage: claude [options] [command] [prompt]

Options:
  --add-dir <directories...>            More directories Claude can access
  --model <model>                       Model for the current session
  -c, --continue                        Continue the most recent conversation
  -d, --debug [filter]                  Enable debug mode
  -r, --resume [value]                  Resume a conversation
  --session-id <uuid>                   Use a specific session ID
  --fork-session                        When resuming, create a new session ID
  --allowedTools, --allowed-tools <tools...>
  --verbose                             Override verbose mode
`

func TestParseHelp(t *testing.T) {
	sp := parseHelp(sampleHelp)
	want := map[string]arity{"--add-dir": variadic, "--model": required, "-c": none, "--continue": none,
		"-d": optional, "-r": optional, "--resume": optional, "--allowed-tools": variadic, "--allowedTools": variadic, "--verbose": none}
	for k, v := range want {
		if sp[k] != v {
			t.Errorf("%s arity = %v, want %v", k, sp[k], v)
		}
	}
}

func TestRelaunchArgs(t *testing.T) {
	sp := parseHelp(sampleHelp)
	got := relaunchArgs([]string{"--model", "opus", "commit and push", "--resume", "old-id", "--add-dir", "a", "b", "-c", "--verbose"}, sp, "", "sid-9", "- hello")
	want := []string{"--model", "opus", "--add-dir", "a", "b", "--verbose", "--resume", "sid-9", "--", "- hello"}
	if !slices.Equal(got, want) {
		t.Fatalf("relaunchArgs =\n %q\nwant\n %q", got, want)
	}
	// Everything after the user's own "--" is positional: dropped.
	if got := relaunchArgs([]string{"--verbose", "--", "--model"}, sp, "", "s", "m"); !slices.Equal(got, []string{"--verbose", "--resume", "s", "--", "m"}) {
		t.Fatalf("after --: %q", got)
	}
	if got := relaunchArgs([]string{"--model=opus", "hi"}, sp, "", "s", "m"); !slices.Equal(got, []string{"--model=opus", "--resume", "s", "--", "m"}) {
		t.Fatalf("--flag=value: %q", got)
	}
	if got := relaunchArgs(nil, sp, "", "", "hi"); !slices.Equal(got, []string{"--continue", "--", "hi"}) {
		t.Fatalf("no session id should fall back to --continue, got %q", got)
	}
	// Unknown option table (claude --help failed): keep nothing but the resume.
	if got := relaunchArgs([]string{"--model", "opus", "do X"}, nil, "", "s", "m"); !slices.Equal(got, []string{"--resume", "s", "--", "m"}) {
		t.Fatalf("without a flag table nothing of the user's args may be guessed at: %q", got)
	}
}

// resumeOf parses "... --resume <sid> -- <msg>" (the msg must be last).
func resumeOf(a []string) (sid, msg string, ok bool) {
	i := slices.Index(a, "--resume")
	if i < 0 || i+3 != len(a)-1 || a[i+2] != "--" {
		return "", "", false
	}
	return a[i+1], a[i+3], true
}

// ---- fake claude ----

type launchRec struct {
	Args      []string `json:"args"`
	ConfigDir string   `json:"config_dir"`
	Watchdog  string   `json:"watchdog"`
	PIDFileOK bool     `json:"pid_file_ok"`
}

// TestHelperProcess is the fake ` + "`claude`" + `. FAKE_ACT applies to launch 1
// (or every launch with an "-always" suffix): emit a hook signal, then block
// until SIGTERM or FAKE_WAIT. Other launches exit at once (FAKE_EXIT_LATER code).
func TestHelperProcess(t *testing.T) {
	if os.Getenv("SWITCCH_FAKE_CLAUDE") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	dir := os.Getenv("SWITCCH_SIGNAL_DIR")
	pidOK := false
	for i := 0; i < 40 && !pidOK; i++ { // the supervisor writes it right after Start
		b, _ := os.ReadFile(filepath.Join(dir, hooks.ChildPIDFile))
		pidOK = strings.TrimSpace(string(b)) == strconv.Itoa(os.Getpid())
		if !pidOK {
			time.Sleep(5 * time.Millisecond)
		}
	}
	logp := os.Getenv("FAKE_LOG")
	rec, _ := json.Marshal(launchRec{Args: args, ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"), Watchdog: os.Getenv("CLAUDE_CODE_RETRY_WATCHDOG"), PIDFileOK: pidOK})
	f, _ := os.OpenFile(logp, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	f.Write(append(rec, '\n'))
	f.Close()
	n := countLines(logp)
	act, always := strings.CutSuffix(os.Getenv("FAKE_ACT"), "-always")
	if (n == 1 || always) && act != "none" {
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		switch act {
		case "ratelimit":
			hooks.WriteSignal(dir, hooks.Signal{Kind: hooks.RateLimited, SessionID: "sid-1"})
		case "ratelimit-model": // a model cap for the model this Claude runs
			m := modelOf(args)
			if m == "" {
				m = "opus"
			}
			hooks.WriteSignal(dir, hooks.Signal{Kind: hooks.RateLimited, SessionID: "sid-1", Model: m})
		case "intercept":
			hooks.WriteSignal(dir, hooks.Signal{Kind: hooks.Intercept, SessionID: "sid-1", Prompt: os.Getenv("FAKE_PROMPT")})
		case "move": // the user typed "switcch move [target]"
			hooks.WriteSignal(dir, hooks.Signal{Kind: hooks.MoveRequest, SessionID: "sid-1", Target: os.Getenv("FAKE_MOVE_TARGET")})
		}
		wait := 10 * time.Second
		if d, err := time.ParseDuration(os.Getenv("FAKE_WAIT")); err == nil {
			wait = d
		}
		select {
		case <-term:
			// The user typed while we were being stopped: the (armed) hook
			// would block it and hand it over.
			if p := os.Getenv("FAKE_TERM_PROMPT"); p != "" {
				if _, err := os.Stat(filepath.Join(dir, hooks.ArmedFile)); err == nil {
					hooks.WriteSignal(dir, hooks.Signal{Kind: hooks.Intercept, SessionID: "sid-1", Prompt: p})
				}
			}
		case <-time.After(wait):
		}
		os.Exit(0)
	}
	if c, err := strconv.Atoi(os.Getenv("FAKE_EXIT_LATER")); err == nil {
		os.Exit(c)
	}
	os.Exit(0)
}

func countLines(p string) int {
	f, err := os.Open(p)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	s := bufio.NewScanner(f)
	for s.Scan() {
		n++
	}
	return n
}

func readLaunches(t *testing.T, p string) []launchRec {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []launchRec
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r launchRec
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

type fake struct {
	act, prompt, termPrompt string
	exitLater               int
	pool                    []account.Account
	prepareFail             map[string]bool
	claudeArgs              []string
	mode                    string
	root                    string // RuntimeDir ("" = a fresh temp dir)
	noModelFallback         bool
	moveTarget              string
}

// fakeSeams points the supervisor at the fake claude; returns the log path.
func fakeSeams(t *testing.T, f fake, extraEnv ...string) string {
	t.Helper()
	logp := filepath.Join(t.TempDir(), "launches.jsonl")
	o1, o2, o3, o4, o5, o6, o7, o8, o9 := prepare, usageOf, captureBack, command, claudePath, pollInterval, claudeHelp, stderr, childrenOf
	o10, o11, o13 := recordSession, chatsOn, share
	t.Cleanup(func() {
		prepare, usageOf, captureBack, command, claudePath, pollInterval, claudeHelp, stderr, childrenOf = o1, o2, o3, o4, o5, o6, o7, o8, o9
		recordSession, chatsOn, share = o10, o11, o13
	})
	share = func(account.Account) error { return nil }
	o18 := bgCheckEvery
	t.Cleanup(func() { bgCheckEvery = o18 })
	bgCheckEvery = 20 * time.Millisecond
	o17, o19 := taskFileOf, procStart
	t.Cleanup(func() { taskFileOf, procStart = o17, o19 })
	taskFileOf = func(pid int) string { // never inspect real processes' files
		if scriptedTaskFile != nil {
			return scriptedTaskFile(pid)
		}
		return ""
	}
	procStart = func(int) string { return "" }
	o16 := claudeProjects
	t.Cleanup(func() { claudeProjects = o16 })
	noProjects := t.TempDir()
	claudeProjects = func() string { // never the real transcripts
		if scriptedProjects != "" {
			return scriptedProjects
		}
		return noProjects
	}
	o15 := procComm
	t.Cleanup(func() { procComm = o15 })
	procComm = func(pid int) string {
		if scriptedComm != nil {
			return scriptedComm(pid)
		}
		return "/bin/zsh" // test children are background shells unless a test says otherwise
	}
	o14 := claudeState
	t.Cleanup(func() { claudeState = o14 })
	claudeState = func(a account.Account, pid int) (string, string, bool) {
		if scriptedState != nil {
			return scriptedState(a, pid)
		}
		return "", "", false // unknown: the busy marker decides
	}
	// Never touch the real registry; a test may watch the records via testRecord.
	o12 := usageFresh
	t.Cleanup(func() { usageFresh = o12 })
	usageFresh = func(a account.Account) (usage.Usage, time.Time, error) {
		u, err := usageOf(a)
		if scriptedReadAt != nil {
			return u, scriptedReadAt(a), err
		}
		return u, clock(), err
	}
	recordSession = func(x session.Session) error {
		if testRecord != nil {
			testRecord(x)
		}
		return nil
	}
	chatsOn = func(int) int { return 1 }
	prepare = func(a account.Account) (string, []string, error) {
		if f.prepareFail[a.Alias] {
			return "", nil, errors.New("invalid_grant")
		}
		dir := "/profiles/" + a.Alias
		return dir, append([]string{
			"CLAUDE_CONFIG_DIR=" + dir, "CLAUDE_CODE_RETRY_WATCHDOG=1",
			"SWITCCH_FAKE_CLAUDE=1", "FAKE_LOG=" + logp, "FAKE_ACT=" + f.act, "FAKE_PROMPT=" + f.prompt,
			"FAKE_TERM_PROMPT=" + f.termPrompt, "FAKE_EXIT_LATER=" + strconv.Itoa(f.exitLater),
			"FAKE_MOVE_TARGET=" + f.moveTarget,
		}, extraEnv...), nil
	}
	usageOf = usageMap(nil)
	captureBack = func(account.Account) {}
	claudePath = func() (string, error) { return os.Args[0], nil }
	claudeHelp = func(string) (string, error) { return sampleHelp, nil }
	childrenOf = func(int) []int { return nil }
	command = func(name string, args ...string) *exec.Cmd {
		return exec.Command(name, append([]string{"-test.run=TestHelperProcess", "--"}, args...)...)
	}
	pollInterval = 10 * time.Millisecond
	return logp
}

func runFakeErr(t *testing.T, f fake) ([]launchRec, string, error) {
	t.Helper()
	logp := fakeSeams(t, f, "FAKE_WAIT=300ms")
	var errBuf strings.Builder
	stderr = &errBuf
	on := send
	t.Cleanup(func() { send = on })
	send = func(_, msg, _, _ string) { errBuf.WriteString("[notify] " + msg + "\n") }
	cfg := config.Defaults()
	if f.mode != "" {
		cfg.Mode = f.mode
	}
	if f.noModelFallback {
		cfg.ModelFallback = nil
	}
	// A deadline turns a relaunch loop into a failure instead of a hung test.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root := cmp.Or(f.root, t.TempDir())
	err := Run(ctx, Options{Pool: f.pool, Config: cfg, ClaudeArgs: f.claudeArgs, RuntimeDir: root})
	return readLaunches(t, logp), errBuf.String(), err
}

func runFake(t *testing.T, act, prompt string, pool []account.Account) []launchRec {
	t.Helper()
	l, _, err := runFakeErr(t, fake{act: act, prompt: prompt, pool: pool})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return l
}

func TestRunRateLimitFailsOverToSameConversation(t *testing.T) {
	l := runFake(t, "ratelimit", "", []account.Account{work, personal})
	if len(l) != 2 {
		t.Fatalf("want 2 launches, got %d: %+v", len(l), l)
	}
	if l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("relaunch should be on personal's profile, got %q", l[1].ConfigDir)
	}
	sid, msg, ok := resumeOf(l[1].Args)
	if !ok || sid != "sid-1" {
		t.Fatalf("relaunch must resume the same session, got %v", l[1].Args)
	}
	if !strings.Contains(msg, "work") || !strings.Contains(msg, "personal") {
		t.Fatalf("notice should name both accounts, got %q", msg)
	}
	if l[0].Watchdog != "" || l[1].Watchdog != "" {
		t.Fatal("CLAUDE_CODE_RETRY_WATCHDOG must be unset in the child (it can suppress StopFailure)")
	}
	if !l[0].PIDFileOK || !l[1].PIDFileOK {
		t.Fatal("the supervisor must record each child's pid for the hook's ancestry check")
	}
}

func TestRunInterceptCarriesPromptVerbatim(t *testing.T) {
	// A chat with a conversation (a brand-new one starts fresh instead: see
	// TestNewChatMovedBeforeItsFirstMessageStartsFresh).
	prompt := "- line one\nwith \"quotes\" and unicode ✓"
	l, _, err := runFakeErr(t, fake{act: "intercept", prompt: prompt, pool: []account.Account{work, personal}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 {
		t.Fatalf("want 2 launches, got %d", len(l))
	}
	_, msg, ok := resumeOf(l[1].Args)
	if !ok || !strings.HasSuffix(msg, "\n\n"+prompt) {
		t.Fatalf("intercepted prompt must arrive verbatim after the notice (and after --), got %q", l[1].Args)
	}
	if l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("intercept should move to personal, got %q", l[1].ConfigDir)
	}
}

func TestRunDoesNotReplayLaunchPrompt(t *testing.T) {
	l, _, err := runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal},
		claudeArgs: []string{"--model", "opus", "commit and push the fix"}})
	if err != nil || len(l) != 2 {
		t.Fatalf("err=%v launches=%d", err, len(l))
	}
	if slices.Contains(l[1].Args, "commit and push the fix") {
		t.Fatalf("the launch prompt must not be re-sent on relaunch: %q", l[1].Args)
	}
	if !slices.Contains(l[1].Args, "opus") {
		t.Fatalf("the user's flags must be kept: %q", l[1].Args)
	}
}

func TestRunUserExitEndsWithNoRelaunch(t *testing.T) {
	l := runFake(t, "none", "", []account.Account{work, personal})
	if len(l) != 1 {
		t.Fatalf("a normal exit must end switcch with no relaunch, got %d launches", len(l))
	}
}

func TestRunPinnedRateLimitDoesNotLoop(t *testing.T) {
	l := runFake(t, "ratelimit", "", []account.Account{personal})
	if len(l) != 1 {
		t.Fatalf("a pinned chat must not be relaunched on a limit, got %d launches", len(l))
	}
}

func TestRunHardLimitsEverywhereDoNotPingPong(t *testing.T) {
	// Both accounts reject every turn (e.g. a model cap the 5h/7d numbers don't
	// show): one move, then stay — never bounce back to the account that just failed.
	l, _, err := runFakeErr(t, fake{act: "ratelimit-always", pool: []account.Account{work, personal}})
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 {
		t.Fatalf("want exactly one move then stay, got %d launches", len(l))
	}
}

func TestRunTargetThatCannotPrepareIsSkipped(t *testing.T) {
	// personal's login is broken: a hard limit on work must keep work's Claude
	// running (not kill it first) and fall through to the next pool account.
	l, errOut, err := runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal, other},
		prepareFail: map[string]bool{"personal": true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(l) != 2 || l[1].ConfigDir != "/profiles/other" {
		t.Fatalf("want a move to other, got %+v", l)
	}
	if !strings.Contains(errOut, "personal") {
		t.Fatalf("the skipped account should be reported, stderr=%q", errOut)
	}
	// No viable target at all: stay on work, Claude untouched.
	l, _, err = runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal},
		prepareFail: map[string]bool{"personal": true}})
	if err != nil || len(l) != 1 {
		t.Fatalf("no preparable target ⇒ stay: err=%v launches=%d", err, len(l))
	}
}

func TestRunInterceptWithUnpreparableTargetDeliversHere(t *testing.T) {
	l, _, err := runFakeErr(t, fake{act: "intercept", prompt: "hello", pool: []account.Account{work, personal},
		prepareFail: map[string]bool{"personal": true}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil || len(l) != 2 || l[1].ConfigDir != "/profiles/work" {
		t.Fatalf("the blocked prompt must be delivered on the current account: err=%v %+v", err, l)
	}
	if _, msg, ok := resumeOf(l[1].Args); !ok || msg != "hello" {
		t.Fatalf("message = %q (no notice when not moving)", l[1].Args)
	}
}

func TestRunEarlyRelaunchFailurePrintsCarriedPrompt(t *testing.T) {
	_, errOut, err := runFakeErr(t, fake{act: "intercept", prompt: "my precious message", exitLater: 1,
		pool: []account.Account{work, personal}})
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 1 {
		t.Fatalf("want claude's exit status, got %v", err)
	}
	if !strings.Contains(errOut, "my precious message") {
		t.Fatalf("a prompt carried into a relaunch that died must be shown to the user, stderr=%q", errOut)
	}
}

func TestRunPromptTypedWhileStoppingIsCarried(t *testing.T) {
	// Hard-limit move: the user types while Claude is being stopped. The
	// supervisor must have armed the hook (so it blocks + hands over the prompt)
	// and the relaunch must carry it.
	l, _, err := runFakeErr(t, fake{act: "ratelimit", termPrompt: "typed during stop", pool: []account.Account{work, personal}})
	if err != nil || len(l) != 2 {
		t.Fatalf("err=%v launches=%d", err, len(l))
	}
	if _, msg, _ := resumeOf(l[1].Args); !strings.HasSuffix(msg, "\n\ntyped during stop") {
		t.Fatalf("prompt typed during the stop was lost: %q", l[1].Args)
	}
	// Intercept move plus a second prompt during the stop: both arrive, in order.
	l, _, err = runFakeErr(t, fake{act: "intercept", prompt: "first", termPrompt: "second", pool: []account.Account{work, personal}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil || len(l) != 2 {
		t.Fatalf("err=%v launches=%d", err, len(l))
	}
	if _, msg, _ := resumeOf(l[1].Args); !strings.HasSuffix(msg, "first\n\nsecond") {
		t.Fatalf("both prompts must be carried in order: %q", l[1].Args)
	}
}

// ---- Task 6: proactive threshold, advisory, idle migration ----

// fakeChild is a scripted Claude run: the test drives signals into its dir.
type step struct {
	after time.Duration
	do    func(dir string)
}

func scripted(t *testing.T, cfg config.Config, pool []account.Account, util map[int]float64, steps []step) (launches []launchRec, polls int, notes []string, root string) {
	t.Helper()
	root = cmp.Or(scriptedRoot, t.TempDir())
	logp := fakeSeams(t, fake{act: cmp.Or(scriptedAct, "block")}, "FAKE_WAIT="+cmp.Or(scriptedWait, "700ms"))
	scriptedLog = logp
	o1, o2, o3 := usagePollInterval, send, clock
	t.Cleanup(func() { usagePollInterval, send, clock = o1, o2, o3 })
	if scriptedChildren != nil {
		childrenOf = scriptedChildren
	}
	usageOf = func(a account.Account) (usage.Usage, error) {
		if a.Slot == pool[0].Slot {
			polls++
		}
		if scriptedUsage != nil {
			return scriptedUsage(a)
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: util[a.Slot]}}, nil
	}
	pollInterval = 5 * time.Millisecond
	usagePollInterval = 20 * time.Millisecond
	var notesMu sync.Mutex
	send = func(_, msg, id, _ string) {
		notesMu.Lock()
		notes = append(notes, msg)
		scriptedIDs = append(scriptedIDs, id)
		notesMu.Unlock()
	}
	// A fake clock that runs 1000x fast so idle minutes elapse in milliseconds.
	start := time.Now()
	scriptStart = start
	clock = func() time.Time { return start.Add(time.Since(start) * 1000) }

	// Steps never outlive the run: a leftover waiting step would read the next
	// test's state.
	stepsStopped.Store(false)
	var stepsDone sync.WaitGroup
	stepsDone.Add(1)
	go func() {
		defer stepsDone.Done()
		// Time steps from when the first Claude is actually running (its pid
		// is recorded), not from Run's start: under load, starting the fake
		// can take long enough that it would exit before a step fires.
		for i := 0; i < 1000; i++ {
			// The first Claude is up AND has recorded its launch (under -race the
			// fake can be slow to log; a step must not move it before that).
			if m, _ := filepath.Glob(filepath.Join(root, "sess-*", hooks.ChildPIDFile)); len(m) > 0 && countLines(logp) >= 1 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for _, s := range steps {
			time.Sleep(s.after)
			if stepsStopped.Load() {
				return
			}
			dirs, _ := filepath.Glob(filepath.Join(root, "sess-*"))
			if len(dirs) == 1 {
				s.do(dirs[0])
			}
		}
	}()
	opts := Options{Pool: pool, Config: cfg, ClaudeArgs: scriptedArgs, RuntimeDir: root, Reload: scriptedReload, Exe: scriptedExe, Version: "v-test"}
	err := Run(context.Background(), opts)
	// A hot upgrade: what the new binary does after exec — adopt the chat.
	for {
		var h *Handoff
		if !errors.As(err, &h) {
			break
		}
		scriptedHandoffs.Add(1)
		opts.Adopt = h.State
		err = Run(context.Background(), opts)
	}
	stepsStopped.Store(true)
	stepsDone.Wait()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return readLaunches(t, logp), polls, notes, root
}

// stepsStopped tells a scripted run's steps that the run is over.
var stepsStopped atomic.Bool

// scriptedArgs / scriptedChildren customise the next scripted run.
var (
	scriptedArgs     []string
	scriptedChildren func(int) []int
	scriptedUsage    func(account.Account) (usage.Usage, error)
	scriptedRoot     string // share one runtime dir between scripted runs ("" = fresh)
	testRecord       func(session.Session)
	scriptedAct      string // fake claude behaviour ("" = block on the first launch only)
	scriptedWait     string // fake claude lifetime ("" = 700ms)
	scriptedReload   func() (config.Config, []account.Account, bool, error)
	scriptedLog      string                                            // launches log of the current scripted run
	scriptedReadAt   func(account.Account) time.Time                   // when the (cached) reading was taken
	scriptedIDs      []string                                          // notification ids sent in the last scripted run(s)
	scriptStart      time.Time                                         // the scripted run's fake-clock origin
	scriptedExe      string                                            // the "installed switcch" (hot upgrade); "" = off
	scriptedState    func(account.Account, int) (string, string, bool) // Claude's own state for the chat
	scriptedComm     func(int) string                                  // a child process's executable
	scriptedProjects string                                            // Claude's transcripts folder for the run
	scriptedTaskFile func(int) string                                  // the file a child process writes its output to
	scriptedHandoffs atomic.Int32                                      // hot upgrades in the current scripted run
)

func busy(dir string) { _ = os.WriteFile(filepath.Join(dir, hooks.BusyFile), nil, 0o600) }
func stopped(dir string) {
	_ = os.Remove(filepath.Join(dir, hooks.BusyFile))
	_ = hooks.WriteSignal(dir, hooks.Signal{Kind: hooks.Stopped, SessionID: "sid-1"})
}

// proactive is the pre-v0.1.9 behaviour the older tests describe (proactive,
// 90, auto; no prepare zone, turns always finish, idle chats wait for a
// message). The v0.1.9 rules are tested with withRules().
func proactive() config.Config {
	c := config.Defaults()
	c.Prepare, c.TurnOverrun, c.IdleMove = 0, "off", 0
	c.KeepBackgroundWork = false
	return c
}

// withRules is the default config, v0.1.9 limit rules included.
func withRules() config.Config { return config.Defaults() }

func TestProactiveSwitchesAtTurnEnd(t *testing.T) {
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}, {150 * time.Millisecond, stopped}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("proactive+auto must switch at turn end, got %+v", l)
	}
	if sid, _, ok := resumeOf(l[1].Args); !ok || sid != "sid-1" {
		t.Fatalf("must resume the same chat, got %v", l[1].Args)
	}
}

func TestProactiveDoesNotCutOffARunningTurn(t *testing.T) {
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}})
	if len(l) != 1 {
		t.Fatalf("no Stopped yet ⇒ no switch, got %d launches", len(l))
	}
}

func TestProactiveIdleArmsWithoutRestart(t *testing.T) {
	var armed string
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{200 * time.Millisecond, func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, hooks.ArmedFile))
			armed = string(b)
		}}})
	if len(l) != 1 {
		t.Fatalf("an idle chat must not be restarted (idleMigrateMinutes=0), got %d launches", len(l))
	}
	if armed != "personal" {
		t.Fatalf("armed marker = %q, want the next account's name", armed)
	}
}

func TestIdleMoveIsQuiet(t *testing.T) {
	c := proactive()
	c.IdleMove = 2
	scriptedArgs = []string{"--resume", "sid-1"} // session known without any hook firing
	t.Cleanup(func() { scriptedArgs = nil })
	// 1000x clock: 2 idle minutes ≈ 120ms real; the fake Claude lives 700ms.
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 50}, nil)
	if len(l) != 1 {
		t.Fatalf("an idle chat that isn't marked to move stays, got %d", len(l))
	}
	l, _, _, _ = scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91}, nil)
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("marked + idle past idleMove: moves, got %+v", l)
	}
	if a := l[1].Args; len(a) != 2 || a[0] != "--resume" || a[1] != "sid-1" {
		t.Fatalf("quietly: the same conversation, no message (no turn): %q", a)
	}
	c.IdleMove = 0
	l, _, _, _ = scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91}, nil)
	if len(l) != 1 {
		t.Fatalf("idleMove=0: only with the next message, got %d", len(l))
	}
}

func TestAdvisoryNotifiesOnceNeverSwitches(t *testing.T) {
	c := proactive()
	c.Mode = "advisory"
	l, _, notes, _ := scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}, {100 * time.Millisecond, stopped}})
	if len(l) != 1 {
		t.Fatalf("advisory must never switch, got %d launches", len(l))
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "work") {
		t.Fatalf("advisory must notify exactly once, got %q", notes)
	}
}

func TestReactiveNeverPollsUsage(t *testing.T) {
	c := proactive()
	c.Trigger = "reactive"
	l, polls, _, _ := scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}, {100 * time.Millisecond, stopped}})
	if polls != 0 || len(l) != 1 {
		t.Fatalf("reactive: polls=%d launches=%d, want 0 and 1", polls, len(l))
	}
}

func TestHardLimitMarksAccountForOtherChats(t *testing.T) {
	// Chat A hits a hard limit on work; it leaves a limited marker for work so
	// chat B (another supervisor on work) arms without waiting for its own poll.
	c := proactive()
	c.Trigger = "reactive"
	_, _, _, root := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, func(d string) {
			_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.RateLimited, SessionID: "sid-1"})
		}}})
	if _, err := os.Stat(limitedMarker(root, work)); err != nil {
		t.Fatalf("hard limit must leave a limited marker for work: %v", err)
	}
	// Chat B, also reactive (so only the marker can arm it), idle on work.
	var armed string
	o := markerRoot
	t.Cleanup(func() { markerRoot = o })
	markerRoot = func(string) string { return root }
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{150 * time.Millisecond, func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, hooks.ArmedFile))
			armed = string(b)
		}}})
	if len(l) != 1 || armed != "personal" {
		t.Fatalf("other chat on work must arm (not restart): launches=%d armed=%q", len(l), armed)
	}
}

func TestPromptSubmittedDuringSwitchIsNotLost(t *testing.T) {
	// Turn ends (proactive switch decided) and the user types before Claude is
	// stopped: the hook intercepts; the relaunch must carry that prompt too.
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy}, {100 * time.Millisecond, func(d string) {
			stopped(d)
			_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.Intercept, SessionID: "sid-1", Prompt: "late msg"})
		}}})
	if len(l) != 2 {
		t.Fatalf("want 2 launches, got %d", len(l))
	}
	if _, msg, ok := resumeOf(l[1].Args); !ok || !strings.HasSuffix(msg, "\n\nlate msg") {
		t.Fatalf("late prompt must be delivered on the new account, got %+v", l)
	}
}

func TestTurnEndSwitchWaitsForBackgroundWork(t *testing.T) {
	// A background task the turn started (a new child process of Claude) is
	// still running when the turn ends: don't kill it — stay armed, so the next
	// prompt moves the chat instead.
	var mu sync.Mutex
	kids := []int{11} // an MCP server, present when the turn started
	scriptedChildren = func(int) []int { mu.Lock(); defer mu.Unlock(); return slices.Clone(kids) }
	t.Cleanup(func() { scriptedChildren = nil })
	var armed string
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy},
			{50 * time.Millisecond, func(string) { mu.Lock(); kids = append(kids, 22); mu.Unlock() }},
			{50 * time.Millisecond, stopped},
			{100 * time.Millisecond, func(d string) { b, _ := os.ReadFile(filepath.Join(d, hooks.ArmedFile)); armed = string(b) }}})
	if len(l) != 1 {
		t.Fatalf("turn-end switch must wait while background work runs, got %d launches", len(l))
	}
	if armed != "personal" {
		t.Fatalf("the chat must stay armed for its next prompt, armed=%q", armed)
	}
}

// A language server (or tool server) Claude starts during a turn isn't
// background work: it lives as long as the chat and Claude restarts it after
// a move. It must not keep a marked chat from moving.
func TestLanguageServerIsNotBackgroundWork(t *testing.T) {
	var mu sync.Mutex
	kids := []int{11}
	scriptedChildren = func(int) []int { mu.Lock(); defer mu.Unlock(); return slices.Clone(kids) }
	t.Cleanup(func() { scriptedChildren, scriptedComm = nil, nil })
	scriptedComm = func(pid int) string {
		if pid == 22 {
			return "/Users/x/go/bin/gopls"
		}
		return "node"
	}
	l, _, _, _ := scripted(t, proactive(), []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{10 * time.Millisecond, busy},
			{50 * time.Millisecond, func(string) { mu.Lock(); kids = append(kids, 22); mu.Unlock() }},
			{50 * time.Millisecond, stopped}, {0, when(launched(2), func(string) {})}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("gopls started mid-turn: the marked chat still moves at turn end, got %+v", l)
	}
}

func TestExitErrSignal(t *testing.T) {
	err := exec.Command("sh", "-c", "kill -TERM $$").Run()
	var ee *ExitError
	if !errors.As(exitErr(err), &ee) || ee.Code != 143 {
		t.Fatalf("a child killed by SIGTERM must exit 143, got %v", exitErr(err))
	}
	if exitErr(exec.Command("true").Run()) != nil {
		t.Fatal("clean exit must be nil")
	}
}

func TestSupervisorRecordsSession(t *testing.T) {
	var mu sync.Mutex
	var recs []session.Session
	testRecord = func(s session.Session) { mu.Lock(); recs = append(recs, s); mu.Unlock() }
	t.Cleanup(func() { testRecord = nil })
	if _, _, err := runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(recs) < 2 || recs[0].Slot != 1 || recs[len(recs)-1].Slot != 2 {
		t.Fatalf("records must follow the chat from work to personal: %+v", recs)
	}
	last := recs[len(recs)-1]
	if last.PID != os.Getpid() || last.SessionID != "sid-1" || !slices.Equal(last.Pool, []int{1, 2}) || !last.Started.Equal(recs[0].Started) {
		t.Fatalf("record = %+v (first %+v)", last, recs[0])
	}
}

func TestRunEmitsLimitAndExhaustion(t *testing.T) {
	var mu sync.Mutex
	var evs []event.Event
	o := emitEvent
	t.Cleanup(func() { emitEvent = o })
	emitEvent = func(cmd string, e event.Event) { mu.Lock(); evs = append(evs, e); mu.Unlock() }
	if _, _, err := runFakeErr(t, fake{act: "ratelimit-always", pool: []account.Account{work, personal}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var got []string
	for _, e := range evs {
		got = append(got, e.Reason+"/"+e.Account)
		if e.SessionID != "sid-1" || e.Timestamp.IsZero() {
			t.Fatalf("event %+v", e)
		}
	}
	want := []string{"limit_hit/w@x.com", "limit_hit/p@x.com", "pool_exhausted/p@x.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestRelaunchArgsModelOverride(t *testing.T) {
	sp := parseHelp(sampleHelp)
	for _, orig := range [][]string{{"--model", "opus", "--verbose"}, {"--model=opus", "--verbose"}} {
		got := relaunchArgs(orig, sp, "sonnet", "s", "m")
		if want := []string{"--verbose", "--model", "sonnet", "--resume", "s", "--", "m"}; !slices.Equal(got, want) {
			t.Fatalf("%q → %q, want %q", orig, got, want)
		}
	}
}

func modelOf(a []string) string {
	for i, x := range a {
		if x == "--model" && i+1 < len(a) {
			return a[i+1]
		}
	}
	return ""
}

func TestRunModelFallbackThenRotate(t *testing.T) {
	l, _, err := runFakeErr(t, fake{act: "ratelimit-model-always", pool: []account.Account{work, personal}, claudeArgs: []string{"--model", "opus"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range l {
		got = append(got, strings.TrimPrefix(x.ConfigDir, "/profiles/")+"/"+modelOf(x.Args))
	}
	if want := []string{"work/opus", "work/sonnet", "personal/opus", "personal/sonnet"}; !slices.Equal(got, want) {
		t.Fatalf("launches = %v, want %v", got, want)
	}
	if _, msg, _ := resumeOf(l[1].Args); msg != "[switcch] work hit its opus limit — continuing with sonnet." {
		t.Fatalf("model notice = %q", msg)
	}
}

func TestRunPlainLimitSkipsModelFallback(t *testing.T) {
	l, _, err := runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal}, claudeArgs: []string{"--model", "opus"}})
	if err != nil || len(l) != 2 || l[1].ConfigDir != "/profiles/personal" || modelOf(l[1].Args) != "opus" {
		t.Fatalf("a plain limit must rotate accounts, keeping the user's model: err=%v %+v", err, l)
	}
}

func TestModelCapDoesNotMarkAccountLimited(t *testing.T) {
	// Other chats on work (on other models) must not be pushed off work just
	// because this chat's Opus is capped.
	root := t.TempDir()
	l, _, err := runFakeErr(t, fake{act: "ratelimit-model", pool: []account.Account{work, personal}, claudeArgs: []string{"--model", "opus"}, root: root})
	if err != nil || len(l) != 2 || l[1].ConfigDir != "/profiles/work" {
		t.Fatalf("err=%v %+v", err, l)
	}
	if _, err := os.Stat(limitedMarker(root, work)); err == nil {
		t.Fatal("a model cap must not mark the whole account limited")
	}
}

// ---- Task 6: wait for reset ----

// dryUntil reports work dry until +3 fake minutes and personal until +5.
func dryUntil(t *testing.T) {
	t.Helper()
	// Resets are timed from the run's first event (the hard limit, via first()),
	// not the test start: startup under load can take longer than 3 fake minutes.
	resetAnchor.Store(0)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		mins := map[int]time.Duration{1: 3, 2: 5}[a.Slot]
		base := clock().Add(time.Hour) // nothing happened yet: both simply full
		if v := resetAnchor.Load(); v != 0 {
			base = time.Unix(0, v)
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: base.Add(mins * time.Minute)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
}

func hardLimit(d string) {
	_ = hooks.WriteSignal(d, hooks.Signal{Kind: hooks.RateLimited, SessionID: "sid-1"})
}

func TestEarliestReset(t *testing.T) {
	now := time.Now()
	u := map[int]usage.Usage{
		1: {FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: now.Add(3 * time.Minute)},
			SevenDay: usage.Window{Utilization: 100, HasReset: true, ResetsAt: now.Add(9 * time.Minute)}}, // free only when BOTH reset
		2: {FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: now.Add(5 * time.Minute)}},
		3: {FiveHour: usage.Window{Utilization: 100}}, // reset unknown: ignored
	}
	of := func(a account.Account) (usage.Usage, error) { return u[a.Slot], nil }
	no := func(account.Account) bool { return false }
	a, at, ok := earliestReset([]account.Account{work, personal, other}, of, now, no, no)
	if !ok || a.Slot != personal.Slot || !at.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("got %v %v %v, want personal at +5m", a.Alias, at, ok)
	}
	if _, _, ok := earliestReset([]account.Account{other}, of, now, no, no); ok {
		t.Fatal("no known reset ⇒ false")
	}
	// A reset already in the past (stale cached reading) is not a reset to wait for.
	past := func(account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: now.Add(-time.Minute)}}, nil
	}
	if _, _, ok := earliestReset([]account.Account{work}, past, now, no, no); ok {
		t.Fatal("a past reset must be ignored")
	}
	// An account this chat can't use (its login failed) is never waited for.
	skipP := func(a account.Account) bool { return a.Slot == personal.Slot }
	if a, _, ok := earliestReset([]account.Account{personal, work}, of, now, skipP, no); !ok || a.Slot != work.Slot {
		t.Fatalf("skipped account chosen: %v %v", a.Alias, ok)
	}
	// The account that just hit a hard limit often still reads under 100%
	// (cached): its fullest window with a future reset is the binding one.
	stale := func(account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: 96, HasReset: true, ResetsAt: now.Add(3 * time.Minute)},
			SevenDay: usage.Window{Utilization: 40, HasReset: true, ResetsAt: now.Add(72 * time.Hour)}}, nil
	}
	isW := func(a account.Account) bool { return a.Slot == work.Slot }
	if a, at, ok := earliestReset([]account.Account{work}, stale, now, no, isW); !ok || a.Slot != work.Slot || !at.Equal(now.Add(3*time.Minute)) {
		t.Fatalf("limited account under 100%%: got %v %v %v, want work at +3m", a.Alias, at, ok)
	}
	if _, _, ok := earliestReset([]account.Account{work}, stale, now, no, no); ok {
		t.Fatal("an account that is neither limited nor at 100% is not waited for")
	}
}

func TestWaitForResetIgnoresPastReset(t *testing.T) {
	// Stale usage says work reset a minute ago, yet the server still refuses:
	// switcch must not restart the chat in a loop. (Pinned: with another account
	// whose full window has also reset, moving there is right — see
	// TestNextIgnoresAWindowThatHasReset.)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: scriptStart.Add(-time.Minute)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
	c := proactive()
	c.WaitForReset = true
	l, _, notes, _ := scripted(t, c, []account.Account{work}, nil, []step{{10 * time.Millisecond, hardLimit}})
	if len(l) != 1 {
		t.Fatalf("a past reset must not trigger a resume, got %d launches", len(l))
	}
	if w := waitNotes(notes); len(w) != 1 || !strings.Contains(w[0], "no reset time known") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestWaitForResetPinnedChatWithStaleReading(t *testing.T) {
	// A pinned chat (pool of one) hits its limit while the cached reading is
	// still 96%: it waits for that window's reset and resumes.
	// The reset is timed from the hard limit (first event), not the test start.
	resetAnchor.Store(0)
	scriptedUsage = func(a account.Account) (usage.Usage, error) {
		base := clock().Add(time.Hour)
		if v := resetAnchor.Load(); v != 0 {
			base = time.Unix(0, v)
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: 96, HasReset: true, ResetsAt: base.Add(3 * time.Minute)}}, nil
	}
	t.Cleanup(func() { scriptedUsage = nil })
	c := proactive()
	c.Trigger = "reactive"
	c.WaitForReset = true
	l, _, _, _ := scripted(t, c, []account.Account{work}, nil, []step{{10 * time.Millisecond, first(hardLimit)}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/work" {
		t.Fatalf("pinned chat must wait and resume on work, got %+v", l)
	}
}

func TestWaitForResetResumes(t *testing.T) {
	dryUntil(t)
	c := proactive()
	c.WaitForReset = true
	l, _, notes, _ := scripted(t, c, []account.Account{work, personal}, nil, []step{{10 * time.Millisecond, first(hardLimit)}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/work" {
		t.Fatalf("want a resume on work after its reset, got %+v", l)
	}
	if _, msg, ok := resumeOf(l[1].Args); !ok || msg != c.ResumeMessage {
		t.Fatalf("resume message = %q", l[1].Args)
	}
	if w := waitNotes(notes); len(w) != 1 || !strings.Contains(w[0], "work") {
		t.Fatalf("want one wait notification naming work, got %q", notes)
	}
}

func TestWaitForResetResumesLateLimit(t *testing.T) {
	// The hard limit lands well after the fake Claude starts (as under load):
	// the chat must still wait for work's reset, not "resume" on personal.
	dryUntil(t)
	c := proactive()
	c.WaitForReset = true
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil, []step{{250 * time.Millisecond, first(hardLimit)}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/work" {
		t.Fatalf("want a resume on work after its reset, got %+v", l)
	}
}

func TestWaitForResetCancelledByUser(t *testing.T) {
	dryUntil(t)
	c := proactive()
	c.WaitForReset = true
	l, _, _, _ := scripted(t, c, []account.Account{work, personal}, nil,
		[]step{{10 * time.Millisecond, first(hardLimit)}, {60 * time.Millisecond, busy}})
	if len(l) != 1 {
		t.Fatalf("a chat the user took over must not be restarted, got %d launches", len(l))
	}
}

func TestWaitForResetOffByDefault(t *testing.T) {
	dryUntil(t)
	l, _, notes, _ := scripted(t, proactive(), []account.Account{work, personal}, nil, []step{{10 * time.Millisecond, first(hardLimit)}})
	if len(l) != 1 || len(waitNotes(notes)) != 0 {
		t.Fatalf("default: no wait, no wait notification; got %d launches, notes %q", len(l), notes)
	}
}

func TestModelCapNeverMarksAccountForOtherChats(t *testing.T) {
	// With model fallback off, and in advisory mode, a model cap must still
	// not push other chats (maybe on another model) off the account.
	root := t.TempDir()
	l, _, err := runFakeErr(t, fake{act: "ratelimit-model", noModelFallback: true, pool: []account.Account{work, personal}, root: root})
	if err != nil || len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("fallback off: a model cap rotates this chat: err=%v %+v", err, l)
	}
	if _, err := os.Stat(limitedMarker(root, work)); err == nil {
		t.Fatal("fallback off: a model cap must not mark work limited")
	}
	root = t.TempDir()
	if l, _, err = runFakeErr(t, fake{act: "ratelimit-model", mode: "advisory", pool: []account.Account{work, personal}, root: root}); err != nil || len(l) != 1 {
		t.Fatalf("advisory never moves: err=%v %d", err, len(l))
	}
	if _, err := os.Stat(limitedMarker(root, work)); err == nil {
		t.Fatal("advisory: a model cap must not mark work limited")
	}
}

func TestModelCapsEverywhereDoNotPingPong(t *testing.T) {
	// Every account's model is capped and fallback is off: one move, then stay.
	l, _, err := runFakeErr(t, fake{act: "ratelimit-model-always", noModelFallback: true, pool: []account.Account{work, personal}})
	if err != nil || len(l) != 2 {
		t.Fatalf("want exactly one move then stay: err=%v launches=%d", err, len(l))
	}
}

func TestResetLabel(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.Local)
	if got := resetLabel(now.Add(3*time.Hour), now); got != "13:00" {
		t.Fatalf("same day: %q", got)
	}
	if got := resetLabel(now.Add(72*time.Hour), now); got != "Sat Nov 21 10:00" {
		t.Fatalf("another day must show the date: %q", got)
	}
}

// ---- v0.1.3: switcch move, notifications ----

func TestMoveCommandMovesTheChat(t *testing.T) {
	l, _, err := runFakeErr(t, fake{act: "move", mode: "advisory", pool: []account.Account{work, personal}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil || len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("switcch move must move the chat (also in advisory mode): err=%v %+v", err, l)
	}
	if sid, msg, ok := resumeOf(l[1].Args); !ok || sid != "sid-1" || msg != "[switcch] Continuing on personal (moved from work)." {
		t.Fatalf("same conversation, with a note: %q", l[1].Args)
	}
	l, _, err = runFakeErr(t, fake{act: "move", moveTarget: "personal", pool: []account.Account{work, other, personal}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil || len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("switcch move <account> picks that account: err=%v %+v", err, l)
	}
}

func TestMoveCommandRespectsTheChatsAccounts(t *testing.T) {
	l, out, err := runFakeErr(t, fake{act: "move", pool: []account.Account{personal}})
	if err != nil || len(l) != 1 || !strings.Contains(out, "pinned") {
		t.Fatalf("a pinned chat never moves; say why: err=%v launches=%d out=%q", err, len(l), out)
	}
	l, out, err = runFakeErr(t, fake{act: "move", moveTarget: "other", pool: []account.Account{work, personal}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil || len(l) != 1 || !strings.Contains(out, "other") {
		t.Fatalf("an account outside the chat's list is refused: err=%v launches=%d out=%q", err, len(l), out)
	}
}

func TestAutoMoveNotifies(t *testing.T) {
	_, out, err := runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal}})
	if err != nil || !strings.Contains(out, "[notify]") || !strings.Contains(out, "work") || !strings.Contains(out, "personal") {
		t.Fatalf("an automatic move must post a notification naming both accounts: %q", out)
	}
}

func TestAdvisoryNotifiesThresholdThenLimit(t *testing.T) {
	c := proactive()
	c.Mode = "advisory"
	_, _, notes, _ := scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91},
		[]step{{100 * time.Millisecond, hardLimit}})
	if len(notes) != 2 {
		t.Fatalf("want the 90%% heads-up AND the limit notice, got %q", notes)
	}
	if !strings.Contains(notes[0], "91%") || !strings.Contains(notes[1], "switcch move") || !strings.Contains(notes[1], "personal") {
		t.Fatalf("notices = %q", notes)
	}
}

func TestMoveCommandInAnEmptyChatDoesNothing(t *testing.T) {
	// No message has been sent yet, so there is no conversation to resume.
	l, out, err := runFakeErr(t, fake{act: "move", pool: []account.Account{work, personal}})
	if err != nil || len(l) != 1 || !strings.Contains(out, "nothing to move") {
		t.Fatalf("an empty chat must not be moved: err=%v launches=%d out=%q", err, len(l), out)
	}
}

// ---- notification rework: one per account and event ----

func advisory() config.Config { c := proactive(); c.Mode = "advisory"; return c }

func TestOneNoticePerAccountAcrossChats(t *testing.T) {
	scriptedRoot = t.TempDir()
	t.Cleanup(func() { scriptedRoot = "" })
	_, _, a, _ := scripted(t, advisory(), []account.Account{work, personal}, map[int]float64{1: 91}, nil)
	_, _, b, _ := scripted(t, advisory(), []account.Account{work, personal}, map[int]float64{1: 91}, nil)
	if len(a)+len(b) != 1 {
		t.Fatalf("two chats on work at 91%%: want ONE heads-up in total, got %q + %q", a, b)
	}
	if !strings.Contains(a[0], "work is at 91%") || !strings.Contains(a[0], "switcch move") || !strings.Contains(a[0], "personal") {
		t.Fatalf("heads-up copy = %q", a[0])
	}
}

func TestLimitNoticeAfterHeadsUp(t *testing.T) {
	scriptedRoot = t.TempDir()
	t.Cleanup(func() { scriptedRoot = "" })
	_, _, a, _ := scripted(t, advisory(), []account.Account{work, personal}, map[int]float64{1: 91}, []step{{60 * time.Millisecond, hardLimit}})
	_, _, b, _ := scripted(t, advisory(), []account.Account{work, personal}, map[int]float64{1: 91}, []step{{60 * time.Millisecond, hardLimit}})
	if len(a) != 2 || len(b) != 0 {
		t.Fatalf("heads-up + limit once across both chats: got %q then %q", a, b)
	}
	if !strings.Contains(a[1], "work hit its usage limit") || !strings.Contains(a[1], "switcch move") {
		t.Fatalf("limit copy = %q", a[1])
	}
}

func TestNotifySetting(t *testing.T) {
	c := advisory()
	c.Notify = "limits"
	_, _, notes, _ := scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91}, []step{{60 * time.Millisecond, hardLimit}})
	if len(notes) != 1 || !strings.Contains(notes[0], "hit its usage limit") {
		t.Fatalf("notify=limits: only the limit notice, got %q", notes)
	}
	c.Notify = "off"
	_, _, notes, _ = scripted(t, c, []account.Account{work, personal}, map[int]float64{1: 91}, []step{{60 * time.Millisecond, hardLimit}})
	if len(notes) != 0 {
		t.Fatalf("notify=off: nothing, got %q", notes)
	}
}

// Several chats moving off a full account: one notification, not one banner
// per chat (macOS shows a new banner for every post, even a replacement).
func TestMovesNotifyOnce(t *testing.T) {
	root := t.TempDir()
	var bodies []string
	for i := 0; i < 3; i++ {
		_, out, err := runFakeErr(t, fake{act: "ratelimit", pool: []account.Account{work, personal}, root: root})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "[notify] ") {
				bodies = append(bodies, strings.TrimPrefix(l, "[notify] "))
			}
		}
	}
	if len(bodies) != 1 || !strings.Contains(bodies[0], "work") || !strings.Contains(bodies[0], "continuing on personal") {
		t.Fatalf("three chats moving: one notification, got %q", bodies)
	}
}

func TestManualMoveIsSilent(t *testing.T) {
	_, out, err := runFakeErr(t, fake{act: "move", pool: []account.Account{work, personal}, claudeArgs: []string{"--resume", "sid-1"}})
	if err != nil || strings.Contains(out, "[notify]") {
		t.Fatalf("a move you typed needs no notification: err=%v out=%q", err, out)
	}
}

// waitNotes keeps only wait-for-reset notices (other notifications — heads-up,
// limit — are covered by their own tests).
func waitNotes(notes []string) []string {
	var out []string
	for _, n := range notes {
		if strings.Contains(n, "All accounts for this chat") {
			out = append(out, n)
		}
	}
	return out
}

// A full window whose reset has passed (a reading from before the reset, still
// served while the account's login waits for a chat) doesn't block failover.
func TestNextIgnoresAWindowThatHasReset(t *testing.T) {
	past := clock().Add(-time.Minute)
	full := func(account.Account) (usage.Usage, error) {
		return usage.Usage{FiveHour: usage.Window{Utilization: 100, HasReset: true, ResetsAt: past}}, nil
	}
	if got := next([]account.Account{work, personal}, work, full, 100, func(account.Account) bool { return false }); got == nil || got.Slot != personal.Slot {
		t.Fatalf("personal's 5-hour window has reset: it has room, got %+v", got)
	}
}

// Claude's "shell" status: its turn is over, background commands still run.
// That's quiet (a hot upgrade never touches Claude) and not a running turn.
func TestShellStatusIsNotATurn(t *testing.T) {
	t.Cleanup(func() { scriptedState = nil })
	o := claudeState
	t.Cleanup(func() { claudeState = o })
	claudeState = func(account.Account, int) (string, string, bool) { return "shell", "sid-9", true }
	c := &chat{active: personal}
	if c.running(true) {
		t.Fatal("shell: no turn running")
	}
	if !c.quietForHandoff(true) {
		t.Fatal("shell: quiet enough to hand over")
	}
	claudeState = func(account.Account, int) (string, string, bool) { return "busy", "sid-9", true }
	if !c.running(false) || c.quietForHandoff(false) {
		t.Fatal("busy: a turn")
	}
}
