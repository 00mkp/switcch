# switcch: Notification Rework + Auto-Return Home Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Notifications that arrive once per account and event (not once per chat), posted by a real "switcch" macOS app, and chats that fail over to a fallback account come back to their home account automatically once its limit resets.

**Architecture:** Builds on branch `feat/v0.1.3-notify-move` (unreleased: `switcch move`, split advisory notices). A new `internal/notice` package de-duplicates notifications across all running supervisors through a locked state file in the runtime dir; a new `internal/notifier` package builds and drives a tiny Swift helper app (`switcch-notify.app`), falling back to `osascript`. Return-home logic lives in a new `internal/supervise/home.go`, reusing the existing arm → turn-end / next-prompt move path.

**Tech Stack:** Go 1.23 (`go 1.23.0`), stdlib + `golang.org/x/sys` + `golang.org/x/text`; Swift (`swiftc` from the Xcode Command Line Tools) for the helper app; macOS 13+.

**Spec:** `docs/superpowers/specs/2026-11-04-switcch-design.md` (§5.3 failover, §5.5, §5.6) plus the decisions below (user, 2026-11-30 / 2026-12-01). Prior plans' Global Constraints still apply (`2026-11-17-switcch-phase4-failover.md`, `2026-11-18-switcch-phase5-seam-release.md`).

## Decisions (user)

- Leaving the home account: unchanged (`mode` auto moves; advisory asks via notification + `switcch move`).
- **Returning home is automatic even in advisory mode** (returning only reduces use of the fallback).
- Manual moves: **respected by default** (a chat the user moved deliberately stays); configurable to always return.
- Notifications default: heads-up (threshold) + limits + moves; **one per account per event**; config `notify all|limits|off`.
- Clicking a notification does nothing.

## Global Constraints

- Never write to stderr while Claude's TUI runs; all in-session messages go through the notifier.
- Never move a chat mid-turn: moves happen at a turn end (no background work) or on the next prompt (prompt carried verbatim), as today.
- Moves stay within the chat's own pool; a pin never moves.
- Notification copy: title `switcch`; body states account, %, folder or chat count, and the action (e.g. "send `switcch move`"). Lowercase app name `switcch` everywhere user-visible.
- Helper app: bundle id `io.github.00mkp.switcch`, display name `switcch`, `LSUIElement`, ad-hoc signed (`codesign --sign -`), installed at `${XDG_DATA_HOME:-~/.local/share}/switcch/switcch-notify.app`, built by `switcch setup` from Swift source embedded in the Go binary. No swiftc ⇒ warn and keep the osascript fallback. Notifications turned off by the user in System Settings ⇒ stay silent (never route around it).
- New config keys (validated by `config.Load`, settable via `config set`, shown by `config show`): `notify` = `all` (default) | `limits` | `off`; `returnHome` = `auto` (default) | `off`; `returnAfterManualMove` = `false` (default) | `true`.
- A `switcch move` made while the home account is over its line (≥ threshold, or hard-limited) counts as a failover, not a deliberate manual move — so advisory-mode users (whose every move out is a `switcch move`) still get chats back automatically.

## Review Focus

- **Right after a reset, a stale usage reading or clock skew** must not make chats return and immediately bounce: return needs reset-time passed + grace AND a fresh reading under the line AND no recent hard-limit marker; a chat that returns and is limited again leaves once and does not return until the next window. → Task 4 `TestReturnHomeDoesNotFlap`.
- **Many chats on one account crossing a line at once** must give exactly one notification. → Task 3 `TestOneNoticePerAccountAcrossChats`.
- **A missing, corrupt or unwritable notices file** never crashes or blocks a supervisor; worst case a duplicate notification. → Task 1 `TestPostSurvivesBadStateFile`.
- **Notifier app missing / swiftc missing / notifications denied** behave as in Global Constraints. → Task 2 tests.
- **User typing while a return is armed**: the message is carried to the home account verbatim. → Task 4 `TestReturnCarriesTypedPrompt`.

---

### Task 1: `internal/notice` — once per account and event, across all chats

**Files:** Create `internal/notice/notice.go`, `internal/notice/notice_test.go`

**Interfaces:**
- Produces:
  - `type Event struct { Key string; Window time.Time; Text string; ID string; Thread string }` — `Key` like `"limit:2"`; `Window` = the reset time of the usage window the event belongs to (zero = unknown); `ID` = notification identifier for in-place replacement (empty = unique); `Thread` = grouping (the account name).
  - `func Post(root string, e Event, send func(title, body, id, thread string)) bool` — posts unless an entry for `e.Key` with the same `Window` exists (zero Window: an entry newer than 5h counts as the same); records it; returns whether it posted. State: `<root>/notices.json`, guarded by `syscall.Flock` on `<root>/notices.lock`.
  - `func Count(root, key string, window time.Time) int` and `func Bump(root, key string, window time.Time) int` — per-window counter (for "N chats moved…"), same file/lock.

- [ ] **Step 1: Failing tests** — `TestPostOncePerWindow` (2 posts same key+window ⇒ 1 send; new window ⇒ sends again); `TestPostConcurrent` (20 goroutines, same event ⇒ exactly 1 send); `TestPostZeroWindowExpires` (zero Window: second post inside 5h suppressed, after 5h — inject `now` seam — sent); `TestBumpCounts` (3 bumps ⇒ 3, new window ⇒ 1); `TestPostSurvivesBadStateFile` (notices.json = `{garbage` ⇒ Post sends once and rewrites a valid file; unwritable root ⇒ sends, returns true, no panic).
- [ ] **Step 2:** `go test ./internal/notice/` ⇒ FAIL (undefined).
- [ ] **Step 3:** implement; JSON map `key → {window, at, count}`; atomic write (temp + rename); prune entries older than 8 days on write.
- [ ] **Step 4:** `go test ./internal/notice/ -count=5 -race` ⇒ PASS.
- [ ] **Step 5:** commit `feat(notice): one notification per account and event across all chats`.

### Task 2: `internal/notifier` — a real switcch notifier app

**Files:** Create `internal/notifier/notifier.go`, `internal/notifier/notifier_test.go`, `internal/notifier/switcch-notify.swift` (embedded with `//go:embed`); Modify `cmd/switcch/main.go` (`setup` installs it; new `switcch notify test`).

**Interfaces:**
- Produces:
  - `func AppPath() string` — `${XDG_DATA_HOME:-~/.local/share}/switcch/switcch-notify.app`.
  - `func Install() error` — writes the Swift source to a temp dir, `swiftc -O -target $(uname -m)-apple-macos13.0`, writes `Contents/Info.plist` (keys: `CFBundleName`/`CFBundleDisplayName` = `switcch`, `CFBundleIdentifier` = `io.github.00mkp.switcch`, `CFBundleExecutable` = `switcch-notify`, `CFBundlePackageType` = `APPL`, `LSUIElement` = true, `CFBundleShortVersionString` = the switcch version), ad-hoc `codesign`, installs atomically (build next to, then rename over), then runs it once with `--authorize` so macOS asks for permission at setup time. Seams: `swiftc`, `codesign`, `run` (exec).
  - `func Post(title, body, id, thread string)` — non-blocking (goroutine, 10s timeout). App present ⇒ run `<app>/Contents/MacOS/switcch-notify --title … --body … [--id …] [--thread …]`; app absent ⇒ `osascript` (today's `macNotify`). Seam `post` for tests in other packages.
  - Swift helper: posts via `UNUserNotificationCenter` (pattern: `~/Local/Personal/PersonalProjects/mutewake/src/Notifier.swift`): delegate shows `.banner, .list` while it runs; `--id` reused as the request identifier so a later post replaces the earlier banner; `--thread` → `threadIdentifier` (group per account); waits for the add completion, then exits; `.denied` ⇒ exit silently; `--authorize` ⇒ request `.alert`, wait, exit.

- [ ] **Step 1: Failing tests** — `TestInstallBuildsBundle` (stub swiftc writes a file to `-o`; assert Info.plist values above, executable at `Contents/MacOS/switcch-notify`, codesign called with `--sign -`, `--authorize` run once); `TestInstallWithoutSwiftc` (swiftc missing ⇒ error mentioning "Command Line Tools", no partial app left); `TestPostUsesAppElseOsascript` (app dir present ⇒ app argv with `--title/--body/--id/--thread`; absent ⇒ osascript argv); `TestPostNeverBlocks` (runner sleeping 5s ⇒ Post returns < 50ms).
- [ ] **Step 2:** run ⇒ FAIL.
- [ ] **Step 3:** implement Go side + Swift helper.
- [ ] **Step 4: Real check (macOS):** `go run ./cmd/switcch setup` then `go run ./cmd/switcch notify test` ⇒ a banner titled "switcch" appears (permission prompt on first run); a second `notify test` with the same id replaces it. Verify the helper works when exec'd directly; if macOS only delivers via LaunchServices, switch `Post` to `open -g -n <app> --args …` and ledger a ruling. Remove nothing the user installed.
- [ ] **Step 5:** `go test ./...` ⇒ PASS; commit `feat(notifier): post as a real switcch app, built by switcch setup`.

### Task 3: Supervisor speaks through notice + notifier; `notify` setting

**Files:** Modify `internal/config/config.go` (+ test), `internal/supervise/supervise.go` (+ test); Create `internal/supervise/announce.go`.

**Interfaces:**
- Consumes: `notice.Post/Bump` (Task 1), `notifier.Post` (Task 2).
- Produces: `config.Config.Notify string` (`all`|`limits`|`off`, default `all`). In supervise: `func (c *chat) announce(kind string, acct account.Account, window time.Time, text, id string)` — `kind` ∈ `threshold` (sent only when Notify=`all`), `limit`, `moved`, `returned` (sent unless `off`); key = `kind + ":" + slot` (moved/returned: `kind:from:to`); routes through `notice.Post` with the runtime root; replaces `advise()`, the per-chat `notified` map and the direct `notify(...)` calls for automatic moves. `chatsOn func(slot int) int` seam (default: live sessions on that slot from `session.List`). Window for an account = reset time of its binding window (the window at/over the line), from `usageOf`.
- Copy (exact):
  - threshold, advisory: `"<acct> is at <N>% — <k> chat(s) on it. Send \"switcch move\" in a chat to continue it on <target>."` (no target ⇒ drop the second sentence)
  - threshold, auto: `"<acct> is at <N>% — its <k> chat(s) will continue on <target> as each turn ends."`
  - limit: `"<acct> hit its usage limit — <k> chat(s) on it. Send \"switcch move\" in a chat to continue it on <target>."` (auto mode: suppressed when the chat actually moves — the `moved` notice covers it; still sent when no account can take the chat)
  - moved (replace in place, id `moved:<from>:<to>`): `"<n> chat(s) moved from <from> to <to>."` with `n = notice.Bump(...)`
  - returned (id `returned:<to>`): `"<to>'s <5-hour|weekly> limit reset — <n> chat(s) moved back to <to>."`
- Manual moves (`switcch move`) post nothing; model fallback posts nothing new (its in-chat note suffices).

- [ ] **Step 1: Failing tests** — `TestOneNoticePerAccountAcrossChats` (two scripted supervisors, same RuntimeDir root, both on work at 91%, advisory ⇒ exactly 1 captured send); `TestLimitNoticeAfterHeadsUp` (same root: heads-up then a hard limit ⇒ 2 sends total across both chats); `TestNotifySetting` (`limits` ⇒ no heads-up, limit still sent; `off` ⇒ nothing); `TestMovesCollapse` (auto, two chats hard-limited ⇒ sends with the same id, last body "2 chats moved from work to personal."); `TestManualMoveIsSilent`; config: `Notify` default `all`, `Set("notify","some")` errors.
- [ ] **Step 2:** run ⇒ FAIL.
- [ ] **Step 3:** implement; the `scripted` test harness gains an option to share one RuntimeDir between two runs.
- [ ] **Step 4:** `go test ./... -count=2` ⇒ PASS.
- [ ] **Step 5:** commit `feat(supervise): one notification per account and event; notify setting`.

### Task 4: Auto-return home

**Files:** Create `internal/supervise/home.go` (+ `home_test.go`); Modify `internal/supervise/supervise.go` (call sites), `internal/config/config.go` (+ test).

**Interfaces:**
- Consumes: Task 3 `announce`.
- Produces: config `ReturnHome string` (`auto`|`off`, default `auto`), `ReturnAfterManualMove bool` (default false). In supervise:
  - `type away struct { home account.Account; window string /* "5-hour"|"weekly"|"" */; resetsAt time.Time; sticky bool }`; `chat.away *away`.
  - `func (c *chat) leftHome(m *move)` — called when a move takes the chat off its home (`o.Pool[0]`): records the binding window of home (the window at/over the trigger line, via `usageOf`), `sticky = m.manual && !homeOverLine()` (see Global Constraints). Moving onto home clears `away`.
  - `func (c *chat) checkReturn()` — every `usagePollInterval` while away: if `ReturnHome=="auto"` and (`!sticky` or `ReturnAfterManualMove`) and `clock() >= resetsAt+resetGrace` (zero `resetsAt` ⇒ skip the time test) and fresh `usageOf(home)` peak < line (line = `Threshold` when proactive, 100 when reactive) and `!limitedRecently(home)` and `!failed[home]` ⇒ arm with target home (`c.armedTo = &home`). Runs regardless of `mode` (returning is automatic even in advisory).
  - Intercept and turn-end moves use `c.armedTo` when set (instead of recomputing `next`), so an armed return goes home.
  - Return relaunch message: `"[switcch] <home>'s <window> limit reset — back on <home>."` (no window ⇒ `"[switcch] <home> has usage again — back on <home>."`); announce `returned`.

- [ ] **Step 1: Failing tests** (scripted harness; launches must keep blocking — add a `block-always` fake act; usage stub switches from `{5h: 100, resets +3min}` to `{5h: 10}` once the fake clock passes +3min):
  - `TestReturnHomeAfterReset` (auto; hard limit ⇒ moves to personal; after reset + a turn end ⇒ third launch on work, message contains "back on work", `resumeOf` sid unchanged).
  - `TestReturnHomeWaitsForUsage` (reset time passed but usage still 95 ⇒ no return).
  - `TestReturnHomeDoesNotFlap` (after returning, work hard-limits again ⇒ moves out once more; reset time passed but limited marker fresh ⇒ no second return).
  - `TestManualMoveSticky` (`switcch move personal` while work at 20% ⇒ never returns; with `ReturnAfterManualMove` ⇒ returns) and `TestManualMoveOverLineReturns` (`switcch move` while work ≥ threshold ⇒ returns after reset — advisory case).
  - `TestReturnHomeInAdvisory` (advisory + over-line `switcch move` ⇒ returns automatically).
  - `TestReturnCarriesTypedPrompt` (return armed, idle, user types ⇒ intercept carries the prompt to work).
  - `TestReturnHomeOff` (`returnHome off` ⇒ stays).
  - config: defaults `auto`/false; `Set("returnHome","sometimes")` errors.
- [ ] **Step 2:** run ⇒ FAIL.
- [ ] **Step 3:** implement.
- [ ] **Step 4:** `go test ./... -count=2` ⇒ PASS; mutate the four return conditions (time, usage, marker, sticky) and confirm each is killed by a named test.
- [ ] **Step 5:** commit `feat(supervise): chats return to their home account after its limit resets`.

### Task 5: Docs, help, release prep

**Files:** Modify `README.md`, `cmd/switcch/main.go` (help text, `config show`).

- [ ] **Step 1:** README "How failover works": return-home bullet (when, safe-point rule, sticky manual moves + option, advisory still returns); notifications bullet (one per account/event, notifier app via `switcch setup`, System Settings control, `notify` setting); config table rows `notify`, `returnHome`, `returnAfterManualMove`. Help lists `switcch notify test`.
- [ ] **Step 2:** verify every README command exists in `switcch help`; `config show` lists the new keys (extend `TestConfigTextListsEveryKey`).
- [ ] **Step 3:** commit `docs: notifications and return-home`. Release (merge, push, tag `v0.1.3`, GitHub release, install) happens only after the final review and the user's go-ahead.

### Task 6: Manual verification (user)

- [ ] `switcch setup` ⇒ macOS asks to allow "switcch" notifications; allow.
- [ ] With several work chats open, cross work's threshold (or `--threshold 1`): exactly one notification.
- [ ] Hit a work 5-hour limit, `switcch move` (advisory) ⇒ chat continues on personal; after work's reset, the chat's next turn end / message happens on work with "back on work"; one "moved back" notification.
