# Changelog

What each release added, newest first. Full notes on the [releases page](https://github.com/00mkp/switcch/releases).

## v0.1.20 — saving a memory no longer stops the chat
- **No more "… (outside working directory) via a symlink" prompt when Claude saves a memory.** A switcch profile's `projects` folder is a link to the shared `~/.claude/projects` (that's how a conversation resumes on another account), and Claude Code asks before writing through a link that leads outside its folders — so every memory write stopped an unattended chat. switcch now starts Claude with `autoMemoryDirectory` set to the same folder without the link (the repository's top folder names it, as Claude does), merged into the chat's own `--settings` — Claude keeps only the last `--settings`, so adding a second one would drop yours. A chat or settings file that already sets `autoMemoryDirectory` is left alone; `realMemoryDir false` turns it off. Running chats pick it up at their next restart (a move).

## v0.1.19 — chats with background commands aren't stuck
- **Claude's `shell` status (turn over, background commands still running) no longer counts as a running turn.** A chat that kept monitors or other background commands going sat in `shell` for hours: switcch treated that as busy, so it never handed the chat to a newly installed switcch (stuck on an old version) and never made idle-time moves — e.g. the return home after a reset. Now `shell` is quiet: hot upgrades happen, and moves go ahead (the background commands keep running across them, as since v0.1.15). With `keepBackgroundWork false` such a chat still waits.

## v0.1.18 — switcch list shows where each chat stands
- **A `↳` line under a chat that isn't simply on its home account:** away since when, and whether it goes back on its own — at the reset it's waiting for, once a fresh reading shows room, or not at all (moved by hand; no record of leaving; returnHome off) — plus going back now, waiting for a reset, or held at a limit. A chat that should have gone home but hasn't is visible, with the reason.

## v0.1.17 — early resets bring chats back
- **A limit reset before its scheduled time is noticed.** A mid-week reset (like a gifted limit reset) zeroes an account's usage but keeps its reset time, so chats that had left it stayed away — and chats waiting for it kept waiting — until the old scheduled reset. Now a fresh reading taken after a chat left, 20+ points under the usage when it left and under the account's line, counts as a reset: chats return home (or resume from a wait) right away. A hard limit or model cap on that account within the last 30 minutes still blocks it, so a lagging reading can't bounce a chat back onto a full account.

## v0.1.16 — use-reserve works ahead of time
- **`switcch use-reserve` before the chat is held now counts.** Sent before a chat's first message (or before switcch had applied the hold), it used to say "This chat isn't being held — … is under its limit" and do nothing, and the next message was held anyway. Now it always gives the chat the reserve until the account resets, held or not, and says so. If usage can't be read at that moment, the reserve lasts until the reset switcch reads next.

## v0.1.15 — background work survives a move
- **A move no longer waits on, or loses, background work.** Claude doesn't stop its background commands when switcch restarts it, and their output keeps going to the same file — but the resumed Claude would report them as stopped and never hear that they finished. switcch now follows them across the restart: a background command is recognised exactly (a shell whose output goes to one of Claude's task files — hooks and the status line never count), the resumed Claude is told what's still running and where its output is (a new `SessionStart` hook), and when a command finishes the chat is told — with your next message, or by a restart if the chat has sat idle past `idleMove` (never while it's held, waiting for a reset or about to move). Notes name the task and its file; command output is never pasted in. `keepBackgroundWork false` restores the old caution.

## v0.1.14 — new chats on a full account
- **A new chat started on an account past its line moves cleanly.** Such a chat is marked to move at once, so its first message is caught before it reaches Claude — no conversation has been saved yet. The move tried to resume that never-saved conversation ("No conversation found with session ID …") and Claude exited. Now it starts the conversation on the new account with your first message, and the chat follows the usual cycle from there (back to its home account after the reset).

## v0.1.13 — a second guard against the account screen
- **Moves keep working even if Claude Code drops the setting v0.1.12 relies on.** When switcch starts a conversation on an account, it now also records that account as the conversation's owner in the transcript — what Claude's own "Copy" writes, minus the branch — so Claude's account check has nothing to object to. Verified with the setting off: a conversation owned by one account stopped at the screen; stamped to the account opening it, it simply continued. Only the owner records change; every other byte of the transcript stays as it was. `switcch config set stampOwner false` turns it off.

## v0.1.12 — works with Claude Code 2.1.339+
- **Moves work again with Claude Code 2.1.339 and later.** That version stops a conversation reopened under another account at "This session belongs to another account" — which is every switcch move — and its "Copy" choice branches the conversation. switcch now starts Claude with that check off (`CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG=1`), so a moved chat carries on as the same conversation, id and history intact.
- A chat whose Claude is waiting on a dialog (a permission prompt, that screen) can now switch to a newly installed switcch; before, it waited until the dialog was answered.

## v0.1.11 — chats by name
- `switcch list` names each chat — the name you gave it, one Claude made up (marked `(auto)`), or `chat` + the start of its conversation id — sorted, with its switcch pid and folder. `switcch status --json` adds `name` and `nameAuto` to each session (schema 1, additive).

## v0.1.10 — language servers don't block moves
- A chat whose Claude had started a language server (`gopls`, `pyright`, …) or another long-lived helper was treated as having background work forever, so it never moved automatically — at a turn end or idle — only with your next message. Only background commands (which Claude runs in a shell) now keep a chat from moving; helpers are restarted by Claude after a move.

## v0.1.9 — limits that hold
- **A limit is held, not just suggested.** From `limit − prepare` (default 5 points), an account's chats start moving at their next safe moment, and the account takes in no new chats. At the limit, a running turn is stopped and continues on an account with room (or holds) — `turnOverrun` (default `0`; `2` lets it run 2 points past; `off` lets turns finish). Both are global settings with per-account overrides: `switcch limit work 95 --prepare 5 --overrun 2`.
- **Idle chats move on their own.** A chat waiting to move that has been idle `idleMove` minutes (default 2) reopens on its new account quietly — no message, no turn. Its status line shows `work → personal` while it waits. Replaces `idleMigrateMinutes`.
- **Chats on different accounts can message each other.** Claude's `sessions` folder is shared across accounts, so an orchestrator chat keeps reaching its team after some of it moves.
- **Faster checks near a limit:** every ~15 seconds instead of every few minutes.
- **`switcch list` shows when limits reset** ("resets in 2h 29m (2:30 PM)"), and says when a plan has no 5-hour limit instead of showing 0%.
- **One notification per event.** Moves, returns and hot upgrades post one notification, not one banner per chat. After a hot upgrade switcch shows its usual path in `ps`.

## v0.1.8 — no more surprise `/login`s
- **switcch no longer logs your chats out.** Each account's login is shared by its chats and every token refresh retires the previous one. switcch's usage check used to refresh an expired login (chats idle overnight) and keep the new one to itself, and launching or moving a chat replaced the account's login under the others — either left every chat on the account asking for `/login`. Now the login belongs to the chats: switcch never refreshes or replaces a login a running chat holds (while they sit idle, usage keeps showing the last reading until a chat is used), refreshes the login of an account with no chat on it only under Claude's own refresh lock (writing the new one back where the next chat finds it), and never overwrites a login it can't read.

## v0.1.7 — upgrades without restarting chats
- **Hot upgrade.** After `go install …@latest && switcch setup`, every running switcch chat switches to the new switcch within about a minute, at a quiet moment (no turn running). Claude keeps running and the conversation is untouched; the account, return-home, hold and held messages, reserve and wait-for-reset state all carry over. A new switcch that can't take a chat over leaves it running on the old one (one notification: restart it to update); if a takeover can't complete, Claude is still seen through to the end, never stranded. Works from v0.1.7 on: chats started on older versions need one restart.
- **No lost messages while a chat moves.** Several messages typed while a chat is about to move are all carried, in order (before, the last replaced the others).

## v0.1.6 — per-account limits and a reserve
- `switcch limit <account> <1-100>|--clear`: chats leave an account at its own limit, and switcch never moves a chat onto an account past its limit.
- **The reserve:** a chat on an account at its limit with nowhere to go holds — the running turn finishes, new messages are held (kept, in order) and sent when the account resets or another account has room. `switcch use-reserve`, typed in a chat, lets that chat use the reserve until the reset.
- `switcch move` / `use-reserve` typed in a shell explain they belong in the chat.

## v0.1.5 — live settings, account in the status line
- Running chats pick up `switcch config` and `switcch fallback` changes within about a minute.
- `switcch setup` wraps your Claude Code status line so switcch chats show their account (`work · …`, `personal (from work) · …`).

## v0.1.4 — notification icon
- An orange rotary-selector icon for switcch's notifications, drawn at setup.

## v0.1.3 — return home, `switcch move`, real notifications
- Chats return to their home account after its limit resets (`returnHome`, `returnAfterManualMove`).
- `switcch move [account]`, typed in a chat, moves it now.
- One notification per account and event; a real "switcch" notifier app (`notify all|limits|off`, `switcch notify test`).

## v0.1.2 — everything carries into every account
- Task lists, agent teams and `/rewind` checkpoints are shared, so a moved chat keeps them; Claude Code preferences from `~/.claude.json` carry over.

## v0.1.1 — the same MCP setup everywhere
- MCP servers, per-folder MCP choices and folder trust are copied into every account; `settings.local.json` is shared; `switcch mcp` compares accounts.

## v0.1.0 — first release
- Per-chat accounts sharing one `~/.claude`; same-conversation failover (`switcch fallback`); model-cap fallback; opt-in wait-for-reset; `switcch list`, `status --json`, `eventCommand`.
