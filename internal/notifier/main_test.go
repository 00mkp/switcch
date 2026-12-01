package notifier

import (
	"context"
	"os"
	"testing"
)

// TestMain: tests never post real notifications. The default runner is a
// no-op (tests that restore it restore this), and the data dir is a temp dir,
// so no test can reach the real switcch-notify app or osascript.
func TestMain(m *testing.M) {
	d, err := os.MkdirTemp("", "switcch-notifier-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_DATA_HOME", d)
	run = func(context.Context, string, ...string) error { return nil }
	code := m.Run()
	os.RemoveAll(d)
	os.Exit(code)
}
