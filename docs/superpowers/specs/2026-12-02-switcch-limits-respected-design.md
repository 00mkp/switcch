# switcch: limits that hold, idle moves, chats that can reach each other — design (2026-12-02)

**Status:** shipped in v0.1.9. Also in that release: `switcch list` shows when each window resets and says when a plan has no 5-hour window (the usage response reports `five_hour: null`, e.g. on plans without a session limit); one notification per event (moves, returns, upgrades) instead of one per chat.

**Reported (real use):** (1) idle work chats marked to move never moved — the orchestrator that would have messaged them had moved to personal and could no longer see them; (2) work was set to 95% but a long turn took it to 99%+; the user wants a limit to mean "keep usage left", as general, configurable rules — not fixes for one setup.

## Rules
1. **Chats on every account can reach each other.** Claude Code finds peer chats (SendMessage/ListAgents) through `<config dir>/sessions/`; switcch gives each account its own config dir, so chats on different accounts were invisible to each other. `sessions/` becomes a shared item like `projects/` (plain `claude` has one such folder).
2. **Prepare zone.** Per account: `limit` (the line usage shouldn't cross; else the global `threshold`) and `prepare` (default 5; global setting, per-account override). From `limit − prepare`, the account's chats are marked to move and move at their next safe point (turn end, next message — the user's or another chat's — or `idleMove`). An account at/over its own prepare line doesn't take in chats from other accounts (no ping-pong). Hard-limit moves are unchanged (target under its limit).
3. **turnOverrun** (global; per-account override): how far past its limit a running turn may take the account. `0` (default): at the limit, a running turn is stopped and the conversation continues on the next account with a note to pick up where it left off; with nowhere to go the chat holds and the note waits as a held message. `N`: allowed to `limit + N`. `off`: turns always finish.
4. **idleMove** (minutes, default 2; `0` = only with the next message): a marked chat that's been idle that long — counted from the later of being marked and its last turn ending, never with background work running — reopens on its target quietly: `claude --resume <id>` with no message, no turn, no usage. Unsent text typed in that chat at that moment is lost (documented).
5. **Faster checks near a limit:** within 10 points of its line, an account's usage is checked every ~15 s (cache TTL and per-chat poll), instead of up to ~4 min.
6. **Status line:** a marked chat shows `work → personal · …`.
8. **Background work = background shells** (v0.1.10): only new child processes of Claude that are shells (Bash `run_in_background`, monitors) count as background work that blocks a move. Long-lived helpers Claude starts mid-turn — language servers (`gopls`), MCP servers — don't: in real use `gopls` kept three chats from returning home indefinitely.
7. **Cut needs the session:** the prompt hook now records the session id in the busy marker, so a chat started with `--continue` can still be reopened quietly mid-turn. Stopping a turn on an account without its own limit and with nowhere to go doesn't happen (there's no hold for it): that turn finishes.

Replaces `idleMigrateMinutes` (sent a notice as a prompt, starting a turn) with `idleMove` (quiet); the old key is read as `idleMove` for compatibility.
