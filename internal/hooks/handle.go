package hooks

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Kind is a signal the hook passes to the supervising switcch process.
type Kind string

const (
	None            Kind = ""
	RateLimited     Kind = "rate-limited"
	Stopped         Kind = "stopped"
	PromptSubmitted Kind = "prompt-submitted"
	Intercept       Kind = "intercept"
	// MoveRequest: the user typed "switcch move [account]" as their message.
	MoveRequest Kind = "move-request"
	// UseReserve: the user typed "switcch use-reserve" as their message.
	UseReserve Kind = "use-reserve"
)

// Signal is what a hook observed.
type Signal struct {
	Kind      Kind   `json:"kind"`
	SessionID string `json:"session_id"`
	Prompt    string `json:"prompt,omitempty"`
	Target    string `json:"target,omitempty"` // MoveRequest: the account named, "" = next in the pool
	Model     string `json:"model,omitempty"`  // RateLimited: the capped model family, "" = account-wide
}

// Marker files in the signal dir (written by the supervisor or the hook).
const (
	ArmedFile = "armed" // supervisor: this chat's account is over the line; content = next account name
	BusyFile  = "busy"  // hook: a turn is in progress (prompt submitted, no Stop yet)
	// ChildPIDFile holds the pid of the Claude process the supervisor started.
	ChildPIDFile = "child.pid"
	// LabelFile holds the chat's account label for the status line.
	LabelFile = "label"
	// StateFile holds a line on where the chat stands (away, going back,
	// waiting, held) for "switcch list"; absent when it's simply on its home.
	StateFile = "state"
	// HoldFile: supervisor: the chat's account is at its own limit with nowhere
	// to go; prompts are held (content = account name).
	HoldFile = "hold"
	// HeldFile: hook: the held prompts, one JSON string per line, in order.
	HeldFile = "held"
	// InterceptsFile: hook: prompts blocked while armed, in order (JSONL).
	InterceptsFile = "intercepts"
	// CapsFile: supervisor: what it understands (one capability per line), so
	// a newer hook stays compatible with chats on an older switcch.
	CapsFile      = "caps"
	CapIntercepts = "intercepts"
)

// HasCap reports whether the supervisor of dir advertises capability c.
func HasCap(dir, c string) bool {
	b, err := os.ReadFile(filepath.Join(dir, CapsFile))
	return err == nil && slices.Contains(strings.Fields(string(b)), c)
}

// AppendIntercept adds a prompt blocked while armed (in order).
func AppendIntercept(dir, sid, prompt string) error {
	return appendList(dir, InterceptsFile, sid, prompt)
}

// TakeIntercepts returns the intercepted prompts in order (and their session)
// and clears them.
func TakeIntercepts(dir string) ([]string, string) { return takeList(dir, InterceptsFile) }

// lockList takes the list's lock (best effort: without it, behaviour is as
// before — a microsecond race between a write and a take).
func lockList(dir, file string) func() {
	f, err := os.OpenFile(filepath.Join(dir, file+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX) != nil {
		f.Close()
		return func() {}
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }
}

// AppendHeld adds a held prompt (in order; safe across hook processes).
func AppendHeld(dir, prompt string) error { return AppendHeldFor(dir, "", prompt) }

type heldEntry struct {
	Prompt    string `json:"prompt"`
	SessionID string `json:"session_id,omitempty"`
}

// AppendHeldFor adds a held prompt from session sid.
func AppendHeldFor(dir, sid, prompt string) error { return appendList(dir, HeldFile, sid, prompt) }

// appendList appends one prompt to a JSONL list file (O_APPEND: safe across
// hook processes, in order).
func appendList(dir, file, sid, prompt string) error {
	b, err := json.Marshal(heldEntry{Prompt: prompt, SessionID: sid})
	if err != nil {
		return err
	}
	unlock := lockList(dir, file)
	defer unlock()
	f, err := os.OpenFile(filepath.Join(dir, file), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// TakeHeld returns the held prompts in order and clears them.
func TakeHeld(dir string) []string { ps, _ := TakeHeldSession(dir); return ps }

// TakeHeldSession is TakeHeld plus the session the prompts were typed in.
func TakeHeldSession(dir string) (prompts []string, sid string) { return takeList(dir, HeldFile) }

// takeList atomically takes a JSONL list file's prompts, in order.
func takeList(dir, file string) (prompts []string, sid string) {
	p := filepath.Join(dir, file)
	tmp := p + ".taking"
	unlock := lockList(dir, file)
	err := os.Rename(p, tmp) // no append can be half-way through it now
	unlock()
	if err != nil {
		return nil, ""
	}
	b, _ := os.ReadFile(tmp)
	_ = os.Remove(tmp)
	for _, line := range strings.Split(string(b), "\n") {
		var e heldEntry
		if line != "" && json.Unmarshal([]byte(line), &e) == nil {
			prompts = append(prompts, e.Prompt)
			sid = cmp.Or(e.SessionID, sid)
		}
	}
	return prompts, sid
}

// Seams for the process table.
var (
	selfParent = os.Getppid
	procInfo   = procInfoSys
)

var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "env": true}

// fromSupervisedClaude reports whether this hook was fired by the Claude the
// supervisor started, not by a nested claude (run from a Bash tool or a script)
// that inherited SWITCCH_SIGNAL_DIR: the first non-shell ancestor must be it.
func fromSupervisedClaude(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, ChildPIDFile))
	if err != nil {
		return false
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || child <= 1 {
		return false
	}
	pid := selfParent()
	for range 8 {
		if pid == child {
			return true
		}
		ppid, comm, err := procInfo(pid)
		if err != nil || !shells[comm] {
			return false // first non-shell ancestor isn't the supervised claude
		}
		pid = ppid
	}
	return false
}

type hookPayload struct {
	SessionID            string `json:"session_id"`
	Prompt               string `json:"prompt"`
	Error                string `json:"error"`
	ErrorDetails         string `json:"error_details"`
	LastAssistantMessage string `json:"last_assistant_message"`
}

// Conservative rules ported from cux: a false positive restarts a healthy chat.
var (
	foreignMarkers = []string{"url: http", "<!doctype", "<html", "<head", "<body"}
	denylist       = []string{"do not retry", "concurrent subagent", "context window", "token limit", "output limit", "max tokens"}
	strongPhrases  = []string{"usage limit", "session limit", "hit your limit", "reached your limit", "weekly limit", "limit will reset", "upgrade to increase your usage", "opus limit", "sonnet limit"}
	weakPhrases    = []string{"429", "too many requests", "quota exceeded", "rate limit", "rate_limit_error"}
	apiContext     = []string{"api", "anthropic", "claude", "http", "status", "response", "retry-after"}
)

// modelCap finds a model-specific cap ("Opus limit", "Sonnet weekly limit")
// in a limit message; a model merely named elsewhere doesn't count.
// Only limit-message phrasing counts ("hit/reached your Opus 4.1 limit",
// "Sonnet weekly limit reached/resets …"), so prose like "the Opus limit
// check" does not.
var modelCap = regexp.MustCompile(`(?:hit|reached) your (opus|sonnet|haiku)(?: \d[\d.]*)?(?: weekly)? limit|\b(opus|sonnet|haiku)(?: \d[\d.]*)?(?: weekly)? limit (?:reached|resets|will reset|·)`)

func containsAny(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// Classify maps a hook event + payload to a signal.
func Classify(event string, raw []byte) Signal {
	var p hookPayload
	_ = json.Unmarshal(raw, &p)
	switch event {
	case "UserPromptSubmit":
		if f := strings.Fields(strings.ToLower(p.Prompt)); len(f) >= 2 && len(f) <= 3 && f[0] == "switcch" && f[1] == "move" {
			target := ""
			if len(f) == 3 {
				target = strings.Fields(p.Prompt)[2] // as typed (aliases/emails)
			}
			return Signal{Kind: MoveRequest, SessionID: p.SessionID, Target: target}
		}
		if f := strings.Fields(strings.ToLower(p.Prompt)); len(f) == 2 && f[0] == "switcch" && f[1] == "use-reserve" {
			return Signal{Kind: UseReserve, SessionID: p.SessionID}
		}
		return Signal{Kind: PromptSubmitted, SessionID: p.SessionID, Prompt: p.Prompt}
	case "Stop":
		return Signal{Kind: Stopped, SessionID: p.SessionID}
	case "StopFailure":
		text := strings.ToLower(p.Error + " " + p.ErrorDetails + " " + p.LastAssistantMessage)
		if containsAny(text, foreignMarkers) || containsAny(text, denylist) {
			return Signal{}
		}
		cap := modelCap.FindStringSubmatch(text)
		limited := p.Error == "rate_limit" ||
			cap != nil ||
			containsAny(text, strongPhrases) ||
			(containsAny(text, weakPhrases) && containsAny(text, apiContext))
		if limited {
			sig := Signal{Kind: RateLimited, SessionID: p.SessionID}
			if cap != nil {
				sig.Model = cmp.Or(cap[1], cap[2])
			}
			return sig
		}
	}
	return Signal{}
}

// WriteSignal atomically writes s to <dir>/<kind>.
func WriteSignal(dir string, s Signal) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, string(s.Kind))
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ReadSignal reads <dir>/<kind> without consuming it.
func ReadSignal(dir string, k Kind) (Signal, error) {
	b, err := os.ReadFile(filepath.Join(dir, string(k)))
	if err != nil {
		return Signal{}, err
	}
	var s Signal
	err = json.Unmarshal(b, &s)
	return s, err
}

// HandleHook runs one hook invocation. Outside a switcch session
// (SWITCCH_SIGNAL_DIR unset) it is inert. It returns the process exit code and
// any stderr message; exit 2 on UserPromptSubmit blocks the prompt.
func HandleHook(event string, stdin io.Reader, getenv func(string) string) (int, string) {
	dir := getenv("SWITCCH_SIGNAL_DIR")
	if dir == "" || !fromSupervisedClaude(dir) {
		return 0, ""
	}
	raw, _ := io.ReadAll(stdin)
	s := Classify(event, raw)
	switch s.Kind {
	case MoveRequest:
		if err := WriteSignal(dir, s); err != nil {
			return 2, "switcch: couldn't hand the move to switcch (" + err.Error() + ")"
		}
		return 2, "switcch: moving this chat…"
	case UseReserve:
		if err := WriteSignal(dir, s); err != nil {
			return 2, "switcch: couldn't hand that to switcch (" + err.Error() + ")"
		}
		return 2, "switcch: asking to use the reserve for this chat…"
	case PromptSubmitted:
		// The account is at its own limit (a reserve): hold the message — never
		// lose it — until the reset or "switcch use-reserve".
		if acct, err := os.ReadFile(filepath.Join(dir, HoldFile)); err == nil {
			if AppendHeldFor(dir, s.SessionID, s.Prompt) == nil {
				a := strings.TrimSpace(string(acct))
				return 2, fmt.Sprintf(`switcch: %s is at its limit — message held. It's sent when %s resets, or now if you send "switcch use-reserve".`, a, a)
			}
		}
		next, err := os.ReadFile(filepath.Join(dir, ArmedFile))
		if err != nil { // not armed: let the prompt through untouched
			_ = os.WriteFile(filepath.Join(dir, BusyFile), []byte(s.SessionID), 0o600) // the session, for the supervisor
			return 0, ""
		}
		if HasCap(dir, CapIntercepts) {
			err = AppendIntercept(dir, s.SessionID, s.Prompt) // kept in order with any others
		} else {
			err = WriteSignal(dir, Signal{Kind: Intercept, SessionID: s.SessionID, Prompt: s.Prompt}) // older supervisor
		}
		if err != nil {
			// Couldn't hand the prompt over — never eat it; let it through.
			_ = os.WriteFile(filepath.Join(dir, BusyFile), []byte(s.SessionID), 0o600) // the session, for the supervisor
			return 0, ""
		}
		return 2, "switcch: moving this chat to " + strings.TrimSpace(string(next)) + " — your message will be sent there"
	case Stopped:
		_ = os.Remove(filepath.Join(dir, BusyFile))
		_ = WriteSignal(dir, s)
	case RateLimited:
		_ = WriteSignal(dir, s)
	}
	if event == "StopFailure" { // a failed turn is still a finished turn
		_ = os.Remove(filepath.Join(dir, BusyFile))
	}
	return 0, ""
}
