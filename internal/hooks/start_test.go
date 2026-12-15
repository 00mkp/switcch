package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// When a moved chat's Claude reopens, the SessionStart hook hands it switcch's
// note about background work still running — once.
func TestSessionStartDeliversTheNoteOnce(t *testing.T) {
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, BgNoteFile), []byte("task b1 is still running"), 0o600)
	out := StartContext(strings.NewReader(`{"session_id":"sid-1","source":"resume"}`), env(dir))
	var got struct {
		H struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.H.Event != "SessionStart" || got.H.Context != "task b1 is still running" {
		t.Fatalf("SessionStart output: %q (%v)", out, err)
	}
	if out := StartContext(strings.NewReader(`{}`), env(dir)); out != "" {
		t.Fatalf("delivered once, then nothing: %q", out)
	}
}

func TestSessionStartInertOutsideSwitcch(t *testing.T) {
	if out := StartContext(strings.NewReader(`{}`), func(string) string { return "" }); out != "" {
		t.Fatalf("outside a switcch chat: nothing, got %q", out)
	}
}

func TestInstallAddsSessionStart(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(p, []byte(original), 0o644)
	if err := Install(p, "/opt/bin/switcch"); err != nil {
		t.Fatal(err)
	}
	if len(groupsFor(t, p, "SessionStart")) < 1 {
		t.Fatal("the SessionStart hook is installed (the user's own SessionStart hooks are kept)")
	}
}

// Finished background work, told with the user's next message.
func TestPromptContextDeliversTheNoteOnce(t *testing.T) {
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, BgDoneFile), []byte("task bt1 finished"), 0o600)
	out := PromptContext(env(dir))
	if !strings.Contains(out, `"hookEventName":"UserPromptSubmit"`) || !strings.Contains(out, "task bt1 finished") {
		t.Fatalf("prompt context: %q", out)
	}
	if PromptContext(env(dir)) != "" {
		t.Fatal("once")
	}
}

// /compact or /clear: not a restart switcch made — the note waits.
func TestSessionStartNoteOnlyOnStartOrResume(t *testing.T) {
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, BgNoteFile), []byte("note"), 0o600)
	if out := StartContext(strings.NewReader(`{"source":"compact"}`), env(dir)); out != "" {
		t.Fatalf("compact: nothing, got %q", out)
	}
	if out := StartContext(strings.NewReader(`{"source":"resume"}`), env(dir)); out == "" {
		t.Fatal("resume: delivered")
	}
}
