package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func submit(t *testing.T, dir, prompt string) (int, string) {
	t.Helper()
	return HandleHook("UserPromptSubmit", strings.NewReader(string(payload(map[string]any{"prompt": prompt}))), env(dir))
}

func TestHookHoldsPromptsAtTheLimit(t *testing.T) {
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, HoldFile), []byte("personal"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, ArmedFile), []byte("work"), 0o600) // hold wins
	for _, p := range []string{"first\nmulti-line", "second"} {
		code, msg := submit(t, dir, p)
		if code != 2 || !strings.Contains(msg, "held") || !strings.Contains(msg, "switcch use-reserve") {
			t.Fatalf("held prompt: %d %q", code, msg)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, string(Intercept))); err == nil {
		t.Fatal("a held prompt is not an intercept")
	}
	if got := TakeHeld(dir); len(got) != 2 || got[0] != "first\nmulti-line" || got[1] != "second" {
		t.Fatalf("held prompts in order, got %q", got)
	}
	if got := TakeHeld(dir); len(got) != 0 {
		t.Fatalf("taking empties them, got %q", got)
	}
}

func TestHookUseReserve(t *testing.T) {
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, HoldFile), []byte("personal"), 0o600)
	code, msg := submit(t, dir, "  switcch   Use-Reserve ")
	if code != 2 || msg == "" {
		t.Fatalf("use-reserve is held back from Claude: %d %q", code, msg)
	}
	if _, err := ReadSignal(dir, UseReserve); err != nil {
		t.Fatal("use-reserve signal not written")
	}
	if len(TakeHeld(dir)) != 0 {
		t.Fatal("the command itself is not a held message")
	}
}

func TestInterceptsQueueWhenSupervisorSupportsIt(t *testing.T) {
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, ArmedFile), []byte("personal"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, CapsFile), []byte(CapIntercepts+"\n"), 0o600)
	for _, p := range []string{"one", "two"} {
		if code, _ := submit(t, dir, p); code != 2 {
			t.Fatalf("armed prompt must be blocked, got %d", code)
		}
	}
	if got, _ := TakeIntercepts(dir); len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("both intercepted messages kept, in order: %q", got)
	}
}

func TestInterceptsLegacySignalForOldSupervisors(t *testing.T) {
	// A chat started on an older switcch (no caps file) only reads the single
	// intercept signal: the hook must keep writing that for it.
	dir := t.TempDir()
	own(t, dir)
	_ = os.WriteFile(filepath.Join(dir, ArmedFile), []byte("personal"), 0o600)
	submit(t, dir, "hello")
	if s, err := ReadSignal(dir, Intercept); err != nil || s.Prompt != "hello" {
		t.Fatalf("legacy intercept signal: %+v %v", s, err)
	}
}
