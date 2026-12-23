//go:build darwin

// Command switcch runs multiple Claude accounts side by side: `switcch add`
// registers the logged-in account, `switcch <account>` launches an isolated
// Claude Code session for it. See docs/superpowers/specs for the design.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/capture"
	"github.com/00mkp/switcch/internal/config"
	"github.com/00mkp/switcch/internal/hooks"
	"github.com/00mkp/switcch/internal/notifier"
	"github.com/00mkp/switcch/internal/oauth"
	"github.com/00mkp/switcch/internal/session"
	"github.com/00mkp/switcch/internal/supervise"
	"github.com/00mkp/switcch/internal/usage"
)

// statusJSON emits the machine-readable status (the interop seam): per-account
// usage windows, model caps, and nested live sessions — and no secrets.
func statusJSON(accts []account.Account, sessions []session.Session, usageOf func(account.Account) (usage.Usage, error), limited func(account.Account) bool) ([]byte, error) {
	type jWindow struct {
		Utilization float64    `json:"utilization"`
		ResetsAt    *time.Time `json:"resetsAt,omitempty"`
	}
	type jModel struct {
		Model   string  `json:"model"`
		Percent float64 `json:"percent"`
		Active  bool    `json:"active"`
	}
	type jSession struct {
		PID       int       `json:"pid"`
		Cwd       string    `json:"cwd"`
		Started   time.Time `json:"started"`
		SessionID string    `json:"sessionId,omitempty"`
		Name      string    `json:"name,omitempty"`     // as Claude records it
		NameAuto  bool      `json:"nameAuto,omitempty"` // Claude made the name up
		Pool      []int     `json:"pool"`
	}
	type jAccount struct {
		Slot       int        `json:"slot"`
		Email      string     `json:"email"`
		Alias      string     `json:"alias,omitempty"`
		Limited    bool       `json:"limited"`
		FiveHour   *jWindow   `json:"fiveHour,omitempty"`
		SevenDay   *jWindow   `json:"sevenDay,omitempty"`
		Models     []jModel   `json:"models"`
		UsageError string     `json:"usageError,omitempty"`
		Sessions   []jSession `json:"sessions"`
	}
	win := func(w usage.Window) *jWindow {
		jw := &jWindow{Utilization: w.Utilization}
		if w.HasReset {
			t := w.ResetsAt
			jw.ResetsAt = &t
		}
		return jw
	}
	out := struct {
		Schema   int        `json:"schema"`
		Accounts []jAccount `json:"accounts"`
	}{Schema: 1, Accounts: []jAccount{}}
	for _, a := range accts {
		ja := jAccount{Slot: a.Slot, Email: a.Email, Alias: a.Alias, Limited: limited(a), Models: []jModel{}, Sessions: []jSession{}}
		if u, err := usageOf(a); err == nil {
			ja.FiveHour = win(u.FiveHour)
			ja.SevenDay = win(u.SevenDay)
			for _, m := range u.Models {
				ja.Models = append(ja.Models, jModel{Model: m.Model, Percent: m.Percent, Active: m.Active})
			}
		} else {
			ja.UsageError = shortErr(err)
		}
		for _, s := range sessions {
			if s.Slot == a.Slot {
				pool := s.Pool
				if pool == nil {
					pool = []int{s.Slot}
				}
				name, auto := chatNameOf(a, s.PID)
				ja.Sessions = append(ja.Sessions, jSession{PID: s.PID, Cwd: s.Cwd, Started: s.Started, SessionID: s.SessionID, Name: name, NameAuto: auto, Pool: pool})
			}
		}
		out.Accounts = append(out.Accounts, ja)
	}
	return json.MarshalIndent(out, "", "  ")
}

// renderList builds the `cswap list`-style tree: each account with its usage and
// its live sessions nested beneath. Pure, so it is testable without the network.
// chatNameOf is a running chat's name as Claude records it (test seam).
var chatNameOf = supervise.ChatName

// chatStateOf is where a chat stands (away, going back, waiting, held) — a seam.
var chatStateOf = supervise.ChatState

// chatLabel names a chat in switcch list: the name you set, one Claude made
// up (marked "(auto)"), or "chat" + the start of its conversation id.
func chatLabel(a account.Account, s session.Session) string {
	if n, auto := chatNameOf(a, s.PID); n != "" {
		if auto {
			return n + " (auto)"
		}
		return n
	}
	if len(s.SessionID) >= 8 {
		return "chat " + s.SessionID[:8]
	}
	return "chat (starting)"
}

// listNow is the clock switcch list reads reset times against (test seam).
var listNow = time.Now

// windowLine renders one usage window: "99%  resets in 2h 29m (2:29 PM)".
func windowLine(w usage.Window, none string) string {
	if w.Absent {
		return none
	}
	s := fmt.Sprintf("%3.0f%%", w.Utilization)
	if !w.HasReset {
		return s
	}
	now := listNow()
	d := w.ResetsAt.Sub(now)
	if d <= 0 {
		return s + "  reset (refreshing)"
	}
	when := w.ResetsAt.Local().Format("3:04 PM")
	if d >= 24*time.Hour {
		when = w.ResetsAt.Local().Format("Mon 3:04 PM")
	}
	return fmt.Sprintf("%s  resets in %s (%s)", s, shortDur(d), when)
}

// shortDur: "4d 2h", "2h 29m", "12m".
func shortDur(d time.Duration) string {
	d = d.Round(time.Minute)
	days, hours, mins := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

func renderList(accts []account.Account, sessions []session.Session, usageOf func(account.Account) (usage.Usage, error)) string {
	var b strings.Builder
	for _, a := range accts {
		label := a.Email
		if a.Alias != "" {
			label += " (" + a.Alias + ")"
		}
		fmt.Fprintf(&b, "%d: %s\n", a.Slot, label)
		if u, err := usageOf(a); err == nil {
			fmt.Fprintf(&b, "   5-hour: %s\n", windowLine(u.FiveHour, "no 5-hour limit on this plan"))
			fmt.Fprintf(&b, "   weekly: %s\n", windowLine(u.SevenDay, "no weekly limit on this plan"))
			for _, m := range u.Models {
				if m.Active {
					fmt.Fprintf(&b, "   %s: %3.0f%%\n", m.Model, m.Percent)
				}
			}
		} else {
			if errors.Is(err, usage.ErrLoginInUse) {
				fmt.Fprintf(&b, "   usage not checked yet — it shows once a chat on this account is used\n")
			} else {
				fmt.Fprintf(&b, "   usage unavailable (%s) — try `switcch add` to re-register\n", shortErr(err))
			}
		}
		type row struct {
			label string
			s     session.Session
		}
		var rows []row
		width := 0
		for _, s := range sessions {
			if s.Slot == a.Slot {
				r := row{chatLabel(a, s), s}
				rows = append(rows, r)
				width = max(width, len([]rune(r.label)))
			}
		}
		slices.SortFunc(rows, func(x, y row) int { return strings.Compare(strings.ToLower(x.label), strings.ToLower(y.label)) })
		for _, r := range rows {
			fmt.Fprintf(&b, "   ● %s%s  pid %-6d %s\n", r.label, strings.Repeat(" ", width-len([]rune(r.label))), r.s.PID, r.s.Cwd)
			if st := chatStateOf(r.s.PID); st != "" {
				fmt.Fprintf(&b, "     ↳ %s\n", st)
			}
		}
	}
	return b.String()
}

// shortErr trims a wrapped error to its most actionable tail.
func shortErr(err error) string {
	msg := err.Error()
	if errors.Is(err, oauth.ErrInvalidGrant) {
		return "credential expired/rotated"
	}
	if i := strings.LastIndex(msg, ": "); i >= 0 {
		return msg[i+2:]
	}
	return msg
}

// friendlyLaunchError turns a rotated/expired-credential failure into actionable
// guidance; other errors pass through unchanged.
func friendlyLaunchError(ref string, err error) error {
	if errors.Is(err, oauth.ErrInvalidGrant) {
		return fmt.Errorf("the stored credential for %q has expired or been rotated; re-register it with `switcch add` while logged in as that account", ref)
	}
	return err
}

type command struct {
	kind       string // "add" | "accounts" | "list" | "remove" | "status" | "help" | "launch" | "fallback" | "config-set" | "config-show"
	ref        string
	alias      string
	claudeArgs []string

	// launch failover overrides (empty = use account/config defaults)
	pin       bool
	fallback  []string
	trigger   string
	threshold string
	mode      string

	// fallback command
	refs  []string
	clear bool

	// config set
	key, value string

	// limit: per-account prepare / overrun ("" = unchanged)
	prepare, overrun string
}

// parseLaunch splits `<account> [switcch flags] [-- claude args]`. switcch's own
// flags are picked off; anything else (and everything after `--`) goes to claude.
func parseLaunch(args []string) (command, error) {
	c := command{kind: "launch", ref: args[0]}
	rest := args[1:]
	takeValue := func(i int, flag string) (string, error) {
		if i+1 >= len(rest) {
			return "", fmt.Errorf("%s needs a value", flag)
		}
		return rest[i+1], nil
	}
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		switch a {
		case "--":
			c.claudeArgs = append(c.claudeArgs, rest[i+1:]...)
			return c, nil
		case "--pin":
			c.pin = true
		case "--fallback", "--threshold", "--trigger", "--mode":
			v, err := takeValue(i, a)
			if err != nil {
				return command{}, err
			}
			switch a {
			case "--fallback":
				c.fallback = strings.Split(v, ",")
			case "--threshold":
				c.threshold = v
			case "--trigger":
				c.trigger = v
			case "--mode":
				c.mode = v
			}
			i++
		default:
			c.claudeArgs = append(c.claudeArgs, a)
		}
	}
	return c, nil
}

// route classifies CLI args into a command without performing any side effects.
func route(args []string) (command, error) {
	if len(args) == 0 {
		return command{}, errors.New("usage: switcch <account|add|accounts|list|status|remove|help> — run `switcch help` for details")
	}
	switch args[0] {
	case "add":
		c := command{kind: "add"}
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			if rest[i] == "--alias" && i+1 < len(rest) {
				c.alias = rest[i+1]
				i++
			}
		}
		return c, nil
	case "accounts":
		return command{kind: "accounts"}, nil
	case "list":
		return command{kind: "list"}, nil
	case "remove":
		if len(args) < 2 {
			return command{}, fmt.Errorf("usage: switcch remove <account>")
		}
		return command{kind: "remove", ref: args[1]}, nil
	case "status":
		return command{kind: "status"}, nil
	case "help", "-h", "--help":
		return command{kind: "help"}, nil
	case "fallback":
		if len(args) < 2 {
			return command{}, errors.New("usage: switcch fallback <account> <account>... | switcch fallback <account> --clear")
		}
		c := command{kind: "fallback", ref: args[1]}
		for _, a := range args[2:] {
			if a == "--clear" {
				c.clear = true
				continue
			}
			c.refs = append(c.refs, a)
		}
		if !c.clear && len(c.refs) == 0 {
			return command{}, errors.New("usage: switcch fallback <account> <account>... | switcch fallback <account> --clear")
		}
		return c, nil
	case "limit":
		const u = "usage: switcch limit <account> [<1-100>] [--prepare <points>] [--overrun <points>|off] | switcch limit <account> --clear"
		if len(args) < 3 {
			return command{}, errors.New(u)
		}
		c := command{kind: "limit", ref: args[1]}
		if len(args) == 3 && args[2] == "--clear" {
			c.clear = true
			return c, nil
		}
		for i := 2; i < len(args); i++ {
			switch a := args[i]; {
			case a == "--prepare" || a == "--overrun":
				if i+1 >= len(args) {
					return command{}, errors.New(u)
				}
				v := args[i+1]
				i++
				if a == "--prepare" {
					if n, err := strconv.ParseFloat(v, 64); err != nil || !(n >= 0 && n <= 50) {
						return command{}, fmt.Errorf("--prepare must be from 0 to 50 points, got %q", v)
					}
					c.prepare = v
				} else {
					if err := config.ValidOverrun(v); err != nil {
						return command{}, err
					}
					c.overrun = v
				}
			case c.value == "" && !strings.HasPrefix(a, "-"):
				if v, err := strconv.ParseFloat(strings.TrimSuffix(a, "%"), 64); err != nil || !(v >= 1 && v <= 100) { // also rejects NaN
					return command{}, errors.New(u)
				}
				c.value = strings.TrimSuffix(a, "%")
			default:
				return command{}, errors.New(u)
			}
		}
		return c, nil
	case "move", "use-reserve":
		return command{}, fmt.Errorf("\"switcch %s\" works inside a switcch chat: type it there as your message (as plain text, not with !)", args[0])
	case "mcp":
		return command{kind: "mcp"}, nil
	case "version":
		return command{kind: "version"}, nil
	case "setup":
		return command{kind: "setup"}, nil
	case "notify":
		if len(args) == 2 && args[1] == "test" {
			return command{kind: "notify-test"}, nil
		}
		return command{}, errors.New("usage: switcch notify test")
	case "uninstall-hooks":
		return command{kind: "uninstall-hooks"}, nil
	case "config":
		if len(args) >= 2 && args[1] == "show" {
			return command{kind: "config-show"}, nil
		}
		if len(args) == 4 && args[1] == "set" {
			return command{kind: "config-set", key: args[2], value: args[3]}, nil
		}
		return command{}, errors.New("usage: switcch config show | switcch config set <key> <value>")
	default:
		return parseLaunch(args)
	}
}

const usageText = `switcch — run multiple Claude accounts side by side.

Usage:
  switcch <account>           launch an isolated Claude Code session for an account
                              (by alias, email, or slot number); extra args pass to claude
  switcch add [--alias NAME]  register the currently logged-in account
  switcch accounts            list registered accounts
  switcch list                accounts with usage, when it resets, and live chats by name
  switcch status --json       machine-readable status
  switcch remove <account>    forget an account (deletes its stored credential)
  switcch limit <account> [<1-100>] [--prepare <points>] [--overrun <points>|off] | --clear
                              the account's own usage line (overrides the threshold):
                              chats start moving <prepare> points before it, and a
                              running turn may go <overrun> points past it (0: stopped
                              at the line; off: turns finish). --clear: global rules
  switcch fallback <account> <account>...
                              set where an account's sessions fail over to (once)
  switcch fallback <account> --clear
                              pin an account (no failover)
  switcch setup               install switcch's hooks into ~/.claude/settings.json
  switcch uninstall-hooks     remove exactly the hooks switcch installed
  switcch notify test         send a sample notification

In a chat, as your message (not with !):
  switcch move [account]      continue this chat on its next (or the named) account
  switcch use-reserve         let this chat use its account past its limit until the reset

  switcch statusline [--wrap CMD]
                              print the chat's account (setup wraps your Claude Code
                              status line with this automatically)
  switcch config show | set <key> <value>
                              trigger (proactive|reactive), threshold (1-100),
                              prepare (points), turnOverrun (points|off),
                              idleMove (minutes), stampOwner (true|false), realMemoryDir (true|false),
                              keepBackgroundWork (true|false),
                              mode (auto|advisory),
                              waitForReset (true|false), modelFallback (a,b | ""),
                              eventCommand, notice, modelNotice, resumeMessage,
                              notify (all|limits|off), returnHome (auto|off),
                              returnAfterManualMove (true|false)
  switcch mcp                 compare the MCP servers/connectors each account sees here
  switcch version             print the version
  switcch help                show this help

In a switcch chat, send "switcch move" (or "switcch move <account>") as your message
to continue that chat on another of its accounts right away.

Launch flags (override for one session):
  --pin  --fallback a,b  --trigger T  --threshold N  --mode M   (-- passes the rest to claude)`

// version is set at build time: -ldflags "-X main.version=v1.0.0".
var version string

// versionString picks the build-time version, else the module version that
// `go install …@vX` records, else "dev".
func versionString(info *debug.BuildInfo, ldflag string) string {
	if ldflag != "" {
		return ldflag
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}

// iconNote says when the notifier was installed without its icon.
func iconNote(installed bool) string {
	if installed {
		return ""
	}
	return "(The notifier was installed without its icon — notifications still work.)"
}

// setupNotifierMessage reports how switcch's notifications will arrive after setup.
func setupNotifierMessage(installErr error, status string, statusErr error) string {
	switch {
	case installErr != nil:
		return fmt.Sprintf("Notifications will come from Script Editor instead: %v", installErr)
	case statusErr != nil:
		return fmt.Sprintf("Installed the notifier at %s (couldn't check whether macOS allows it: %v).", notifier.AppPath(), statusErr)
	case status == "authorized" || status == "provisional" || status == "ephemeral":
		return fmt.Sprintf("Installed the notifier at %s.", notifier.AppPath())
	default:
		return fmt.Sprintf("Installed the notifier at %s, but macOS isn't letting it show notifications yet (%s). Turn them on in System Settings → Notifications → switcch.", notifier.AppPath(), status)
	}
}

// configText renders `switcch config show`.
func configText(c config.Config) string {
	ev := c.EventCommand
	if ev == "" {
		ev = "(off)"
	}
	mf := strings.Join(c.ModelFallback, ",")
	if mf == "" {
		mf = "(off)"
	}
	return fmt.Sprintf("trigger            %s\nthreshold          %g%%\nprepare            %g points\nturnOverrun        %s\nidleMove           %d min\nstampOwner         %t\nrealMemoryDir      %t\nkeepBackgroundWork %t\nmode               %s\nwaitForReset       %t\nnotify             %s\nreturnHome         %s\nreturnAfterManualMove %t\nmodelFallback      %s\neventCommand       %s\nnotice             %s\nmodelNotice        %s\nresumeMessage      %s\n",
		c.Trigger, c.Threshold, c.Prepare, c.TurnOverrun, c.IdleMove, c.StampOwner, c.RealMemoryDir, c.KeepBackgroundWork, c.Mode, c.WaitForReset, c.Notify, c.ReturnHome, c.ReturnAfterManualMove, mf, ev, c.Notice, c.ModelNotice, c.ResumeMessage)
}

// hookPaths returns the user's real ~/.claude/settings.json and the absolute
// path of this switcch binary (what the installed hooks invoke).
func hookPaths() (settings, exe string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	exe, err = os.Executable()
	if err != nil {
		return "", "", err
	}
	return filepath.Join(home, ".claude", "settings.json"), hookExe(exe, exec.LookPath), nil
}

// hookExe is the path the hooks invoke. It prefers the `switcch` found on PATH
// when that is this same binary (e.g. /opt/homebrew/bin/switcch → Cellar/…),
// because a resolved, versioned path disappears on upgrade; otherwise it is
// os.Executable() as-is (never symlink-resolved, for the same reason).
func hookExe(exe string, lookPath func(string) (string, error)) string {
	p, err := lookPath("switcch")
	if err != nil {
		return exe
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	a, err1 := os.Stat(p)
	b, err2 := os.Stat(exe)
	if err1 == nil && err2 == nil && os.SameFile(a, b) {
		return p
	}
	return exe
}

// unknownRefError explains that a first argument matched neither a command nor a
// registered account (e.g. a mistyped subcommand).
func unknownRefError(ref string) error {
	return fmt.Errorf("%q is not a switcch command or a registered account — run `switcch help` for commands, or `switcch accounts` to list accounts", ref)
}

func run(args []string) error {
	if adoptState != "" { // exec'd by a running chat's switcch (hot upgrade)
		return runAdopt(args)
	}
	cmd, err := route(args)
	if err != nil {
		return err
	}
	store, err := account.Load()
	if err != nil {
		return err
	}
	switch cmd.kind {
	case "add":
		a, err := capture.Capture(store, cmd.alias)
		if err != nil {
			return err
		}
		if err := store.Save(); err != nil {
			return err
		}
		label := ""
		if a.Alias != "" {
			label = " (" + a.Alias + ")"
		}
		fmt.Printf("Added account %d: %s%s\n", a.Slot, a.Email, label)
		return nil
	case "accounts":
		accts := store.List()
		if len(accts) == 0 {
			fmt.Println("No accounts registered. Run `switcch add` while logged in to Claude Code.")
			return nil
		}
		for _, a := range accts {
			label := ""
			if a.Alias != "" {
				label = " (" + a.Alias + ")"
			}
			fb := ""
			if pool := store.Pool(a); len(pool) > 1 {
				var names []string
				for _, f := range pool[1:] {
					n := f.Alias
					if n == "" {
						n = f.Email
					}
					names = append(names, n)
				}
				fb = "  → fallback: " + strings.Join(names, ", ")
			}
			lim := ""
			if a.Limit > 0 {
				lim = fmt.Sprintf("  limit %.0f%%", a.Limit)
			}
			fmt.Printf("  %d: %s%s%s%s\n", a.Slot, a.Email, label, lim, fb)
		}
		return nil
	case "list":
		accts := store.List()
		if len(accts) == 0 {
			fmt.Println("No accounts registered. Run `switcch add` while logged in to Claude Code.")
			return nil
		}
		sessions, _ := session.List()
		fmt.Print(renderList(accts, sessions, func(a account.Account) (usage.Usage, error) {
			u, _, err := usage.Cached(context.Background(), a)
			return u, err
		}))
		return nil
	case "remove":
		a, err := capture.Forget(store, cmd.ref)
		if err != nil {
			return err
		}
		if err := store.Save(); err != nil {
			return err
		}
		fmt.Printf("Removed account %d: %s\n", a.Slot, a.Email)
		return nil
	case "status":
		accts := store.List()
		sessions, _ := session.List()
		b, err := statusJSON(accts, sessions, func(a account.Account) (usage.Usage, error) {
			u, _, err := usage.Cached(context.Background(), a)
			return u, err
		}, supervise.LimitedRecently)
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	case "help":
		fmt.Println(usageText)
		return nil
	case "fallback":
		if cmd.clear {
			cmd.refs = nil
		}
		if err := store.SetFallback(cmd.ref, cmd.refs); err != nil {
			return err
		}
		if err := store.Save(); err != nil {
			return err
		}
		if cmd.clear {
			fmt.Printf("%s is now pinned (no fallback)\n", cmd.ref)
		} else {
			fmt.Printf("%s now falls back to: %s\n", cmd.ref, strings.Join(cmd.refs, ", "))
		}
		return nil
	case "limit":
		if cmd.clear {
			if err := store.ClearLimit(cmd.ref); err != nil {
				return err
			}
		} else {
			var limit, prepare *float64
			var overrun *string
			if cmd.value != "" {
				v, _ := strconv.ParseFloat(cmd.value, 64)
				limit = &v
			}
			if cmd.prepare != "" {
				v, _ := strconv.ParseFloat(cmd.prepare, 64)
				prepare = &v
			}
			if cmd.overrun != "" {
				overrun = &cmd.overrun
			}
			if err := store.SetLimitRules(cmd.ref, limit, prepare, overrun); err != nil {
				return err
			}
		}
		if err := store.Save(); err != nil {
			return err
		}
		if cmd.clear {
			fmt.Printf("%s now uses the global threshold, prepare and turnOverrun\n", cmd.ref)
			return nil
		}
		a, _ := store.Resolve(cmd.ref)
		cfg, _ := config.Load()
		fmt.Println(describeLimit(a, cfg))
		return nil
	case "mcp":
		return runMCP(store.List())
	case "version":
		info, _ := debug.ReadBuildInfo()
		fmt.Println("switcch " + versionString(info, version))
		return nil
	case "setup":
		p, exe, err := hookPaths()
		if err != nil {
			return err
		}
		if err := hooks.Install(p, exe); err != nil {
			return err
		}
		fmt.Printf("Installed switcch hooks (%s) in %s\n", strings.Join(hooks.Events, ", "), p)
		info, _ := debug.ReadBuildInfo()
		fmt.Println("Building switcch's notifier app… (macOS may ask you to allow notifications from switcch)")
		ierr := notifier.Install(versionString(info, version))
		st, serr := "", error(nil)
		if ierr == nil {
			st, serr = notifier.Status()
		}
		fmt.Println(setupNotifierMessage(ierr, st, serr))
		if ierr == nil {
			if n := iconNote(notifier.IconInstalled); n != "" {
				fmt.Println(n)
			}
		}
		return nil
	case "notify-test":
		st, err := notifier.Status()
		notifier.PostSync("switcch", "Test notification — this is how switcch will tell you about usage limits and moved chats.", "test", "switcch")
		switch {
		case err != nil:
			fmt.Printf("Sent a test notification via Script Editor (%v).\n", err)
		case st == "authorized" || st == "provisional" || st == "ephemeral":
			fmt.Println("Sent a test notification from switcch.")
		case st == "denied":
			fmt.Println("Notifications from switcch are turned off. Turn them on in System Settings → Notifications → switcch.")
		default:
			fmt.Printf("macOS hasn't allowed switcch's notifications yet (%s). Allow them when asked, or in System Settings → Notifications → switcch.\n", st)
		}
		return nil
	case "uninstall-hooks":
		p, _, err := hookPaths()
		if err != nil {
			return err
		}
		if err := hooks.Uninstall(p); err != nil {
			return err
		}
		fmt.Printf("Removed switcch hooks from %s\n", p)
		return nil
	case "config-set":
		if err := config.Set(cmd.key, cmd.value); err != nil {
			return err
		}
		fmt.Printf("%s = %s\n", cmd.key, cmd.value)
		return nil
	case "config-show":
		c, err := config.Load()
		if err != nil {
			return err
		}
		fmt.Print(configText(c))
		return nil
	case "launch":
		a, err := store.Resolve(cmd.ref)
		if err != nil {
			if errors.Is(err, account.ErrNoAccount) {
				return unknownRefError(cmd.ref)
			}
			return err
		}
		pool, err := resolvePool(store, a, cmd)
		if err != nil {
			return err
		}
		cfg, err := effectiveConfig(cmd)
		if err != nil {
			return err
		}
		if p, exe, err := hookPaths(); err == nil {
			if err := hooks.Install(p, exe); err != nil {
				fmt.Fprintf(os.Stderr, "switcch: warning: could not install hooks (%v) — this chat runs without automatic failover\n", err)
			}
		}
		o := supervise.Options{Pool: pool, Config: cfg, ClaudeArgs: cmd.claudeArgs, Reload: makeReload(cmd, a),
			Adopt: adoptState, Version: currentVersion()}
		if _, exe, err := hookPaths(); err == nil {
			o.Exe = exe // the installed switcch: a new one there takes this chat over
		}
		return friendlyLaunchError(cmd.ref, runSupervised(o))
	}
	return nil
}

// describeLimit explains an account's limit rules in one line.
func describeLimit(a account.Account, cfg config.Config) string {
	name := a.Alias
	if name == "" {
		name = a.Email
	}
	if a.Limit <= 0 {
		return fmt.Sprintf("%s: no limit of its own (uses the global threshold)", name)
	}
	prep := cfg.Prepare
	if a.Prepare != nil {
		prep = *a.Prepare
	}
	over := cfg.TurnOverrun
	if a.Overrun != "" {
		over = a.Overrun
	}
	turns := "a running turn is stopped at the limit and continues elsewhere (or holds)"
	if n, on := config.ParseOverrun(over); !on {
		turns = "running turns always finish"
	} else if n > 0 {
		turns = fmt.Sprintf("a running turn may go to %g%%, then it's stopped", a.Limit+n)
	}
	return fmt.Sprintf("%s: limit %g%% — chats start moving at %g%%; %s", name, a.Limit, max(a.Limit-prep, 1), turns)
}

// adoptState is the state a previous switcch handed over when it exec'd into
// this one (hot upgrade). Taken out of the environment at start, so Claude and
// anything it runs never inherit it.
var adoptState = takeEnv("SWITCCH_ADOPT", os.Getenv, os.Unsetenv)

func init() {
	if adoptState != "" {
		// Taking over a running chat: Ctrl-C / Ctrl-\ belong to Claude from the
		// first instant (Go's default for SIGQUIT would dump and exit).
		ch := make(chan os.Signal, 4)
		signal.Notify(ch, os.Interrupt, syscall.SIGQUIT)
		go func() {
			for range ch {
			}
		}()
	}
}

// runAdopt takes over a chat a previous switcch handed over (hot upgrade). It
// never fails for launch reasons: it uses the launch as it resolves now (fresh
// settings and accounts) when it can, the handed-over one when it can't, and
// if the chat can't be supervised at all it still sees Claude through.
func runAdopt(args []string) error {
	o, pid, err := supervise.ReadHandoff(adoptState)
	if err != nil {
		return supervise.Passthrough(pid)
	}
	o.Adopt, o.Version = adoptState, currentVersion()
	if cmd, err := route(args); err == nil && cmd.kind == "launch" {
		if store, err := account.Load(); err == nil {
			if a, err := store.Resolve(cmd.ref); err == nil {
				if pool, err := resolvePool(store, a, cmd); err == nil && pool[0].Slot == o.Pool[0].Slot {
					o.Pool = pool
					o.Reload = makeReload(cmd, a)
					if cfg, err := effectiveConfig(cmd); err == nil {
						o.Config = cfg
					}
				}
			}
		}
	}
	return runSupervised(o)
}

func takeEnv(k string, getenv func(string) string, unsetenv func(string) error) string {
	v := getenv(k)
	if v != "" {
		_ = unsetenv(k)
	}
	return v
}

// Seams for the hot upgrade.
var (
	superviseRun = supervise.Run
	execve       = syscall.Exec
)

// runSupervised runs the chat; when a newly installed switcch should take it
// over, it execs that binary with the same arguments (same PID, so Claude stays
// its child) — or, if exec fails, carries on here with the same state.
func runSupervised(o supervise.Options) error {
	for {
		err := superviseRun(context.Background(), o)
		var h *supervise.Handoff
		if !errors.As(err, &h) {
			return err
		}
		// Ctrl-C in the instant between exec and the new switcch catching it
		// again must not kill the supervisor.
		signal.Ignore(os.Interrupt, syscall.SIGQUIT)
		env := append(os.Environ(), "SWITCCH_ADOPT="+h.State)
		// argv[0] is the installed path (what ps and Activity Monitor show), not
		// the pinned copy that's exec'd.
		argv0 := o.Exe
		if argv0 == "" {
			argv0 = h.Exe
		}
		_ = execve(h.Exe, append([]string{argv0}, os.Args[1:]...), env)
		signal.Reset(os.Interrupt, syscall.SIGQUIT)
		// exec failed: adopt in this process (still this version: no "updated").
		o.Adopt, o.Version = h.State, ""
	}
}

func currentVersion() string {
	info, _ := debug.ReadBuildInfo()
	return versionString(info, version)
}

// makeReload lets a running chat pick up settings and fallback-list changes:
// when config.json or the account registry changed since the last call, it
// re-runs exactly what launch does with the chat's own launch flags (so
// --threshold, --pin, --fallback … keep winning).
func makeReload(cmd command, a account.Account) func() (config.Config, []account.Account, bool, error) {
	mtime := func(path func() (string, error)) time.Time {
		p, err := path()
		if err != nil {
			return time.Time{}
		}
		fi, err := os.Stat(p)
		if err != nil {
			return time.Time{}
		}
		return fi.ModTime()
	}
	lastCfg, lastAcc := mtime(config.Path), mtime(account.Path)
	return func() (config.Config, []account.Account, bool, error) {
		c, s := mtime(config.Path), mtime(account.Path)
		if c.Equal(lastCfg) && s.Equal(lastAcc) {
			return config.Config{}, nil, false, nil
		}
		lastCfg, lastAcc = c, s
		cfg, err := effectiveConfig(cmd)
		if err != nil {
			return cfg, nil, true, err
		}
		store, err := account.Load()
		if err != nil {
			return cfg, nil, true, err
		}
		// The account as it is now (its fallback list may have changed).
		cur := a
		for _, x := range store.List() {
			if x.Slot == a.Slot {
				cur = x
			}
		}
		pool, err := resolvePool(store, cur, cmd)
		return cfg, pool, true, err
	}
}

var statusTimeout = 3 * time.Second

// runStatusLine is `switcch statusline [--wrap CMD]`: it runs the user's own
// status-line command (if any) exactly as Claude would — same stdin — and, in
// a switcch chat, puts the chat's account in front of its first line. Outside
// switcch chats the output is unchanged. A slow command can't hang it.
func runStatusLine(stdin []byte, wrapped string, getenv func(string) string) string {
	label := ""
	if dir := getenv("SWITCCH_SIGNAL_DIR"); dir != "" {
		if b, err := os.ReadFile(filepath.Join(dir, hooks.LabelFile)); err == nil {
			label = strings.TrimSpace(string(b))
		}
	}
	out := ""
	if wrapped != "" {
		ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", wrapped)
		cmd.Stdin = bytes.NewReader(stdin)
		cmd.Env = os.Environ()
		// The script and everything it starts (git, …) form one process group,
		// killed as a whole on timeout; don't wait on stray children after that.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 100 * time.Millisecond
		b, err := cmd.Output()
		if err == nil || len(b) > 0 {
			out = string(b)
		}
	}
	switch {
	case label == "":
		return out
	case strings.TrimSpace(out) == "":
		return label
	default:
		return label + " · " + out
	}
}

// resolvePool is the session's account pool: the account plus its configured
// fallback, unless --pin (just the account) or --fallback (override list).
func resolvePool(store *account.Store, a account.Account, cmd command) ([]account.Account, error) {
	if cmd.pin {
		return []account.Account{a}, nil
	}
	if cmd.fallback == nil {
		return store.Pool(a), nil
	}
	pool := []account.Account{a}
	for _, r := range cmd.fallback {
		f, err := store.Resolve(strings.TrimSpace(r))
		if err != nil {
			return nil, fmt.Errorf("--fallback %q: %w", r, err)
		}
		if f.Slot != a.Slot {
			pool = append(pool, f)
		}
	}
	return pool, nil
}

// effectiveConfig is the saved config with this launch's flag overrides applied.
func effectiveConfig(cmd command) (config.Config, error) {
	c, err := config.Load()
	if err != nil {
		return c, err
	}
	for _, kv := range [][2]string{{"trigger", cmd.trigger}, {"threshold", cmd.threshold}, {"mode", cmd.mode}} {
		if kv[1] == "" {
			continue
		}
		if err := config.Validate(&c, kv[0], kv[1]); err != nil {
			return c, fmt.Errorf("--%s: %w", kv[0], err)
		}
	}
	return c, nil
}

func main() {
	// Hook entry point: dispatched before anything else so it stays fast and is
	// inert (exit 0) outside switcch sessions.
	// Status line: also dispatched first, since Claude runs it on every refresh.
	if len(os.Args) >= 2 && os.Args[1] == "statusline" {
		wrapped := ""
		if len(os.Args) >= 4 && os.Args[2] == "--wrap" {
			wrapped = os.Args[3]
		}
		in, _ := io.ReadAll(os.Stdin)
		fmt.Print(runStatusLine(in, wrapped, os.Getenv))
		return
	}
	// Hot upgrade: a running chat's switcch asks the newly installed one which
	// saved state it can take over.
	if len(os.Args) == 2 && os.Args[1] == "__handoff-schema" {
		fmt.Println(supervise.StateSchema)
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "__hook" && os.Args[2] == "SessionStart" {
		if out := hooks.StartContext(os.Stdin, os.Getenv); out != "" {
			fmt.Print(out) // a note for the (re)started Claude
		}
		os.Exit(0)
	}
	if len(os.Args) >= 3 && os.Args[1] == "__hook" {
		code, msg := hooks.HandleHook(os.Args[2], os.Stdin, os.Getenv)
		if msg != "" {
			fmt.Fprintln(os.Stderr, msg)
		}
		if code == 0 && os.Args[2] == "UserPromptSubmit" {
			if out := hooks.PromptContext(os.Getenv); out != "" {
				fmt.Print(out) // background work that finished, told with this message
			}
		}
		os.Exit(code)
	}
	err := run(os.Args[1:])
	var ee *supervise.ExitError
	if errors.As(err, &ee) {
		os.Exit(ee.Code) // Claude's own exit status; it already printed why
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "switcch: "+err.Error())
		os.Exit(1)
	}
}
