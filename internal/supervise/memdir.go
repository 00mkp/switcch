package supervise

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Claude's auto memory lives in <config dir>/projects/<project>/memory. In a
// switcch profile, projects/ is a link to the shared ~/.claude/projects (so a
// conversation can be resumed on any account), and Claude Code asks before
// writing through a link that leads outside its folders: an unattended chat
// stops at "This will modify … (outside working directory) via a symlink"
// every time it saves a memory. Pointing Claude at the real folder
// (autoMemoryDirectory) — the same folder, without the link — lets it write
// its memory as usual (realMemoryDir).

// gitCommonDir is git's common dir for dir ("" outside a repository) — a seam.
var gitCommonDir = func(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gitTopLevel is the top folder of dir's work tree ("" outside one) — a seam.
var gitTopLevel = func(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// memoryRoot is the folder Claude names a chat's memory after: the
// repository (its main work tree, so worktrees and subfolders share one
// memory), else the chat's own folder.
func memoryRoot(cwd string) string {
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	top := gitTopLevel(cwd)
	if top == "" {
		return cwd
	}
	common := gitCommonDir(cwd)
	if filepath.Base(common) == ".git" && (filepath.Dir(common) == top || linkedWorktree(top, common)) {
		return filepath.Dir(common)
	}
	return top
}

// linkedWorktree: top is a worktree of the repository at common, by links that
// agree both ways — top/.git names a folder under common/worktrees/ whose
// gitdir names top/.git back. A .git file is only a pointer: one that names
// another repository on its own mustn't steer the chat into that
// repository's memory.
func linkedWorktree(top, common string) bool {
	b, err := os.ReadFile(filepath.Join(top, ".git"))
	if err != nil {
		return false
	}
	wt, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return false
	}
	if !filepath.IsAbs(wt) {
		wt = filepath.Join(top, wt)
	}
	wt, err1 := filepath.EvalSymlinks(wt)
	worktrees, err2 := filepath.EvalSymlinks(filepath.Join(common, "worktrees"))
	if err1 != nil || err2 != nil || filepath.Dir(wt) != worktrees {
		return false
	}
	back, err := os.ReadFile(filepath.Join(wt, "gitdir"))
	if err != nil {
		return false
	}
	p := strings.TrimSpace(string(back))
	if !filepath.IsAbs(p) {
		p = filepath.Join(wt, p)
	}
	p, err = filepath.EvalSymlinks(p)
	self, err3 := filepath.EvalSymlinks(filepath.Join(top, ".git"))
	return err == nil && err3 == nil && p == self
}

var notAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// projectKey is Claude's folder name for a path ("" for a long path, which
// Claude shortens in a way switcch doesn't reproduce).
func projectKey(p string) string {
	k := notAlnum.ReplaceAllString(p, "-")
	if len(k) > 200 {
		return ""
	}
	return k
}

// realMemoryDir is the chat's memory folder with the profile's projects link
// resolved, or "" when there's no link to resolve (or no name to give).
func realMemoryDir(profileDir, cwd string) string {
	link := filepath.Join(profileDir, "projects")
	fi, err := os.Lstat(link)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	real, err := filepath.EvalSymlinks(link)
	if err != nil {
		return ""
	}
	key := projectKey(memoryRoot(cwd))
	if key == "" {
		return ""
	}
	return filepath.Join(real, key, "memory")
}

// setsMemoryDir: a settings file that already says where memory goes.
func setsMemoryDir(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	_, ok := m["autoMemoryDirectory"]
	return ok
}

// withMemoryDir adds autoMemoryDirectory=dir to Claude's arguments — merged
// into the chat's own --settings (Claude uses only the last one), or as a new
// --settings. A settings file is merged into a private copy in privDir (an
// owner-only folder), never onto the command line, where any process could
// read what it holds. Left alone when dir is "", when the chat's settings
// already say where memory goes, or when its --settings can't be read.
func withMemoryDir(args []string, dir, privDir string) []string {
	if dir == "" {
		return args
	}
	at, val := -1, ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			i = len(args) // the prompt follows: no options past here
		case a == "--settings" && i+1 < len(args):
			at, val = i, args[i+1]
			i++
		case strings.HasPrefix(a, "--settings="):
			at, val = i, strings.TrimPrefix(a, "--settings=")
		}
	}
	m := map[string]any{}
	fromFile := false
	if at >= 0 {
		raw := []byte(val)
		if !strings.HasPrefix(strings.TrimSpace(val), "{") { // a file
			fromFile = true
			if privDir == "" {
				return args
			}
			b, err := os.ReadFile(val)
			if err != nil {
				return args
			}
			raw = b
		}
		if json.Unmarshal(raw, &m) != nil {
			return args
		}
		if _, ok := m["autoMemoryDirectory"]; ok {
			return args // the chat says where its memory goes
		}
	}
	m["autoMemoryDirectory"] = dir
	b, err := json.Marshal(m)
	if err != nil {
		return args
	}
	value := string(b)
	if fromFile {
		p := filepath.Join(privDir, "settings.json")
		tmp := p + ".tmp"
		if os.WriteFile(tmp, b, 0o600) != nil || os.Chmod(tmp, 0o600) != nil || os.Rename(tmp, p) != nil {
			_ = os.Remove(tmp)
			return args
		}
		value = p
	}
	out := slicesClone(args)
	switch {
	case at < 0:
		return append([]string{"--settings", value}, out...)
	case out[at] == "--settings":
		out[at+1] = value
	default:
		out[at] = "--settings=" + value
	}
	return out
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

// memoryDirArgs: Claude's arguments for a start on profileDir in cwd, with its
// memory pointed at the real folder — unless a settings file already sets it
// (the user's, or the project's).
func memoryDirArgs(args []string, profileDir, cwd, privDir string) []string {
	dir := realMemoryDir(profileDir, cwd)
	if dir == "" {
		return args // no link to get around
	}
	root := memoryRoot(cwd)
	for _, p := range []string{
		filepath.Join(profileDir, "settings.json"), filepath.Join(profileDir, "settings.local.json"),
		filepath.Join(root, ".claude", "settings.json"), filepath.Join(root, ".claude", "settings.local.json"),
		filepath.Join(cwd, ".claude", "settings.json"), filepath.Join(cwd, ".claude", "settings.local.json"),
	} {
		if setsMemoryDir(p) {
			return args
		}
	}
	return withMemoryDir(args, dir, privDir)
}
