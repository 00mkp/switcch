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

// BgDoneFile: supervisor: background commands that finished while Claude ran,
// told with the user's next message (PromptContext) — no restart needed.
const BgDoneFile = "bgdone"

// PromptContext is the extra output of a UserPromptSubmit hook that let the
// prompt through: in a switcch chat with a next-message note waiting, the hook
// output that adds it to the conversation (consuming it). "" otherwise.
func PromptContext(getenv func(string) string) string {
	dir := getenv("SWITCCH_SIGNAL_DIR")
	if dir == "" || !fromSupervisedClaude(dir) {
		return ""
	}
	p := filepath.Join(dir, BgDoneFile)
	b, err := os.ReadFile(p)
	if err != nil || len(b) == 0 {
		return ""
	}
	_ = os.Remove(p)
	return contextJSON("UserPromptSubmit", string(b))
}

func contextJSON(event, text string) string {
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName":     event,
		"additionalContext": text,
	}})
	if err != nil {
		return ""
	}
	return string(out)
}

// StartContext handles the SessionStart hook: in a switcch chat with a note
// waiting, it returns the hook output that adds the note to the conversation
// (and consumes the note). "" otherwise.
func StartContext(stdin io.Reader, getenv func(string) string) string {
	dir := getenv("SWITCCH_SIGNAL_DIR")
	if dir == "" || !fromSupervisedClaude(dir) {
		return ""
	}
	var in struct {
		Source string `json:"source"`
	}
	raw, _ := io.ReadAll(stdin)
	_ = json.Unmarshal(raw, &in)
	if in.Source != "" && in.Source != "startup" && in.Source != "resume" {
		return "" // a /compact or /clear: not a restart switcch made
	}
	p := filepath.Join(dir, BgNoteFile)
	b, err := os.ReadFile(p)
	if err != nil || len(b) == 0 {
		return ""
	}
	_ = os.Remove(p)
	return contextJSON("SessionStart", string(b))
}
