package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusLineWrapRoundTrip(t *testing.T) {
	for _, orig := range []string{
		"${HOME}/.claude/statusline.sh",
		`bash -c 'x "y" $Z'`,
		"/Users/me/My Scripts/status line.sh --flag",
		"it's & <odd> | stuff",
	} {
		w := WrapStatusLine(orig, "/opt/bin/switcch")
		if !strings.Contains(w, "statusline --wrap") {
			t.Fatalf("wrapped = %q", w)
		}
		got, ok := UnwrapStatusLine(w)
		if !ok || got != orig {
			t.Fatalf("round trip of %q gave %q (%v)", orig, got, ok)
		}
	}
	if _, ok := UnwrapStatusLine("${HOME}/.claude/statusline.sh"); ok {
		t.Fatal("a plain command is not a switcch wrap")
	}
}

const withStatusLine = `{
  "model": "x",
  "statusLine": {
    "type": "command",
    "command": "${HOME}/.claude/statusline.sh",
    "padding": 0
  },
  "zeta": 1
}
`

func statusCmd(t *testing.T, p string) (string, bool) {
	t.Helper()
	b, _ := os.ReadFile(p)
	var s struct {
		StatusLine *struct {
			Command string `json:"command"`
		} `json:"statusLine"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.StatusLine == nil {
		return "", false
	}
	return s.StatusLine.Command, true
}

func TestInstallWrapsStatusLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(p, []byte(withStatusLine), 0o644)
	for i := 0; i < 2; i++ {
		if err := Install(p, "/opt/bin/switcch"); err != nil {
			t.Fatal(err)
		}
	}
	cmd, _ := statusCmd(t, p)
	if cmd != WrapStatusLine("${HOME}/.claude/statusline.sh", "/opt/bin/switcch") {
		t.Fatalf("wrapped once, around the original: %q", cmd)
	}
	if err := Install(p, "/new/bin/switcch"); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := statusCmd(t, p); cmd != WrapStatusLine("${HOME}/.claude/statusline.sh", "/new/bin/switcch") {
		t.Fatalf("a new switcch binary re-points the wrap: %q", cmd)
	}
	if err := Uninstall(p); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != withStatusLine {
		t.Fatalf("uninstall must restore the file exactly:\n%s", b)
	}
}

func TestInstallAddsNoStatusLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(p, []byte(original), 0o644)
	if err := Install(p, "/opt/bin/switcch"); err != nil {
		t.Fatal(err)
	}
	if _, ok := statusCmd(t, p); ok {
		t.Fatal("no status line configured: switcch must not add one")
	}
}

func TestInstallLeavesPlainSwitcchStatusLine(t *testing.T) {
	// The README's suggestion for users without a status line: wrapping it
	// again would print the label twice.
	p := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(p, []byte(`{"statusLine": {"type": "command", "command": "switcch statusline"}}`), 0o644)
	if err := Install(p, "/opt/bin/switcch"); err != nil {
		t.Fatal(err)
	}
	if cmd, _ := statusCmd(t, p); cmd != "switcch statusline" {
		t.Fatalf("a plain 'switcch statusline' must be left alone: %q", cmd)
	}
}

func TestInstallToleratesOddStatusLine(t *testing.T) {
	// statusLine isn't switcch's: an unexpected value must never stop the
	// hooks (failover) from being installed or removed.
	for _, v := range []string{`null`, `"echo hi"`, `{"type": "command"}`} {
		p := filepath.Join(t.TempDir(), "settings.json")
		_ = os.WriteFile(p, []byte(`{"statusLine": `+v+`}`), 0o644)
		if err := Install(p, "/opt/bin/switcch"); err != nil {
			t.Fatalf("statusLine %s: %v", v, err)
		}
		if len(groupsFor(t, p, "Stop")) != 1 {
			t.Fatalf("statusLine %s: hooks not installed", v)
		}
		if err := Uninstall(p); err != nil {
			t.Fatalf("statusLine %s: uninstall: %v", v, err)
		}
	}
}
