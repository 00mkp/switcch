# switcch Live Settings + Status-Line Account Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Running chats pick up settings/fallback changes within a minute, and each chat's account shows in Claude Code's status line, set up by switcch.

**Architecture:** `supervise.Options` gains `Reload func() (config.Config, []account.Account, bool, error)`; `main` builds it from the launch flags (re-running `effectiveConfig`/`resolvePool` when either file's mtime changed). The hooks installer also wraps `statusLine.command`; a new `switcch statusline` command reads a label file the supervisor keeps in the signal dir.

**Tech Stack:** Go 1.23 (`go 1.23.0`), stdlib + x/sys + x/text.

**Spec:** `docs/superpowers/specs/2026-12-01-switcch-live-settings-statusline-design.md`

## Global Constraints
- Reload checked at most once per `usagePollInterval`; a bad file never replaces good settings; launch overrides win; home = launch account; in-flight armed moves unaffected.
- Status line: label `"<account> · "`; away from home `"<account> (from <home>) · "`; non-switcch chats ⇒ wrapped output unchanged; no statusLine ⇒ untouched; uninstall restores the exact original command.
- settings.json edits keep key order and every other key (existing editor).

## Review Focus
- **Status-line command containing quotes/`$`/spaces** (e.g. `bash -c 'x "y"'`): wrap + unwrap round-trips byte-for-byte. → Task 2 `TestStatusLineWrapRoundTrip`.
- **Wrapped command slow/failing/multi-line**: status line still shows the prefix; never hangs Claude (timeout). → Task 2 `TestStatusLineRunner`.
- **Nested/plain claude** (no SWITCCH_SIGNAL_DIR): output byte-identical to the wrapped command. → Task 2.
- **Settings edited mid-write / invalid JSON**: running chats keep last good settings. → Task 1 `TestReloadKeepsLastGood`.
- **Fallback cleared while away**: chat stays; no panic on armed pointer into old pool. → Task 1 `TestReloadPoolWhileAway`.

---

### Task 1: Live settings
**Files:** Modify `internal/supervise/supervise.go` (+ test), `cmd/switcch/main.go` (+ test), `internal/config/config.go` (export `Path()`), `internal/account/store.go` (export registry path if needed).
**Interfaces:** `Options.Reload func() (cfg config.Config, pool []account.Account, changed bool, err error)` (nil = never reload). Supervisor: `chat.reload()` called from tick at most once per `usagePollInterval`; applies when changed && err == nil (keeps `Pool[0]`'s slot as home: if the new pool's first slot differs, ignore the pool part). main: `makeReload(cmd command, a account.Account) func() (...)` tracks the two files' mtimes.
- [ ] Failing tests: `TestReloadAppliesMode` (advisory chat; Reload flips to auto; then a hard limit ⇒ moves); `TestReloadAddsFallback` (pinned pool [work]; Reload returns [work, personal]; hard limit ⇒ moves); `TestReloadKeepsLastGood` (Reload returns err ⇒ settings unchanged); `TestReloadPoolWhileAway` (away on personal, Reload returns [work] ⇒ stays, no panic); main `TestMakeReloadOverridesWin` (file sets threshold 50, launch `--threshold 95` ⇒ reloaded cfg 95; unchanged mtimes ⇒ changed=false).
- [ ] RED → implement → `go test ./...` PASS → commit `feat(supervise): running chats pick up settings and fallback changes`.

### Task 2: Account in the status line
**Files:** Modify `internal/hooks/install.go` (+ test), `internal/hooks/handle.go` (const `LabelFile = "label"`), `internal/supervise/supervise.go` (write label), `cmd/switcch/main.go` (`statusline` command + runner) (+ tests).
**Interfaces:** `hooks.WrapStatusLine(cmd, exe string) string`, `hooks.UnwrapStatusLine(cmd string) (orig string, ok bool)`; Install wraps an existing `statusLine.command` (re-pointing an existing wrap at `exe`), Uninstall unwraps. main: `statusLabel(dir string) string`, `runStatusLine(stdin []byte, wrapped string, getenv func(string) string) string` (5s timeout; prefix first line).
- [ ] Failing tests: `TestStatusLineWrapRoundTrip` (cases: `${HOME}/.claude/statusline.sh`, `bash -c 'x "y" $Z'`, path with spaces); `TestInstallWrapsStatusLine` (wrapped once after 2 installs; new exe re-points; no statusLine ⇒ none added; Uninstall restores original bytes); `TestStatusLineRunner` (switcch dir with label "work · " + command `echo hi` ⇒ "work · hi"; no SWITCCH_SIGNAL_DIR ⇒ "hi"; failing command ⇒ "work · "; multi-line output ⇒ prefix on first line only; stdin passed through); supervise `TestLabelFollowsTheChat` (label "work · " at launch, "personal (from work) · " after a move).
- [ ] RED → implement → `go test ./...` PASS → commit `feat: the chat's account in Claude Code's status line`.

### Task 3: Docs, real check, release
- [ ] README: live settings (what updates, ~1 min, overrides win) and the status line (what it shows, uninstall). Help text lists `switcch statusline`.
- [ ] Real check: build; `switcch setup` from the branch build into a temp HOME copy of settings.json (not the real one) ⇒ wrapped command runs the user's real statusline.sh with a sample JSON and prints the prefix.
- [ ] Final review; release v0.1.5 only on the user's go-ahead.
