package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultsWhenAbsent(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Trigger != "proactive" || c.Threshold != 90 || c.Mode != "auto" || c.IdleMove != 2 {
		t.Fatalf("defaults = %+v", c)
	}
	if c.Notice == "" {
		t.Fatal("notice default must be non-empty")
	}
}

func TestSetPersistsAndValidates(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := Set("threshold", "85"); err != nil {
		t.Fatal(err)
	}
	if err := Set("trigger", "reactive"); err != nil {
		t.Fatal(err)
	}
	c, _ := Load()
	if c.Threshold != 85 || c.Trigger != "reactive" {
		t.Fatalf("after Set: %+v", c)
	}
	for _, bad := range [][2]string{
		{"threshold", "150"}, {"threshold", "0"}, {"threshold", "abc"},
		{"trigger", "sometimes"}, {"mode", "loud"}, {"nosuchkey", "x"},
	} {
		if err := Set(bad[0], bad[1]); err == nil {
			t.Fatalf("Set(%q,%q) should error", bad[0], bad[1])
		}
	}
}

func TestMalformedErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	_ = os.MkdirAll(filepath.Join(dir, "switcch"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "switcch", "config.json"), []byte("{not json"), 0o600)
	if _, err := Load(); err == nil {
		t.Fatal("malformed config must error")
	}
}

func TestLoadValidates(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	p := filepath.Join(dir, "switcch", "config.json")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	for body, key := range map[string]string{`{"mode":"Auto"}`: "mode", `{"threshold":0}`: "threshold", `{"trigger":"often"}`: "trigger", `{"idleMove":-1}`: "idleMove", `{"turnOverrun":"lots"}`: "turnOverrun", `{"prepare":80}`: "prepare"} {
		_ = os.WriteFile(p, []byte(body), 0o600)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s: want an error naming %s, got %v", body, key, err)
		}
	}
	_ = os.Remove(p)
	c, err := Load()
	if err != nil || !slices.Equal(c.ModelFallback, []string{"sonnet"}) || c.WaitForReset || c.EventCommand != "" ||
		c.ModelNotice != "[switcch] {account} hit its {from} limit — continuing with {to}." ||
		c.ResumeMessage != "[switcch] The usage limit has reset — continue where you left off." {
		t.Fatalf("defaults: %+v %v", c, err)
	}
}

func TestSetNewKeys(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := Set("modelFallback", ""); err != nil {
		t.Fatal(err)
	}
	if c, _ := Load(); len(c.ModelFallback) != 0 {
		t.Fatalf(`modelFallback "" must persist as empty (fallback off), got %v`, c.ModelFallback)
	}
	if err := Set("modelFallback", "sonnet, haiku"); err != nil {
		t.Fatal(err)
	}
	if err := Set("waitForReset", "true"); err != nil {
		t.Fatal(err)
	}
	if err := Set("eventCommand", "cat >> /tmp/e"); err != nil {
		t.Fatal(err)
	}
	c, _ := Load()
	if !slices.Equal(c.ModelFallback, []string{"sonnet", "haiku"}) || !c.WaitForReset || c.EventCommand != "cat >> /tmp/e" {
		t.Fatalf("persisted: %+v", c)
	}
	if err := Set("waitForReset", "maybe"); err == nil {
		t.Fatal("waitForReset must be true or false")
	}
}

func TestNotifyConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if c, _ := Load(); c.Notify != "all" {
		t.Fatalf("default notify = %q", c.Notify)
	}
	if err := Set("notify", "some"); err == nil {
		t.Fatal("notify must be all, limits or off")
	}
	if err := Set("notify", "limits"); err != nil {
		t.Fatal(err)
	}
	if c, _ := Load(); c.Notify != "limits" {
		t.Fatal("notify not saved")
	}
}

func TestReturnHomeConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if c, _ := Load(); c.ReturnHome != "auto" || c.ReturnAfterManualMove {
		t.Fatalf("defaults: %q %v", c.ReturnHome, c.ReturnAfterManualMove)
	}
	if err := Set("returnHome", "sometimes"); err == nil {
		t.Fatal("returnHome must be auto or off")
	}
	if err := Set("returnAfterManualMove", "true"); err != nil {
		t.Fatal(err)
	}
	if c, _ := Load(); !c.ReturnAfterManualMove {
		t.Fatal("not saved")
	}
}

func TestLimitRulesDefaults(t *testing.T) {
	d := Defaults()
	if d.Prepare != 5 || d.TurnOverrun != "0" || d.IdleMove != 2 {
		t.Fatalf("defaults: prepare 5, turnOverrun 0, idleMove 2 — got %v %q %v", d.Prepare, d.TurnOverrun, d.IdleMove)
	}
}

func TestLimitRulesValidate(t *testing.T) {
	c := Defaults()
	for _, ok := range [][2]string{{"prepare", "0"}, {"prepare", "10"}, {"turnOverrun", "off"}, {"turnOverrun", "2"}, {"turnOverrun", "0"}, {"idleMove", "0"}, {"idleMove", "5"}} {
		if err := Validate(&c, ok[0], ok[1]); err != nil {
			t.Fatalf("%s=%s: %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{{"prepare", "-1"}, {"prepare", "60"}, {"turnOverrun", "x"}, {"turnOverrun", "-1"}, {"idleMove", "-2"}} {
		if err := Validate(&c, bad[0], bad[1]); err == nil {
			t.Fatalf("%s=%s must be rejected", bad[0], bad[1])
		}
	}
	// The old key still works, as the new one.
	if err := Validate(&c, "idleMigrateMinutes", "4"); err != nil || c.IdleMove != 4 {
		t.Fatalf("idleMigrateMinutes is read as idleMove: %v %v", err, c.IdleMove)
	}
}

func TestParseOverrun(t *testing.T) {
	if n, on := ParseOverrun("off"); on || n != 0 {
		t.Fatal("off: turns always finish")
	}
	if n, on := ParseOverrun("2"); !on || n != 2 {
		t.Fatal("2: may run 2 points past")
	}
	if n, on := ParseOverrun(""); !on || n != 0 {
		t.Fatal("empty: the default, 0")
	}
}

// A config file saved by an older switcch (idleMigrateMinutes: 0, which meant
// "off" for a different, turn-starting behaviour) must not switch idle moves off.
func TestLegacyIdleKeyDoesNotDisableIdleMove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	p, _ := Path()
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, []byte(`{"trigger":"proactive","threshold":95,"mode":"auto","idleMigrateMinutes":0,"notify":"all","returnHome":"auto"}`), 0o600)
	c, err := Load()
	if err != nil || c.IdleMove != 2 {
		t.Fatalf("legacy file: idleMove keeps its default, got %v %v", c.IdleMove, err)
	}
}
