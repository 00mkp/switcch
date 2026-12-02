# switcch Hot Upgrade + Intercept List Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: superpowers:executing-plans. Steps use checkbox (`- [ ]`) syntax.

**Goal:** running chats switch to a newly installed switcch at a safe point without restarting Claude; no intercepted message is ever overwritten.
**Spec:** `docs/superpowers/specs/2026-12-01-switcch-hot-upgrade-design.md`

## Global Constraints
- Claude is never signalled, restarted or re-parented by a handoff. A handoff happens only when no turn is running.
- An incompatible or broken new binary never ends a chat.
- New hook ↔ old supervisor and old hook ↔ new supervisor both keep working.

## Review Focus
- State that doesn't survive: anything in `chat` not saved/restored. → `TestHandoffStateCoversChat`, `TestHandoffKeepsHoldAndHeldMessages`.
- The old supervisor's leftover goroutines/defers (sigDir removal!) on handoff. → `TestHotUpgradeKeepsClaudeRunning`.
- Exec failure fallback; SWITCCH_ADOPT leaking to Claude. → main tests.
- Several messages typed while armed: all delivered in order. → `TestInterceptsAllDelivered`.

### Task 1: Intercept list (#2)
hooks: `CapsFile`, list append/take helpers (shared with held); hook appends when caps advertise it. Supervisor writes caps, reads list + legacy signal. Tests: hook (caps / no caps), supervisor two intercepts delivered in order. Commit.

### Task 2: Handoff + adopt (supervise)
`Options.Exe/Adopt/Version`, `Handoff` error, `StateSchema`, save/restore, `adoptWait`, safe-point check, schema check seam, notification. Tests: keeps Claude running and supervising (move after adopt), keeps state (hold + held message, away), not while busy, incompatible schema, real file-replacement detection. Commit.

### Task 3: main wiring + e2e
`__handoff-schema`; launch passes Exe/Adopt/Version, unsets SWITCCH_ADOPT; exec on Handoff with fallback. Real-OS check of exec keeping the child (standalone probe, done; not in the repo); first real upgrade verified with the user on a live chat after release. README, CHANGELOG, docs pass. Review, release v0.1.7.
