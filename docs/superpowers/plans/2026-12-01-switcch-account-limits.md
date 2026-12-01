# switcch Per-Account Limits + Reserve Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Per-account usage limits: chats leave an account at its limit, never move onto an account past its limit, and hold (keeping their messages) when they have nowhere to go — with a per-chat `switcch use-reserve`.

**Architecture:** `account.Account.Limit` (registry, live-reloaded). Supervisor computes each account's line (`lineFor`), uses it for arming, for `next()` targets, and for a new hold state; the UserPromptSubmit hook holds prompts while `<sig>/hold` exists (writing a `held` signal with the prompt) and recognises `switcch use-reserve`.

**Tech Stack:** Go 1.23.

**Spec:** `docs/superpowers/specs/2026-12-01-switcch-account-limits-design.md`

## Global Constraints
- Line(a) = a.Limit if > 0, else Threshold (proactive) or 100 (reactive). Limits 1–100.
- A running turn is never cut; held prompts are never lost or reordered; a held prompt never reaches Claude until released.
- Pins and pool rules unchanged; home = launch account.

## Review Focus
- **Several messages typed while holding:** all delivered, in order, once. → Task 2 `TestHeldPromptsDeliveredInOrder`.
- **use-reserve in a chat that isn't holding:** harmless note, nothing sent. → Task 2.
- **Reset while holding with no held message:** hold lifts, nothing sent. → Task 2.
- **Work chat failed over onto personal at 90%:** holds (doesn't move back to a full work, doesn't eat the reserve). → Task 2 `TestOverflowRespectsReserve`.
- **Old switcch chats + new hook:** a `hold` file only exists for new supervisors; old ones never create it. → by construction.

---
### Task 1: Per-account limit (registry, CLI, lines, targets)
Files: `internal/account/*`, `cmd/switcch/main.go`, `internal/supervise/{supervise,home,announce}.go` (+ tests).
- `Account.Limit float64 \`json:"limit,omitempty"\``; `(*Store) SetLimit(ref string, pct float64) error` (0 clears; rejects <0 or >100); `switcch limit <account> <N>|--clear`; `accounts` shows `limit N%`.
- Supervisor: `func (c *chat) lineFor(a account.Account) float64`; arming uses lineFor(active); polling runs when proactive OR active has a Limit; `next(limit)` callers additionally require target peak < lineFor(target); homeReady/line() use lineFor(home).
- Tests: store SetLimit/Clear/validation/persist; route `limit`; `TestLeaveAtAccountLimit` (global threshold 95, work Limit 80, usage 85 ⇒ arms/moves); `TestNoMoveOntoFullTarget` (personal Limit 90 at 92 ⇒ work chat at hard limit has no target).
- Commit `feat: per-account usage limits`.

### Task 2: Hold, held prompts, use-reserve
Files: `internal/hooks/handle.go` (+ test), `internal/supervise/*` (+ tests), notifications/status label.
- Hook: `HoldFile = "hold"`; UserPromptSubmit while hold exists ⇒ write `held` signal {prompt}, exit 2 with "switcch: <account> is at its reserve — message held. Send \"switcch use-reserve\" to use the reserve for this chat."; prompt "switcch use-reserve" ⇒ `use-reserve` signal, exit 2.
- Supervisor: hold when active ≥ lineFor(active), no viable target, and !reserveOK; collect held prompts (in order); release on use-reserve (reserveOK until active's next reset; relaunch same account with joined prompts if any) or when active < its line again (deliver held prompts if any); announce `reserve` once per account/window; label `"<acct> (reserve)"` while holding.
- Tests: hook classify/handle; `TestHoldAtReserve` (personal pinned Limit 90 at 91 ⇒ hold file, notice, typed prompt not delivered); `TestUseReserveReleasesAndSends`; `TestHeldPromptsDeliveredInOrder`; `TestHoldLiftsAtReset` (deliver held; none ⇒ nothing); `TestOverflowRespectsReserve`; `TestUseReserveWhenNotHolding`.
- Commit `feat: hold chats at an account's reserve; switcch use-reserve`.

### Task 3: Docs, review, release
- README + help (`switcch limit`, reserve, use-reserve). Final review; release v0.1.6 on the user's go-ahead; then `switcch limit work 95`, `switcch limit personal 90`.
