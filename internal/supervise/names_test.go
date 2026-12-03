//go:build darwin

package supervise

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/profile"
)

func TestChatName(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	a := account.Account{Slot: 1, Email: "w@x.com", Alias: "work"}
	write := func(sup, claude int, body string) {
		d := filepath.Join(defaultRuntimeRoot(), "sess-"+strconv.Itoa(sup)+"-1")
		_ = os.MkdirAll(d, 0o700)
		_ = os.WriteFile(filepath.Join(d, hooks.ChildPIDFile), []byte(strconv.Itoa(claude)), 0o600)
		if body != "" {
			s := filepath.Join(profile.Dir(a), "sessions")
			_ = os.MkdirAll(s, 0o700)
			_ = os.WriteFile(filepath.Join(s, strconv.Itoa(claude)+".json"), []byte(body), 0o600)
		}
	}
	write(100, 200, `{"pid":200,"name":"[LS] ORCHESTRATOR","nameSource":"user"}`)
	write(101, 201, `{"pid":201,"name":"downloads-c2","nameSource":"derived"}`)
	write(102, 202, "")
	if n, auto := ChatName(a, 100); n != "[LS] ORCHESTRATOR" || auto {
		t.Fatalf("a name you set: %q auto=%v", n, auto)
	}
	if n, auto := ChatName(a, 101); n != "downloads-c2" || !auto {
		t.Fatalf("a name Claude made up is marked: %q auto=%v", n, auto)
	}
	if n, _ := ChatName(a, 102); n != "" {
		t.Fatalf("unknown: empty, got %q", n)
	}
	if n, _ := ChatName(a, 999); n != "" {
		t.Fatalf("no such chat: empty, got %q", n)
	}
}
