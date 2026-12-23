package supervise

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// noGit: the folder isn't in a repository.
func noGit(t *testing.T) {
	o1, o2 := gitCommonDir, gitTopLevel
	t.Cleanup(func() { gitCommonDir, gitTopLevel = o1, o2 })
	gitCommonDir = func(string) string { return "" }
	gitTopLevel = func(string) string { return "" }
}

// profileWithLink: a profile whose projects/ links to a shared folder.
func profileWithLink(t *testing.T) (profile, shared string) {
	base := t.TempDir()
	shared = filepath.Join(base, "dot-claude", "projects")
	profile = filepath.Join(base, "profile")
	_ = os.MkdirAll(shared, 0o700)
	_ = os.MkdirAll(profile, 0o700)
	if err := os.Symlink(shared, filepath.Join(profile, "projects")); err != nil {
		t.Fatal(err)
	}
	shared, _ = filepath.EvalSymlinks(shared)
	return profile, shared
}

func settingsOf(t *testing.T, args []string) map[string]any {
	t.Helper()
	i := slices.Index(args, "--settings")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("no --settings in %q", args)
	}
	m := map[string]any{}
	if err := json.Unmarshal([]byte(args[i+1]), &m); err != nil {
		t.Fatalf("--settings isn't JSON: %q", args[i+1])
	}
	return m
}

func TestProjectKeyMatchesClaude(t *testing.T) {
	// Seen from Claude Code 2.1.357: every non-alphanumeric becomes "-".
	for in, want := range map[string]string{
		"/Users/makspopov/Local/Personal/PersonalProjects/switcch":  "-Users-makspopov-Local-Personal-PersonalProjects-switcch",
		"/private/tmp/claude-501/s/325943476403/scratchpad/memtest": "-private-tmp-claude-501-s-325943476403-scratchpad-memtest",
		"/Users/me/.local/a_b c":                                    "-Users-me--local-a-b-c",
	} {
		if got := projectKey(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if projectKey("/"+strings.Repeat("a", 250)) != "" {
		t.Error("a name Claude would shorten: none")
	}
}

func TestMemoryRootIsTheRepository(t *testing.T) {
	o1, o2 := gitCommonDir, gitTopLevel
	t.Cleanup(func() { gitCommonDir, gitTopLevel = o1, o2 })
	gitCommonDir = func(string) string { return "/repo/.git" } // a worktree or subfolder of /repo
	gitTopLevel = func(string) string { return "/repo-worktree" }
	if got := memoryRoot("/repo-worktree/sub"); got != "/repo" {
		t.Fatalf("the main work tree names the memory: %s", got)
	}
	noGit(t)
	d := t.TempDir()
	real, _ := filepath.EvalSymlinks(d)
	if got := memoryRoot(d); got != real {
		t.Fatalf("outside a repository: the folder itself, %s", got)
	}
}

func TestRealMemoryDirResolvesTheLink(t *testing.T) {
	noGit(t)
	profile, shared := profileWithLink(t)
	cwd := t.TempDir()
	real, _ := filepath.EvalSymlinks(cwd)
	want := filepath.Join(shared, projectKey(real), "memory")
	if got := realMemoryDir(profile, cwd); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	plain := t.TempDir()
	_ = os.MkdirAll(filepath.Join(plain, "projects"), 0o700)
	if got := realMemoryDir(plain, cwd); got != "" {
		t.Fatalf("no link, nothing to resolve: %s", got)
	}
}

func TestWithMemoryDirMergesIntoTheChatsSettings(t *testing.T) {
	// The chat's own --settings (Claude uses only the last one): merged.
	got := withMemoryDir([]string{"--settings", `{"outputStyle":"Teammate"}`, "--resume", "s1"}, "/m")
	m := settingsOf(t, got)
	if m["outputStyle"] != "Teammate" || m["autoMemoryDirectory"] != "/m" || strings.Count(strings.Join(got, " "), "--settings") != 1 {
		t.Fatalf("merged into the one --settings: %q", got)
	}
	if !slices.Equal(got[2:], []string{"--resume", "s1"}) {
		t.Fatalf("other arguments untouched: %q", got)
	}
	// No --settings: one is added.
	if m := settingsOf(t, withMemoryDir([]string{"--resume", "s1"}, "/m")); m["autoMemoryDirectory"] != "/m" {
		t.Fatal("added")
	}
	// --settings=…
	if got := withMemoryDir([]string{`--settings={"a":1}`}, "/m"); len(got) != 1 || !strings.Contains(got[0], `"autoMemoryDirectory":"/m"`) || !strings.Contains(got[0], `"a":1`) {
		t.Fatalf("--settings= form: %q", got)
	}
	// A settings file: merged as inline JSON.
	f := filepath.Join(t.TempDir(), "s.json")
	_ = os.WriteFile(f, []byte(`{"outputStyle":"X"}`), 0o600)
	if m := settingsOf(t, withMemoryDir([]string{"--settings", f}, "/m")); m["outputStyle"] != "X" || m["autoMemoryDirectory"] != "/m" {
		t.Fatalf("file merged: %v", m)
	}
}

func TestWithMemoryDirLeavesTheChatsOwnChoice(t *testing.T) {
	in := []string{"--settings", `{"autoMemoryDirectory":"/mine"}`}
	if got := withMemoryDir(in, "/m"); !slices.Equal(got, in) {
		t.Fatalf("the chat's own memory folder stays: %q", got)
	}
	bad := []string{"--settings", "{not json"}
	if got := withMemoryDir(bad, "/m"); !slices.Equal(got, bad) {
		t.Fatalf("unreadable settings: untouched: %q", got)
	}
	if got := withMemoryDir([]string{"--resume", "s"}, ""); !slices.Equal(got, []string{"--resume", "s"}) {
		t.Fatal("no folder: untouched")
	}
	// Past "--" it's the prompt, not options.
	p := []string{"--resume", "s", "--", "--settings", "x"}
	got := withMemoryDir(p, "/m")
	if got[0] != "--settings" || !slices.Equal(got[2:], p) {
		t.Fatalf("a prompt that looks like an option is left alone: %q", got)
	}
}

func TestMemoryDirArgsRespectsASettingsFile(t *testing.T) {
	noGit(t)
	profile, _ := profileWithLink(t)
	cwd := t.TempDir()
	if got := memoryDirArgs(nil, profile, cwd); len(got) != 2 {
		t.Fatalf("set: %q", got)
	}
	_ = os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"autoMemoryDirectory":"~/mem"}`), 0o600)
	if got := memoryDirArgs(nil, profile, cwd); len(got) != 0 {
		t.Fatalf("the user's settings say where memory goes: left alone, got %q", got)
	}
}
