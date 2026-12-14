package hooks

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// BgNoteFile: supervisor: a note for the Claude it's about to (re)start —
// background work from before the restart that is still running. Claude
// itself reports such tasks as stopped; this corrects it.
const BgNoteFile = "bgnote"

// StartContext handles the SessionStart hook: in a switcch chat with a note
// waiting, it returns the hook output that adds the note to the conversation
// (and consumes the note). "" otherwise.
func StartContext(stdin io.Reader, getenv func(string) string) string {
	dir := getenv("SWITCCH_SIGNAL_DIR")
	if dir == "" || !fromSupervisedClaude(dir) {
		return ""
	}
	_, _ = io.Copy(io.Discard, stdin)
	p := filepath.Join(dir, BgNoteFile)
	b, err := os.ReadFile(p)
	if err != nil || len(b) == 0 {
		return ""
	}
	_ = os.Remove(p)
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     "SessionStart",
		"additionalContext": string(b),
	}})
	if err != nil {
		return ""
	}
	return string(out)
}
