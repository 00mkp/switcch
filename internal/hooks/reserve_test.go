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
