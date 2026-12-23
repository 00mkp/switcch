//go:build darwin

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/00mkp/switcch/internal/supervise"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/oauth"
	"github.com/00mkp/switcch/internal/session"
	"github.com/00mkp/switcch/internal/usage"
)

func TestStatusJSON(t *testing.T) {
	accts := []account.Account{{Slot: 1, Email: "a@x.com", Alias: "personal"}}
	sessions := []session.Session{{Slot: 1, PID: 99, Cwd: "/p"}}
	usageOf := func(account.Account) (usage.Usage, error) {
		return usage.Usage{
			FiveHour: usage.Window{Utilization: 7},
			SevenDay: usage.Window{Utilization: 11},
			Models:   []usage.ModelCap{{Model: "Fable", Percent: 100, Active: true}},
		}, nil
	}
	b, err := statusJSON(accts, sessions, usageOf, func(account.Account) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Accounts []struct {
			Slot     int    `json:"slot"`
			Email    string `json:"email"`
			Alias    string `json:"alias"`
			FiveHour struct {
				Utilization float64 `json:"utilization"`
			} `json:"fiveHour"`
			Models []struct {
				Model   string  `json:"model"`
				Percent float64 `json:"percent"`
			} `json:"models"`
			Sessions []struct {
				PID int    `json:"pid"`
				Cwd string `json:"cwd"`
			} `json:"sessions"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatalf("status json did not parse: %v\n%s", err, b)
	}
	if len(parsed.Accounts) != 1 {
		t.Fatalf("accounts = %d", len(parsed.Accounts))
	}
	a := parsed.Accounts[0]
	if a.Slot != 1 || a.Email != "a@x.com" || a.FiveHour.Utilization != 7 {
		t.Fatalf("account = %+v", a)
	}
	if len(a.Models) != 1 || a.Models[0].Model != "Fable" {
		t.Fatalf("models = %+v", a.Models)
	}
	if len(a.Sessions) != 1 || a.Sessions[0].PID != 99 {
		t.Fatalf("sessions = %+v", a.Sessions)
	}
	if strings.Contains(string(b), "accessToken") || strings.Contains(string(b), "refreshToken") {
		t.Fatal("status --json leaked a secret field")
	}
}

func TestRenderList(t *testing.T) {
	accts := []account.Account{
		{Slot: 1, Email: "a@x.com", Alias: "personal"},
		{Slot: 2, Email: "b@y.com", Alias: "work"},
	}
	sessions := []session.Session{{Slot: 2, PID: 123, Cwd: "/w"}}
	usageOf := func(a account.Account) (usage.Usage, error) {
		if a.Slot == 1 {
			return usage.Usage{}, errors.New("token expired") // personal: usage unavailable
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: 3}, SevenDay: usage.Window{Utilization: 5}}, nil
	}
	out := renderList(accts, sessions, usageOf)

	if !strings.Contains(out, "personal") || !strings.Contains(out, "work") {
		t.Fatalf("missing account labels:\n%s", out)
	}
	// personal's usage failed — it must say so, not silently show nothing.
	if !strings.Contains(out, "unavailable") {
		t.Fatalf("personal usage failure should surface 'unavailable':\n%s", out)
	}
	// work shows its numbers and its session.
	if !strings.Contains(out, "3%") || !strings.Contains(out, "5-hour") {
		t.Fatalf("missing work usage numbers:\n%s", out)
	}
	if !strings.Contains(out, "/w") || !strings.Contains(out, "123") {
		t.Fatalf("missing the work session:\n%s", out)
	}
}

// switcch list shows when each window resets, and says so when a plan has no
// 5-hour window (rather than "0%").
func TestRenderListResetsAndNoFiveHour(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	o := listNow
	t.Cleanup(func() { listNow = o })
	listNow = func() time.Time { return now }
	accts := []account.Account{{Slot: 1, Email: "a@x.com", Alias: "personal"}, {Slot: 2, Email: "b@y.com", Alias: "work"}}
	usageOf := func(a account.Account) (usage.Usage, error) {
		if a.Slot == 1 {
			return usage.Usage{FiveHour: usage.Window{Absent: true}, SevenDay: usage.Window{Utilization: 47, HasReset: true, ResetsAt: now.Add(4*24*time.Hour + 2*time.Hour)}}, nil
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: 99, HasReset: true, ResetsAt: now.Add(2*time.Hour + 29*time.Minute)},
			SevenDay: usage.Window{Utilization: 88, HasReset: true, ResetsAt: now.Add(4*24*time.Hour + 17*time.Hour)}}, nil
	}
	out := renderList(accts, nil, usageOf)
	for _, want := range []string{"no 5-hour limit", "resets in 2h 29m", "99%", "88%", "resets in 4d 2h", "47%"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "  0%") {
		t.Fatalf("no 5-hour window must not show as 0%%:\n%s", out)
	}
}

func init() { chatStateOf = func(int) string { return "" } } // never the real runtime folder

// switcch list names each chat: the name you set, one Claude made up (marked
// "(auto)"), or "chat" + the start of its conversation id.
func TestRenderListNamesChats(t *testing.T) {
	o := chatNameOf
	t.Cleanup(func() { chatNameOf = o })
	chatNameOf = func(_ account.Account, pid int) (string, bool) {
		switch pid {
		case 1:
			return "[LS] ORCHESTRATOR", false
		case 2:
			return "downloads-c2", true
		}
		return "", false
	}
	accts := []account.Account{{Slot: 2, Email: "b@y.com", Alias: "work"}}
	sessions := []session.Session{{Slot: 2, PID: 1, Cwd: "/w"}, {Slot: 2, PID: 2, Cwd: "/d"}, {Slot: 2, PID: 3, Cwd: "/w", SessionID: "a3be1e60-9185-4b23"}, {Slot: 2, PID: 4, Cwd: "/w"}}
	out := renderList(accts, sessions, func(account.Account) (usage.Usage, error) { return usage.Usage{}, nil })
	for _, want := range []string{"[LS] ORCHESTRATOR", "downloads-c2 (auto)", "chat a3be1e60", "chat (starting)", "pid 1 ", "/d"} {
		if !strings.Contains(out, want) {
			t.Fatalf("list is missing %q:\n%s", want, out)
		}
	}
	b, _ := statusJSON(accts, sessions, func(account.Account) (usage.Usage, error) { return usage.Usage{}, nil }, func(account.Account) bool { return false })
	if !strings.Contains(string(b), `"name": "[LS] ORCHESTRATOR"`) || !strings.Contains(string(b), `"nameAuto": true`) {
		t.Fatalf("status --json carries the names:\n%s", b)
	}
}

func TestFriendlyLaunchErrorInvalidGrant(t *testing.T) {
	wrapped := fmt.Errorf("launch: refresh slot 2: %w", oauth.ErrInvalidGrant)
	msg := friendlyLaunchError("work", wrapped).Error()
	if !strings.Contains(msg, "switcch add") || !strings.Contains(msg, "work") {
		t.Fatalf("message = %q, want it to mention `switcch add` and the account", msg)
	}
}

func TestFriendlyLaunchErrorOther(t *testing.T) {
	other := errors.New("boom")
	if got := friendlyLaunchError("work", other); got != other {
		t.Fatalf("non-invalid_grant error should pass through unchanged, got %v", got)
	}
}

func TestRoute(t *testing.T) {
	cases := []struct {
		args      []string
		kind, ref string
		wantErr   bool
	}{
		{args: []string{"add"}, kind: "add"},
		{args: []string{"accounts"}, kind: "accounts"},
		{args: []string{"list"}, kind: "list"},
		{args: []string{"remove", "work"}, kind: "remove", ref: "work"},
		{args: []string{"status", "--json"}, kind: "status"},
		{args: []string{"help"}, kind: "help"},
		{args: []string{"--help"}, kind: "help"},
		{args: []string{"work"}, kind: "launch", ref: "work"},
		{args: []string{}, wantErr: true},
		{args: []string{"remove"}, wantErr: true}, // remove needs a ref
	}
	for _, c := range cases {
		cmd, err := route(c.args)
		if c.wantErr {
			if err == nil {
				t.Fatalf("args %v: want usage error", c.args)
			}
			continue
		}
		if err != nil {
			t.Fatalf("args %v: unexpected error %v", c.args, err)
		}
		if cmd.kind != c.kind {
			t.Fatalf("args %v: kind = %q, want %q", c.args, cmd.kind, c.kind)
		}
		if cmd.ref != c.ref {
			t.Fatalf("args %v: ref = %q, want %q", c.args, cmd.ref, c.ref)
		}
	}
}

func TestUnknownRefError(t *testing.T) {
	msg := unknownRefError("satatus").Error()
	if !strings.Contains(msg, "satatus") {
		t.Fatalf("message should name the input: %q", msg)
	}
	if !strings.Contains(msg, "command") || !strings.Contains(msg, "accounts") {
		t.Fatalf("message should mention it's neither a command nor account and point to `accounts`: %q", msg)
	}
}

func TestRouteAddAlias(t *testing.T) {
	cmd, err := route([]string{"add", "--alias", "work"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.alias != "work" {
		t.Fatalf("alias = %q, want work", cmd.alias)
	}
}

func TestRouteLaunchForwardsClaudeArgs(t *testing.T) {
	cmd, err := route([]string{"work", "--resume"})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.kind != "launch" || cmd.ref != "work" {
		t.Fatalf("got %+v", cmd)
	}
	if len(cmd.claudeArgs) != 1 || cmd.claudeArgs[0] != "--resume" {
		t.Fatalf("claudeArgs = %v, want [--resume]", cmd.claudeArgs)
	}
}

func TestRouteLaunchFailoverFlags(t *testing.T) {
	c, err := route([]string{"work", "--fallback", "other,personal", "--threshold", "80", "--trigger", "reactive", "--mode", "advisory", "--", "--resume"})
	if err != nil {
		t.Fatal(err)
	}
	if c.kind != "launch" || c.ref != "work" {
		t.Fatalf("got %+v", c)
	}
	if len(c.fallback) != 2 || c.fallback[0] != "other" || c.fallback[1] != "personal" {
		t.Fatalf("fallback override = %v", c.fallback)
	}
	if c.threshold != "80" || c.trigger != "reactive" || c.mode != "advisory" {
		t.Fatalf("flags = %+v", c)
	}
	if len(c.claudeArgs) != 1 || c.claudeArgs[0] != "--resume" {
		t.Fatalf("claudeArgs = %v", c.claudeArgs)
	}
	p, _ := route([]string{"work", "--pin", "--model", "opus"})
	if !p.pin {
		t.Fatal("--pin not parsed")
	}
	if len(p.claudeArgs) != 2 || p.claudeArgs[0] != "--model" {
		t.Fatalf("unknown flags should pass through to claude, got %v", p.claudeArgs)
	}
	if _, err := route([]string{"work", "--threshold"}); err == nil {
		t.Fatal("--threshold without a value must error")
	}
}

func TestRouteFallbackAndConfig(t *testing.T) {
	c, err := route([]string{"fallback", "work", "personal", "other"})
	if err != nil || c.kind != "fallback" || c.ref != "work" || len(c.refs) != 2 || c.clear {
		t.Fatalf("fallback set: %+v %v", c, err)
	}
	c, err = route([]string{"fallback", "work", "--clear"})
	if err != nil || !c.clear {
		t.Fatalf("fallback clear: %+v %v", c, err)
	}
	if _, err := route([]string{"fallback", "work"}); err == nil {
		t.Fatal("fallback with no targets and no --clear must error")
	}
	c, err = route([]string{"config", "set", "threshold", "85"})
	if err != nil || c.kind != "config-set" || c.key != "threshold" || c.value != "85" {
		t.Fatalf("config set: %+v %v", c, err)
	}
	c, err = route([]string{"config", "show"})
	if err != nil || c.kind != "config-show" {
		t.Fatalf("config show: %+v %v", c, err)
	}
}

func TestRouteSetupAndUninstallHooks(t *testing.T) {
	if c, err := route([]string{"setup"}); err != nil || c.kind != "setup" {
		t.Fatalf("setup: %+v %v", c, err)
	}
	if c, err := route([]string{"uninstall-hooks"}); err != nil || c.kind != "uninstall-hooks" {
		t.Fatalf("uninstall-hooks: %+v %v", c, err)
	}
}

func TestResolvePool(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, _ := account.Load()
	s.Add(account.Account{Email: "p@x.com", Alias: "personal"})
	s.Add(account.Account{Email: "w@x.com", Alias: "work"})
	s.Add(account.Account{Email: "o@x.com", Alias: "other"})
	_ = s.SetFallback("work", []string{"personal"})
	w, _ := s.Resolve("work")

	names := func(p []account.Account) string {
		var n []string
		for _, a := range p {
			n = append(n, a.Alias)
		}
		return strings.Join(n, ",")
	}
	if p, _ := resolvePool(s, w, command{}); names(p) != "work,personal" {
		t.Fatalf("configured pool = %s", names(p))
	}
	if p, _ := resolvePool(s, w, command{pin: true}); names(p) != "work" {
		t.Fatalf("--pin pool = %s", names(p))
	}
	if p, _ := resolvePool(s, w, command{fallback: []string{"other"}}); names(p) != "work,other" {
		t.Fatalf("--fallback override pool = %s", names(p))
	}
	if _, err := resolvePool(s, w, command{fallback: []string{"nope"}}); err == nil {
		t.Fatal("unknown --fallback account must error")
	}
}

func TestEffectiveConfigAppliesFlagOverrides(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	c, err := effectiveConfig(command{threshold: "75", trigger: "reactive"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Threshold != 75 || c.Trigger != "reactive" || c.Mode != "auto" {
		t.Fatalf("effective config = %+v", c)
	}
	if _, err := effectiveConfig(command{threshold: "500"}); err == nil {
		t.Fatal("invalid --threshold must error")
	}
}

func TestHookExePrefersStablePathEntry(t *testing.T) {
	d := t.TempDir()
	cellar := filepath.Join(d, "cellar", "1.0", "switcch")
	bin := filepath.Join(d, "bin", "switcch")
	other := filepath.Join(d, "other", "switcch")
	for _, p := range []string{cellar, other} {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(p), 0o755)
	}
	_ = os.MkdirAll(filepath.Dir(bin), 0o755)
	if err := os.Symlink(cellar, bin); err != nil {
		t.Fatal(err)
	}
	look := func(p string) func(string) (string, error) {
		return func(string) (string, error) { return p, nil }
	}
	if got := hookExe(cellar, look(bin)); got != bin {
		t.Fatalf("PATH entry resolving to this binary should win: %q", got)
	}
	if got := hookExe(cellar, look(other)); got != cellar {
		t.Fatalf("an unrelated PATH switcch must not be used: %q", got)
	}
	if got := hookExe(bin, func(string) (string, error) { return "", errors.New("nope") }); got != bin {
		t.Fatalf("without a PATH match the exe is used unresolved: %q", got)
	}
}

func TestStatusJSONSchema(t *testing.T) {
	accts := []account.Account{{Slot: 1, Email: "w@x.com", Alias: "work"}, {Slot: 2, Email: "p@x.com"}}
	sessions := []session.Session{{Slot: 2, PID: 7, Cwd: "/c", SessionID: "sid-7", Pool: []int{2, 1}}}
	usageOf := func(a account.Account) (usage.Usage, error) {
		if a.Slot == 2 {
			return usage.Usage{}, errors.New("401")
		}
		return usage.Usage{FiveHour: usage.Window{Utilization: 42}}, nil
	}
	limited := func(a account.Account) bool { return a.Slot == 1 }
	b, err := statusJSON(accts, sessions, usageOf, limited)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["schema"] != float64(1) {
		t.Fatalf("schema = %v", m["schema"])
	}
	accs := m["accounts"].([]any)
	a0, a1 := accs[0].(map[string]any), accs[1].(map[string]any)
	if a0["limited"] != true || a1["limited"] != false {
		t.Fatalf("limited flags: %v %v", a0["limited"], a1["limited"])
	}
	if ms, ok := a0["models"].([]any); !ok || len(ms) != 0 {
		t.Fatalf("models must be [] when usage has no model caps, got %#v", a0["models"])
	}
	if s, ok := a0["sessions"].([]any); !ok || len(s) != 0 {
		t.Fatalf("an account with no sessions must have sessions: [], got %#v", a0["sessions"])
	}
	if a1["usageError"] == nil {
		t.Fatal("usage failure must be reported")
	}
	s := a1["sessions"].([]any)[0].(map[string]any)
	if s["sessionId"] != "sid-7" || len(s["pool"].([]any)) != 2 {
		t.Fatalf("session must carry sessionId and pool even when usage failed: %v", s)
	}
}

func TestConfigTextListsEveryKey(t *testing.T) {
	c := config.Defaults()
	c.EventCommand = "cat >> /tmp/e"
	out := configText(c)
	for _, k := range []string{"trigger", "threshold", "mode", "prepare", "turnOverrun", "idleMove", "stampOwner", "keepBackgroundWork", "notice", "eventCommand", "waitForReset", "modelFallback", "modelNotice", "resumeMessage", "cat >> /tmp/e", "sonnet", "notify", "returnHome", "returnAfterManualMove"} {
		if !strings.Contains(out, k) {
			t.Fatalf("config show is missing %q:\n%s", k, out)
		}
	}
	if !strings.Contains(usageText, "waitForReset") || !strings.Contains(usageText, "eventCommand") || !strings.Contains(usageText, "turnOverrun") || !strings.Contains(usageText, "--overrun") {
		t.Fatal("help must name the new settings")
	}
}

func TestVersionString(t *testing.T) {
	if v := versionString(nil, "v1.2.0"); v != "v1.2.0" {
		t.Fatalf("ldflag wins: %q", v)
	}
	if v := versionString(&debug.BuildInfo{Main: debug.Module{Version: "v0.5.0"}}, ""); v != "v0.5.0" {
		t.Fatalf("go install version: %q", v)
	}
	if v := versionString(&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, ""); v != "dev" {
		t.Fatalf("local build: %q", v)
	}
	if v := versionString(nil, ""); v != "dev" {
		t.Fatalf("no info: %q", v)
	}
	if c, err := route([]string{"version"}); err != nil || c.kind != "version" {
		t.Fatalf("route version: %+v %v", c, err)
	}
}

const sampleMCPList = `Checking MCP server health…

claude.ai Gmail: https://gmailmcp.googleapis.com/mcp/v1 - ✔ Connected
claude.ai Jira: https://mcp.atlassian.com/v1/mcp - ⊘ Disabled for this project (re-enable via /mcp)
plugin:context7:context7: https://mcp.context7.com/mcp (HTTP) - ! Needs authentication
linear-dotwork: https://mcp.linear.app/mcp (HTTP) - ⏸ Pending approval (run ` + "`claude`" + ` to approve)
broken: npx foo - ✗ Failed to connect
`

func TestParseMCPList(t *testing.T) {
	got := parseMCPList(sampleMCPList)
	want := map[string]string{
		"claude.ai Gmail":          "ok",
		"claude.ai Jira":           "off here",
		"plugin:context7:context7": "needs login",
		"linear-dotwork":           "needs approval",
		"broken":                   "failed",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestRenderMCPTable(t *testing.T) {
	out := renderMCPTable([]string{"normal claude", "work"}, []map[string]string{
		{"claude.ai Gmail": "ok", "dotwork": "needs login"},
		{"dotwork": "needs login"},
	}, []string{"", ""})
	lines := strings.Split(out, "\n")
	if !strings.Contains(out, "normal") || !strings.Contains(out, "work") {
		t.Fatalf("header missing:\n%s", out)
	}
	var gmail string
	for _, l := range lines {
		if strings.HasPrefix(l, "claude.ai Gmail") {
			gmail = l
		}
	}
	if !strings.Contains(gmail, "ok") || !strings.Contains(gmail, "MISSING") {
		t.Fatalf("a server one account lacks must be flagged MISSING:\n%s", out)
	}
	if !strings.Contains(out, "work lacks 1 that normal claude has: claude.ai Gmail") {
		t.Fatalf("summary must list what each account lacks compared with normal claude:\n%s", out)
	}
	if out2 := renderMCPTable([]string{"normal", "work"}, []map[string]string{{}, {}}, []string{"", "exit 1: not logged in"}); !strings.Contains(out2, "not logged in") {
		t.Fatalf("a column that couldn't be listed must say why:\n%s", out2)
	}
	if c, err := route([]string{"mcp"}); err != nil || c.kind != "mcp" {
		t.Fatalf("route mcp: %+v %v", c, err)
	}
}

func TestRouteNotifyTest(t *testing.T) {
	if c, err := route([]string{"notify", "test"}); err != nil || c.kind != "notify-test" {
		t.Fatalf("route notify test: %+v %v", c, err)
	}
	if _, err := route([]string{"notify"}); err == nil {
		t.Fatal("bare 'notify' needs a subcommand")
	}
}

func TestSetupNotifierMessage(t *testing.T) {
	if m := setupNotifierMessage(errors.New("swiftc not found"), "", nil); !strings.Contains(m, "Script Editor") {
		t.Fatalf("install failed: %q", m)
	}
	if m := setupNotifierMessage(nil, "authorized", nil); !strings.Contains(m, "Installed") || strings.Contains(m, "System Settings") {
		t.Fatalf("allowed: %q", m)
	}
	for _, st := range []string{"denied", "notDetermined"} {
		if m := setupNotifierMessage(nil, st, nil); !strings.Contains(m, "System Settings → Notifications → switcch") {
			t.Fatalf("%s: setup must say how to turn notifications on, got %q", st, m)
		}
	}
}

func TestIconNote(t *testing.T) {
	if n := iconNote(false); !strings.Contains(n, "without its icon") {
		t.Fatalf("iconNote(false) = %q", n)
	}
	if n := iconNote(true); n != "" {
		t.Fatalf("iconNote(true) = %q", n)
	}
}

func TestMakeReloadOverridesWin(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, _ := account.Load()
	s.Add(account.Account{Email: "w@x.com", Alias: "work"})
	s.Add(account.Account{Email: "p@x.com", Alias: "personal"})
	_ = s.Save()
	w, _ := s.Resolve("work")
	reload := makeReload(command{threshold: "95"}, w)
	if _, _, changed, _ := reload(); changed {
		t.Fatal("nothing changed since launch")
	}
	if err := config.Set("threshold", "50"); err != nil {
		t.Fatal(err)
	}
	bump(t, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "switcch", "config.json"))
	c, pool, changed, err := reload()
	if err != nil || !changed || c.Threshold != 95 {
		t.Fatalf("a change is picked up, and the launch override (95) still wins: %+v %v %v", c.Threshold, changed, err)
	}
	if len(pool) != 1 || pool[0].Alias != "work" {
		t.Fatalf("pool = %+v", pool)
	}
	_ = s.SetFallback("work", []string{"personal"})
	_ = s.Save()
	bump(t, filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "switcch", "state.json"))
	if _, pool, changed, _ := reload(); !changed || len(pool) != 2 {
		t.Fatalf("a fallback added later is picked up: %+v %v", pool, changed)
	}
	if _, _, changed, _ := reload(); changed {
		t.Fatal("no change since the last reload")
	}
}

// bump moves a file's mtime forward so a change is visible even within the
// filesystem's timestamp resolution.
func bump(t *testing.T, p string) {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	next := fi.ModTime().Add(2 * time.Second)
	_ = os.Chtimes(p, next, next)
}

func TestStatusLineRunner(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, hooks.LabelFile), []byte("work"), 0o600)
	in := func(k string) string {
		if k == "SWITCCH_SIGNAL_DIR" {
			return dir
		}
		return ""
	}
	out := func(string) string { return "" }
	cases := []struct {
		name, cmd, stdin string
		env              func(string) string
		want             string
	}{
		{"prefixed", "echo hi", "", in, "work · hi\n"},
		{"plain claude: unchanged", "echo hi", "", out, "hi\n"},
		{"failing script: label alone", "exit 3", "", in, "work"},
		{"multi-line: first line only", `printf 'a\nb\n'`, "", in, "work · a\nb\n"},
		{"stdin passed through", "cat", `{"model":"x"}`, in, `work · {"model":"x"}`},
		{"label only (no wrap)", "", "", in, "work"},
	}
	for _, c := range cases {
		if got := runStatusLine([]byte(c.stdin), c.cmd, c.env); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	o := statusTimeout
	t.Cleanup(func() { statusTimeout = o })
	statusTimeout = 100 * time.Millisecond
	start := time.Now()
	if got := runStatusLine(nil, "sleep 5", in); got != "work" || time.Since(start) > 2*time.Second {
		t.Fatalf("a hung script must not hang the status line: %q after %v", got, time.Since(start))
	}
}

func TestStatusLineScriptTimeout(t *testing.T) {
	// A real status-line script that runs something slow (here: sleep, then
	// echo) must not hold the status line past the timeout.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, hooks.LabelFile), []byte("work"), 0o600)
	env := func(k string) string {
		if k == "SWITCCH_SIGNAL_DIR" {
			return dir
		}
		return ""
	}
	o := statusTimeout
	t.Cleanup(func() { statusTimeout = o })
	statusTimeout = 100 * time.Millisecond
	start := time.Now()
	got := runStatusLine(nil, "sleep 5; echo x", env)
	if d := time.Since(start); d > 2*time.Second || got != "work" {
		t.Fatalf("got %q after %v: a script's slow children must not hang the status line", got, d)
	}
}

func TestRouteLimit(t *testing.T) {
	c, err := route([]string{"limit", "personal", "90"})
	if err != nil || c.kind != "limit" || c.ref != "personal" || c.value != "90" {
		t.Fatalf("got %+v, %v", c, err)
	}
	if c, err := route([]string{"limit", "personal", "--clear"}); err != nil || !c.clear {
		t.Fatalf("--clear: %+v, %v", c, err)
	}
	c, err = route([]string{"limit", "work", "95", "--prepare", "5", "--overrun", "off"})
	if err != nil || c.value != "95" || c.prepare != "5" || c.overrun != "off" {
		t.Fatalf("limit with rules: %+v, %v", c, err)
	}
	if c, err := route([]string{"limit", "work", "--overrun", "2"}); err != nil || c.value != "" || c.overrun != "2" {
		t.Fatalf("a rule alone: %+v, %v", c, err)
	}
	for _, bad := range [][]string{{"limit", "personal"}, {"limit", "personal", "abc"}, {"limit", "personal", "120"},
		{"limit", "work", "--prepare"}, {"limit", "work", "--prepare", "x"}, {"limit", "work", "--overrun", "lots"}, {"limit", "work", "95", "--clear"}} {
		if _, err := route(bad); err == nil {
			t.Fatalf("%v must be rejected", bad)
		}
	}
}

func TestInChatCommandsFromShell(t *testing.T) {
	// "switcch move" / "switcch use-reserve" are typed as a chat message; from a
	// shell (or "!" in Claude) they must explain that, not try to launch an
	// account called "move".
	for _, w := range []string{"move", "use-reserve"} {
		_, err := route([]string{w})
		if err == nil || !strings.Contains(err.Error(), "message") {
			t.Fatalf("%s from a shell: %v", w, err)
		}
	}
}

func TestRunSupervisedExecsOnHandoff(t *testing.T) {
	o1, o2 := superviseRun, execve
	t.Cleanup(func() { superviseRun, execve = o1, o2 })
	var adopts []string
	superviseRun = func(_ context.Context, o supervise.Options) error {
		adopts = append(adopts, o.Adopt)
		if len(adopts) == 1 {
			return &supervise.Handoff{Exe: "/new/switcch", State: "/sig/handoff.json"}
		}
		return nil
	}
	var gotExe string
	var gotArgv, gotEnv []string
	execve = func(exe string, argv, env []string) error {
		gotExe, gotArgv, gotEnv = exe, argv, env
		return errors.New("exec failed") // → the old binary adopts in-process
	}
	if err := runSupervised(supervise.Options{Exe: "/bin/switcch"}); err != nil {
		t.Fatal(err)
	}
	// argv[0] is the installed path (what ps shows), not the pinned copy exec'd.
	if gotExe != "/new/switcch" || gotArgv[0] != "/bin/switcch" || !slices.Equal(gotArgv[1:], os.Args[1:]) {
		t.Fatalf("exec the new switcch with the same arguments: %q %q", gotExe, gotArgv)
	}
	if !slices.Contains(gotEnv, "SWITCCH_ADOPT=/sig/handoff.json") {
		t.Fatal("the new switcch is told where the state is")
	}
	if len(adopts) != 2 || adopts[0] != "" || adopts[1] != "/sig/handoff.json" {
		t.Fatalf("exec failure: this process adopts the chat itself: %q", adopts)
	}
}

func TestTakeEnvRemovesIt(t *testing.T) {
	env := map[string]string{"SWITCCH_ADOPT": "/s"}
	v := takeEnv("SWITCCH_ADOPT", func(k string) string { return env[k] }, func(k string) error { delete(env, k); return nil })
	if v != "/s" || env["SWITCCH_ADOPT"] != "" {
		t.Fatalf("read once and removed (never passed on to Claude): %q %v", v, env)
	}
}

// The new switcch must take the chat over even when the launch can't be
// re-resolved (account removed, config broken): from the handed-over state.
func TestAdoptSurvivesUnresolvableLaunch(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // empty registry: "work" is unknown now
	dir := t.TempDir()
	st := filepath.Join(dir, "handoff.json")
	pool := []account.Account{{Slot: 2, Email: "w@x.com", Alias: "work"}}
	b, _ := json.Marshal(map[string]any{"schema": supervise.StateSchema, "sigDir": dir, "pid": 4242,
		"pool": pool, "config": config.Defaults(), "claudeArgs": []string{"--model", "opus"}, "exe": "/bin/switcch"})
	_ = os.WriteFile(st, b, 0o600)
	o1, o2 := superviseRun, adoptState
	t.Cleanup(func() { superviseRun, adoptState = o1, o2 })
	adoptState = st
	var got supervise.Options
	superviseRun = func(_ context.Context, o supervise.Options) error { got = o; return nil }
	if err := run([]string{"work", "--", "--model", "opus"}); err != nil {
		t.Fatalf("adopt must not fail on launch resolution: %v", err)
	}
	if got.Adopt != st || len(got.Pool) != 1 || got.Pool[0].Slot != 2 || got.Exe != "/bin/switcch" || !slices.Equal(got.ClaudeArgs, []string{"--model", "opus"}) {
		t.Fatalf("adopted from the handed-over state: %+v", got)
	}
}

// switcch list shows where a chat stands under it (away, going back, …).
func TestRenderListShowsChatState(t *testing.T) {
	o := chatStateOf
	t.Cleanup(func() { chatStateOf = o })
	chatStateOf = func(pid int) string {
		if pid == 1 {
			return "away from work since Tue 3:12 PM, moved by hand: stays"
		}
		return ""
	}
	accts := []account.Account{{Slot: 1, Email: "a@x.com", Alias: "personal"}}
	sessions := []session.Session{{Slot: 1, PID: 1, Cwd: "/w"}, {Slot: 1, PID: 2, Cwd: "/p"}}
	out := renderList(accts, sessions, func(account.Account) (usage.Usage, error) { return usage.Usage{}, nil })
	if !strings.Contains(out, "↳ away from work since Tue 3:12 PM, moved by hand: stays") || strings.Count(out, "↳") != 1 {
		t.Fatalf("one state line, under its chat:\n%s", out)
	}
}
