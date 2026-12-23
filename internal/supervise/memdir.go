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
	if common := gitCommonDir(cwd); filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	if top := gitTopLevel(cwd); top != "" {
		return top
	}
	return cwd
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
// --settings. Left alone when dir is "", when the chat's settings already say
// where memory goes, or when its --settings can't be read.
func withMemoryDir(args []string, dir string) []string {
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
	if at >= 0 {
		raw := []byte(val)
		if !strings.HasPrefix(strings.TrimSpace(val), "{") { // a file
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
	out := slicesClone(args)
	switch {
	case at < 0:
		return append([]string{"--settings", string(b)}, out...)
	case out[at] == "--settings":
		out[at+1] = string(b)
	default:
		out[at] = "--settings=" + string(b)
	}
	return out
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

// memoryDirArgs: Claude's arguments for a start on profileDir in cwd, with its
// memory pointed at the real folder — unless a settings file already sets it
// (the user's, or the project's).
func memoryDirArgs(args []string, profileDir, cwd string) []string {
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
	return withMemoryDir(args, dir)
}
