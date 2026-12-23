package supervise

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func noGit(*testing.T) {} // memoryRoot reads the files: a temp folder is in no repository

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
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(base, "repo")
	_ = os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	_ = os.MkdirAll(filepath.Join(repo, "a", "b"), 0o700)
	if got := memoryRoot(filepath.Join(repo, "a", "b")); got != repo {
		t.Fatalf("a subfolder: the repository's memory, got %s", got)
	}
	plain := filepath.Join(base, "plain")
	_ = os.MkdirAll(plain, 0o700)
	if got := memoryRoot(plain); got != plain {
		t.Fatalf("outside a repository: the folder itself, got %s", got)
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
	got := withMemoryDir([]string{"--settings", `{"outputStyle":"Teammate"}`, "--resume", "s1"}, "/m", "")
	m := settingsOf(t, got)
	if m["outputStyle"] != "Teammate" || m["autoMemoryDirectory"] != "/m" || strings.Count(strings.Join(got, " "), "--settings") != 1 {
		t.Fatalf("merged into the one --settings: %q", got)
	}
	if !slices.Equal(got[2:], []string{"--resume", "s1"}) {
		t.Fatalf("other arguments untouched: %q", got)
	}
	// No --settings: one is added.
	if m := settingsOf(t, withMemoryDir([]string{"--resume", "s1"}, "/m", "")); m["autoMemoryDirectory"] != "/m" {
		t.Fatal("added")
	}
	// --settings=…
	if got := withMemoryDir([]string{`--settings={"a":1}`}, "/m", ""); len(got) != 1 || !strings.Contains(got[0], `"autoMemoryDirectory":"/m"`) || !strings.Contains(got[0], `"a":1`) {
		t.Fatalf("--settings= form: %q", got)
	}
	// A settings file (it may hold secrets): merged into a private copy, and
	// only its path goes on the command line.
	f := filepath.Join(t.TempDir(), "s.json")
	_ = os.WriteFile(f, []byte(`{"outputStyle":"X","env":{"TOKEN":"secret"}}`), 0o600)
	priv := t.TempDir()
	got = withMemoryDir([]string{"--settings", f}, "/m", priv)
	if strings.Contains(strings.Join(got, " "), "secret") || got[1] != filepath.Join(priv, "settings.json") {
		t.Fatalf("a file's contents never go on the command line: %q", got)
	}
	b, _ := os.ReadFile(got[1])
	fi, _ := os.Stat(got[1])
	var fm map[string]any
	if json.Unmarshal(b, &fm) != nil || fm["outputStyle"] != "X" || fm["autoMemoryDirectory"] != "/m" || fm["env"] == nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("merged private copy (0600): %s %v", b, fi.Mode())
	}
	if got := withMemoryDir([]string{"--settings", f}, "/m", ""); !slices.Equal(got, []string{"--settings", f}) {
		t.Fatalf("no private folder: the file is left as is, got %q", got)
	}
}

func TestWithMemoryDirLeavesTheChatsOwnChoice(t *testing.T) {
	in := []string{"--settings", `{"autoMemoryDirectory":"/mine"}`}
	if got := withMemoryDir(in, "/m", ""); !slices.Equal(got, in) {
		t.Fatalf("the chat's own memory folder stays: %q", got)
	}
	bad := []string{"--settings", "{not json"}
	if got := withMemoryDir(bad, "/m", ""); !slices.Equal(got, bad) {
		t.Fatalf("unreadable settings: untouched: %q", got)
	}
	if got := withMemoryDir([]string{"--resume", "s"}, "", ""); !slices.Equal(got, []string{"--resume", "s"}) {
		t.Fatal("no folder: untouched")
	}
	// Past "--" it's the prompt, not options.
	p := []string{"--resume", "s", "--", "--settings", "x"}
	got := withMemoryDir(p, "/m", "")
	if got[0] != "--settings" || !slices.Equal(got[2:], p) {
		t.Fatalf("a prompt that looks like an option is left alone: %q", got)
	}
}

func TestMemoryDirArgsRespectsASettingsFile(t *testing.T) {
	noGit(t)
	profile, _ := profileWithLink(t)
	cwd := t.TempDir()
	if got := memoryDirArgs(nil, profile, cwd, ""); len(got) != 2 {
		t.Fatalf("set: %q", got)
	}
	_ = os.WriteFile(filepath.Join(profile, "settings.json"), []byte(`{"autoMemoryDirectory":"~/mem"}`), 0o600)
	if got := memoryDirArgs(nil, profile, cwd, ""); len(got) != 0 {
		t.Fatalf("the user's settings say where memory goes: left alone, got %q", got)
	}
}

// A real worktree shares its repository's memory; a .git file that merely
// points at another repository doesn't get that repository's memory.
func TestWorktreeLinkMustAgreeBothWays(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo, wt, fake := filepath.Join(base, "repo"), filepath.Join(base, "wt"), filepath.Join(base, "fake")
	run := func(dir string, a ...string) {
		cmd := exec.Command("git", a...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	_ = os.MkdirAll(repo, 0o700)
	run(repo, "init", "-q")
	run(repo, "commit", "-q", "--allow-empty", "-m", "x")
	run(repo, "worktree", "add", "-q", wt)
	if got := memoryRoot(filepath.Join(wt)); got != repo {
		t.Fatalf("a real worktree: the repository's memory, got %s", got)
	}
	// A folder whose .git just points at the repository's worktree entry.
	_ = os.MkdirAll(fake, 0o700)
	_ = os.WriteFile(filepath.Join(fake, ".git"), []byte("gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt")+"\n"), 0o600)
	if got := memoryRoot(fake); got == repo {
		t.Fatal("a one-way pointer must not get the repository's memory")
	}
}

// A repository whose own config points git's work tree (core.worktree) at
// another project doesn't get that project's memory.
func TestCoreWorktreeDoesNotSteerMemory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	base, _ := filepath.EvalSymlinks(t.TempDir())
	victim, evil := filepath.Join(base, "victim"), filepath.Join(base, "evil")
	for _, d := range []string{victim, evil} {
		_ = os.MkdirAll(d, 0o700)
		cmd := exec.Command("git", "init", "-q")
		cmd.Dir = d
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
	}
	cmd := exec.Command("git", "config", "core.worktree", victim)
	cmd.Dir = evil
	_ = cmd.Run()
	if got := memoryRoot(evil); got != evil {
		t.Fatalf("core.worktree must not pick another project's memory: got %s", got)
	}
}
