// Package config holds switcch's user settings (failover trigger, threshold,
// mode, notice text), stored at ${XDG_CONFIG_HOME:-~/.config}/switcch/config.json.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config is switcch's user configuration. Zero-value fields take defaults.
type Config struct {
	// Trigger: "proactive" (switch at Threshold, at a turn end) or "reactive"
	// (switch only on an actual limit hit).
	Trigger string `json:"trigger"`
	// Threshold: % of the 5h or 7d window (whichever is higher), 1–100.
	Threshold float64 `json:"threshold"`
	// Mode: "auto" (switch) or "advisory" (notify only).
	Mode string `json:"mode"`
	// Notice is the in-chat message shown when a chat is moved.
	Notice string `json:"notice"`
	// Prepare: from (limit − Prepare) an account's chats move at their next
	// safe point, and it takes in no chats from other accounts. Applies to an
	// account's own limit, and to Threshold when Trigger is proactive. 0 = off.
	Prepare float64 `json:"prepare"`
	// TurnOverrun: how far past its limit a running turn may take an account
	// before switcch stops it and continues it elsewhere (or holds it): a
	// number of percentage points, or "off" (turns always finish).
	TurnOverrun string `json:"turnOverrun"`
	// IdleMove: a chat marked to move that has been idle this many minutes
	// reopens on its target quietly (no message, no turn); 0 = only with the
	// next message.
	IdleMove int `json:"idleMove"`
	// StampOwner: when switcch starts a conversation on an account, it records
	// that account as the conversation's owner (Claude Code 2.1.339+ otherwise
	// stops a conversation reopened under another account). A safety net next
	// to CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG. Default true.
	StampOwner bool `json:"stampOwner"`
	// RealMemoryDir: start Claude with its auto memory pointed at the real
	// folder behind the profile's projects link, so saving a memory doesn't
	// stop the chat at "… via a symlink" (Claude asks before writing through a
	// link). Default true; a chat's own autoMemoryDirectory always wins.
	RealMemoryDir bool `json:"realMemoryDir"`
	// KeepBackgroundWork: a chat with background commands running moves like
	// any other — the commands keep running across the restart, and switcch
	// tells the resumed Claude about them and when they finish. false: such a
	// chat waits (until the work ends or the next message). Default true.
	KeepBackgroundWork bool `json:"keepBackgroundWork"`
	// EventCommand is run (sh -c, JSON event on stdin) when a limit is hit or a
	// chat's pool is exhausted; "" = off. The router seam (spec §5.9).
	EventCommand string `json:"eventCommand"`
	// WaitForReset: when every pool account is dry, wait for the earliest reset
	// and continue the chat (spec §5.6, opt-in).
	WaitForReset bool `json:"waitForReset"`
	// ModelFallback: on a model-specific cap, try these models on the same
	// account before switching accounts; empty = off (spec §5.5).
	ModelFallback []string `json:"modelFallback"`
	// ModelNotice is the message for a model fallback ({account} {from} {to}).
	ModelNotice string `json:"modelNotice"`
	// ResumeMessage is sent when a waiting chat resumes after a reset.
	ResumeMessage string `json:"resumeMessage"`
	// Notify: "all" (threshold heads-up + limits + moves), "limits" (no
	// heads-up) or "off". Each is sent once per account and event.
	Notify string `json:"notify"`
	// ReturnHome: "auto" — a chat that moved off its home (launch) account
	// returns once that account's limit has reset — or "off". Automatic even
	// in advisory mode (returning only reduces use of the fallback).
	ReturnHome string `json:"returnHome"`
	// ReturnAfterManualMove: also return chats the user moved deliberately
	// (a "switcch move" made while home still had room). Default false.
	ReturnAfterManualMove bool `json:"returnAfterManualMove"`
}

// Defaults (decided with the user 2026-11-17).
func Defaults() Config {
	return Config{
		Trigger:            "proactive",
		Threshold:          90,
		Mode:               "auto",
		Notice:             "[switcch] {from} hit its usage limit — continuing on {to}.",
		ModelFallback:      []string{"sonnet"},
		ModelNotice:        "[switcch] {account} hit its {from} limit — continuing with {to}.",
		ResumeMessage:      "[switcch] The usage limit has reset — continue where you left off.",
		Notify:             "all",
		ReturnHome:         "auto",
		Prepare:            5,
		TurnOverrun:        "0",
		IdleMove:           2,
		StampOwner:         true,
		RealMemoryDir:      true,
		KeepBackgroundWork: true,
	}
}

// ParseOverrun reads a turnOverrun value: (points, true), or (0, false) for
// "off". Empty means the default, 0.
func ParseOverrun(v string) (float64, bool) {
	if v == "off" {
		return 0, false
	}
	n, _ := strconv.ParseFloat(v, 64)
	return n, true
}

// Path is the config file's location.
func Path() (string, error) { return path() }

func path() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "switcch", "config.json"), nil
}

// Load reads the config, filling unset fields with defaults.
func Load() (Config, error) {
	c := Defaults()
	p, err := path()
	if err != nil {
		return c, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return Defaults(), fmt.Errorf("config: %s is not valid JSON: %w", p, err)
	}
	// Keys absent from the file kept their defaults (we decoded onto them);
	// a present-but-invalid value is an error, never a silent behaviour change.
	d := Defaults()
	for k, v := range map[string]*string{"notice": &c.Notice, "modelNotice": &c.ModelNotice, "resumeMessage": &c.ResumeMessage} {
		if *v == "" {
			*v = map[string]string{"notice": d.Notice, "modelNotice": d.ModelNotice, "resumeMessage": d.ResumeMessage}[k]
		}
	}
	checks := [][2]string{
		{"trigger", c.Trigger},
		{"threshold", strconv.FormatFloat(c.Threshold, 'f', -1, 64)},
		{"mode", c.Mode},
		{"prepare", strconv.FormatFloat(c.Prepare, 'f', -1, 64)},
		{"turnOverrun", c.TurnOverrun},
		{"idleMove", strconv.Itoa(c.IdleMove)},
		{"notify", c.Notify},
		{"returnHome", c.ReturnHome},
	}
	for _, kv := range checks {
		probe := c
		if err := Validate(&probe, kv[0], kv[1]); err != nil {
			return Defaults(), fmt.Errorf("config: %s: %w", p, err)
		}
	}
	return c, nil
}

// ValidOverrun checks a turnOverrun value: "off" or 0–50 points.
func ValidOverrun(v string) error {
	if v == "off" {
		return nil
	}
	if n, err := strconv.ParseFloat(v, 64); err != nil || !(n >= 0 && n <= 50) {
		return fmt.Errorf("turnOverrun must be off or a number of percentage points from 0 to 50, got %q", v)
	}
	return nil
}

// Validate checks one key/value without persisting it.
func Validate(c *Config, key, value string) error {
	switch key {
	case "trigger":
		if value != "proactive" && value != "reactive" {
			return fmt.Errorf("trigger must be proactive or reactive, got %q", value)
		}
		c.Trigger = value
	case "threshold":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 1 || n > 100 {
			return fmt.Errorf("threshold must be a number from 1 to 100, got %q", value)
		}
		c.Threshold = n
	case "mode":
		if value != "auto" && value != "advisory" {
			return fmt.Errorf("mode must be auto or advisory, got %q", value)
		}
		c.Mode = value
	case "notice":
		c.Notice = value
	case "returnHome":
		if value != "auto" && value != "off" {
			return fmt.Errorf("returnHome must be auto or off, got %q", value)
		}
		c.ReturnHome = value
	case "returnAfterManualMove":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("returnAfterManualMove must be true or false, got %q", value)
		}
		c.ReturnAfterManualMove = b
	case "notify":
		if value != "all" && value != "limits" && value != "off" {
			return fmt.Errorf("notify must be all, limits or off, got %q", value)
		}
		c.Notify = value
	case "eventCommand":
		c.EventCommand = value
	case "waitForReset":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("waitForReset must be true or false, got %q", value)
		}
		c.WaitForReset = b
	case "modelFallback":
		models := []string{}
		for _, m := range strings.Split(value, ",") {
			if m = strings.TrimSpace(m); m != "" {
				models = append(models, m)
			}
		}
		c.ModelFallback = models
	case "modelNotice":
		c.ModelNotice = value
	case "resumeMessage":
		c.ResumeMessage = value
	case "idleMove", "idleMigrateMinutes": // the old name still works
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("idleMove must be a number of minutes, 0 or more, got %q", value)
		}
		c.IdleMove = n
	case "keepBackgroundWork":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("keepBackgroundWork must be true or false, got %q", value)
		}
		c.KeepBackgroundWork = b
	case "realMemoryDir":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("realMemoryDir must be true or false, got %q", value)
		}
		c.RealMemoryDir = b
	case "stampOwner":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("stampOwner must be true or false, got %q", value)
		}
		c.StampOwner = b
	case "prepare":
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 || n > 50 {
			return fmt.Errorf("prepare must be a number of percentage points from 0 to 50, got %q", value)
		}
		c.Prepare = n
	case "turnOverrun":
		if err := ValidOverrun(value); err != nil {
			return err
		}
		c.TurnOverrun = value
	default:
		return fmt.Errorf("unknown setting %q (trigger, threshold, mode, prepare, turnOverrun, idleMove, stampOwner, realMemoryDir, keepBackgroundWork, notice, eventCommand, waitForReset, modelFallback, modelNotice, resumeMessage, notify, returnHome, returnAfterManualMove)", key)
	}
	return nil
}

// Set validates and persists one setting.
func Set(key, value string) error {
	c, err := Load()
	if err != nil {
		return err
	}
	if err := Validate(&c, key, value); err != nil {
		return err
	}
	p, err := path()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
