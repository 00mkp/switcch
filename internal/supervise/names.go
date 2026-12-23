package supervise

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/profile"
)

// ChatName is the name of the chat a switcch supervisor (supervisorPID) runs
// on account a, as Claude records it in <config dir>/sessions/<pid>.json —
// and whether Claude made it up (auto) rather than you naming it. "" when
// unknown (the chat is just starting, or an older Claude Code).
func ChatName(a account.Account, supervisorPID int) (name string, auto bool) {
	dirs, _ := filepath.Glob(filepath.Join(defaultRuntimeRoot(), fmt.Sprintf("sess-%d-*", supervisorPID)))
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, hooks.ChildPIDFile))
		if err != nil {
			continue
		}
		f, err := os.ReadFile(filepath.Join(profile.Dir(a), "sessions", strings.TrimSpace(string(b))+".json"))
		if err != nil {
			continue
		}
		var s struct {
			Name       string `json:"name"`
			NameSource string `json:"nameSource"`
		}
		if json.Unmarshal(f, &s) == nil && s.Name != "" {
			return s.Name, s.NameSource != "" && s.NameSource != "user"
		}
	}
	return "", false
}

// ChatState is the line a supervisor (supervisorPID) keeps on where its chat
// stands — away from home and when it goes back, waiting, held — or "".
func ChatState(supervisorPID int) string {
	dirs, _ := filepath.Glob(filepath.Join(defaultRuntimeRoot(), fmt.Sprintf("sess-%d-*", supervisorPID)))
	for _, d := range dirs {
		if b, err := os.ReadFile(filepath.Join(d, hooks.StateFile)); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}
