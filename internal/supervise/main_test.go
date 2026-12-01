//go:build darwin

package supervise

import (
	"os"
	"testing"
)

// TestMain: supervisor tests never post real notifications (tests that
// capture notifications restore this no-op afterwards).
func TestMain(m *testing.M) {
	send = func(_, _, _, _ string) {}
	os.Exit(m.Run())
}
