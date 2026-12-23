# switcch

Use several Claude subscriptions from Claude Code as if they were one. When the account a chat is on runs low, switcch moves that chat to your next account **and keeps the same conversation** — no logging out, no copying context, no second setup.

- **One setup.** Every account uses your one real `~/.claude`: same settings, skills, `CLAUDE.md`, memories, plugins and chat history.
- **Many chats at once.** Each chat runs under the account you chose when you started it, side by side with chats on other accounts.
- **Failover you configure once.** `switcch fallback work personal` means chats you start on `work` continue on `personal` when `work` runs out. An account with no fallback is pinned: its chats never move.
- **Nothing moves mid-thought.** Chats switch at the end of a turn or on your next message, never in the middle of one.

macOS only for now.

## Install

Requires Go 1.23 or newer, and Claude Code (`claude` on your `PATH`).

```sh
go install github.com/00mkp/switcch/cmd/switcch@latest
```

Or build from a clone:

```sh
git clone https://github.com/00mkp/switcch.git
cd switcch
go build -o ~/.local/bin/switcch ./cmd/switcch
```

Make sure the install directory (`$(go env GOPATH)/bin`, or `~/.local/bin`) is on your `PATH`.

### Upgrading

```sh
go install github.com/00mkp/switcch/cmd/switcch@latest
switcch setup
```

Keep working: every running switcch chat switches to the new version by itself within about a minute, at a quiet moment (between turns). Claude keeps running and the conversation isn't touched; nothing to restart. (This works for chats started on v0.1.7 or later; older chats need one restart.) Settings changes reach running chats on their own too. See [CHANGELOG.md](CHANGELOG.md) for what changed.

## Quick start

Register each account once. switcch captures whichever account plain `claude` is logged in to:

```sh
claude            # /login as your first account, then exit
switcch add --alias personal
claude            # /login as your second account, then exit
switcch add --alias work
```

Say where chats go when an account runs out, and install the hooks that let switcch see limits:

```sh
switcch fallback work personal
switcch setup
```

Start chats:

```sh
switcch work                  # a chat on work; moves to personal if work runs out
switcch personal              # a chat on personal; pinned, never moves
switcch work -- --resume      # pick an existing chat (from any account) and continue it on work
switcch list                  # every account's usage and when it resets, with its live chats (by name) underneath; a chat away from its home account shows why and when it goes back (↳ line)
```

Anything after `--` goes to `claude` unchanged.

## What every account shares

- **Linked, so a change anywhere shows up everywhere at once:** `settings.json`, `settings.local.json`, `CLAUDE.md`, `keybindings.json`, `skills/`, `commands/`, `agents/`, `rules/`, `plugins/`, all chat history and project memory, and each chat's task list, agent team and `/rewind` checkpoints (so a moved chat keeps them).
- **Copied on every launch:** MCP servers you add with `claude mcp add` (they live in `~/.claude.json`), each folder's MCP on/off choices, which folders you have trusted, and your Claude Code preferences (e.g. Claude in Chrome on by default, auto-updates, editor mode, dismissed tips). Change these with plain `claude`; switcch chats pick the change up the next time they start.
- **Kept per account on purpose:** each account's identity and subscription state, its organization's managed settings, and its usage stats.
- **Not shareable:** claude.ai connectors (Gmail, Slack, Notion, …) belong to the Claude account itself. Connect the ones you need on each account at claude.ai or in the Claude app (Settings → Connectors). A connector on another account signs in to its own service account, so for example the work account's Gmail is whichever Google account you connect there.
- **One login per account:** MCP servers that need a login (`/mcp`) keep it per Claude account, so log in once on each.

`switcch mcp` shows, for the folder you run it in, every MCP server and connector your normal `claude` sees next to what each account sees, and lists what each account is missing:

```sh
cd ~/code/project && switcch mcp
```

## How failover works

- **Before the limit (default).** switcch checks the active account's usage about once a minute (readings are shared between chats, so one can be a few minutes old). Past 90% of its 5-hour or 7-day window, the chat is marked to move: a running turn finishes first, then the chat continues on the fallback account. An idle chat moves when you send your next message, and that message goes to the new account word for word.
- **At the limit.** If an account hits its limit anyway, the chat moves at once. Other chats on that account move on their next message.
- **Same conversation.** switcch restarts Claude with `--resume` on the new account, with a short note as the first message, e.g. `[switcch] work hit its usage limit — continuing on personal.` (Claude Code 2.1.339+ would stop a conversation reopened under another account at an account screen; switcch starts Claude with that check off, so the conversation simply continues.)
- **Model caps.** If only one model is capped (say Opus), the chat first continues on Sonnet on the same account, and only switches accounts if that is capped too.
- **Nowhere to go.** If every account a chat may use is out, it behaves like plain Claude Code. Turn on `waitForReset` to have switcch continue the chat by itself when the first account resets.
- **Background work keeps running.** A background command from the chat (one Claude runs in a shell, like a dev server or a long build) isn't stopped by a move: it keeps running, writing to the same output file. Claude on its own would think it had stopped, so switcch tells the resumed Claude which commands are still running and where their output is. When one finishes, switcch tells the chat — with your next message, or, if the chat sits idle longer than `idleMove`, by restarting it with a short note (never while it's held at a limit, waiting for a reset, or about to move). The note names the task and its output file for Claude to read; command output itself is never pasted in. `switcch config set keepBackgroundWork false` brings back the old caution: a chat with background work waits until it's done or you send a message. Helpers Claude keeps for the whole chat — language servers like `gopls`, tool (MCP) servers — are restarted by Claude after a move.
- **Back home after the reset.** A chat that moved off its home account (the one you started it on) goes back once the limit it left for has reset: the reset time has passed, a fresh reading shows home under your threshold, and home hasn't refused another chat since. It moves at a safe point — a turn end or your next message — with a note like `[switcch] work's 5-hour limit reset — back on work.` This happens even in advisory mode, since going home only saves the fallback. A chat you moved yourself while home still had room stays where you put it (`switcch config set returnAfterManualMove true` brings those back too); `returnHome off` turns it off.
- **Early resets count too.** If an account's limit is reset before its scheduled time (a limit reset Anthropic grants, say), its usage drops while the reset time stays the same. switcch reads that drop as a reset: chats that left the account come back, and chats waiting for it (`waitForReset`) resume, without waiting for the scheduled time. Usage never falls within a window, so a reading well under where it was (20 points or more, and under the account's line) can only mean a reset.
- **You hear about it once.** switcch's notifications come from its own small notifier app (built by `switcch setup`; allow "switcch" when macOS asks, or in System Settings → Notifications). Each event is announced once per account, however many chats notice it: "work is at 91% — 6 chats on it…", "work hit its usage limit…", "work is full — its chats are continuing on personal.", "work's 5-hour limit reset — its chats are moving back to work.", and after an upgrade "switcch v0.1.9 — 29 chats updated in place" (sent once the chats have switched). Moves you make yourself aren't announced. Its icon is drawn by `switcch setup` and setup restarts Notification Center so banners pick it up (if one still shows a blank icon, clear macOS's icon cache: `sudo rm -rf /Library/Caches/com.apple.iconservices.store; killall Dock NotificationCenter`). `switcch notify test` sends a sample; `switcch config set notify limits` drops the early heads-up, `off` silences them.
- **Move a chat yourself.** Send `switcch move` as your message (or `switcch move personal` to pick the account). The chat continues on its next account in the same conversation; the command itself never reaches Claude. It only moves within the chat's own accounts, so a pinned chat stays put.
- **Prefer to decide yourself?** `switcch config set mode advisory`: switcch never moves a chat off its home account on its own. You get a notification at the threshold and another when the limit is actually hit, each telling you to send `switcch move` in a chat to continue it on the fallback. Chats still come home automatically after the reset.

One-off overrides when starting a chat: `--pin` (never move), `--fallback a,b` (use these instead), `--trigger`, `--threshold`, `--mode`.

## Per-account limits and a reserve

Give an account its own line with `switcch limit <account> <1-100>` (`--clear` goes back to the global rules):

```sh
switcch limit work 95       # keep work under 95%
switcch limit personal 90   # keep the last 10% of personal in reserve
```

A limit is held, not just suggested:

- **Chats start moving before it.** From `limit − prepare` (default 5 points: 90% for a 95% limit), an account's chats move at their next safe moment — when their turn ends, with your next message, or after `idleMove` minutes idle. (A turn counts as running by Claude's own account — including one started by another chat's message, and not after you stop one with Esc.) An account in that zone takes in no chats from other accounts, so nothing lands where it would have to move again. (A hard limit still moves a chat onto any account under its limit.)
- **A running turn stops at the limit.** With `turnOverrun 0` (default), a turn that takes the account to its limit is stopped and the same conversation continues on an account with room, told to continue where it left off; with nowhere to go the chat holds (below). `turnOverrun 2` lets a turn run 2 points past (97% for 95) first; `off` lets turns always finish. A command that was running when a turn is stopped may run again after the move.
- **Idle chats don't wait for you.** A chat marked to move that has sat idle `idleMove` minutes (default 2; counted from the later of being marked and its last turn ending; with `keepBackgroundWork false`, never while background work runs) reopens on its new account quietly: same conversation, no message, no turn, no usage. If you were halfway through typing in that chat at that moment, the unsent text is lost. `idleMove 0`: only with the next message. A marked chat's status line shows where it's going: `work → personal · …`.
- **Nowhere to go?** A chat on an account at its limit (a pinned chat, or one whose other accounts are full too) **holds**: new messages are held rather than sent, with a note in the chat, one notification, and `(at limit)` in the status line. Held messages are kept, and sent in order when the account resets or another account in the chat's list has room (in advisory mode, `switcch move` it yourself). If you quit while messages are held, switcch prints them so nothing is lost.
- **Need it anyway?** Send `switcch use-reserve` as your message in that chat. That one chat may use the reserve until the account resets, and its held messages are sent now; other chats stay held. It works ahead of time too: sent before the chat is held (say, before your first message in a chat you know is past the limit), the chat just never holds.

`prepare` and `turnOverrun` are global settings (`switcch config set`), and each account can override them: `switcch limit work 95 --prepare 5 --overrun 2`. Accounts without their own limit use `threshold` as their line when `trigger` is `proactive`. Near a line, switcch checks usage every ~15 seconds instead of every few minutes.

`switcch accounts` shows each account's limit. Running chats pick up changes within about a minute.

## The account in your status line

If you have a Claude Code status line, `switcch setup` wraps it so switcch chats show their account in front: `work · …`, or `personal (from work) · …` for a chat that moved off its home account. Your status-line script itself is untouched and runs exactly as before; outside switcch chats its output is unchanged. `switcch uninstall-hooks` puts the original setting back. (No status line configured? switcch doesn't add one — set `statusLine` in `~/.claude/settings.json` to `{"type": "command", "command": "switcch statusline"}` to show just the account.)

## Configuration

`switcch config show` prints the current values; `switcch config set <key> <value>` changes one. Running chats pick up changes (and `switcch fallback` changes) within about a minute — no restart needed. Options a chat was started with (`--threshold`, `--pin`, `--fallback`, …) keep winning for that chat.

| Key | Default | Meaning |
|---|---|---|
| `trigger` | `proactive` | `proactive`: move chats before the limit, at `threshold`. `reactive`: only when a limit is actually hit. |
| `threshold` | `90` | Percent (1–100) of the 5-hour or 7-day window, whichever is higher. |
| `mode` | `auto` | `auto` moves chats; `advisory` only shows a macOS notification. |
| `prepare` | `5` | Points before an account's line where its chats start moving (and it stops taking in others). `0`: none. |
| `turnOverrun` | `0` | Points past its line a running turn may take an account before it's stopped and continued elsewhere (or held); `off`: turns always finish. |
| `keepBackgroundWork` | `true` | Move chats even while they have background commands running: the commands keep running, the resumed Claude is told about them, and the chat hears when each finishes. `false`: wait until the work ends (or your next message). |
| `stampOwner` | `true` | When a chat moves, record the account it moves to as its conversation's owner, so Claude Code 2.1.339+ doesn't stop it at "This session belongs to another account" — a safety net alongside the setting switcch turns that screen off with. `false`: leave transcripts alone. |
| `realMemoryDir` | `true` | Start Claude with its automatic memory pointed at the real folder behind the profile's `projects` link (`autoMemoryDirectory`, merged into the chat's own `--settings`). Without it, Claude asks before every memory write ("This will modify … (outside working directory) via a symlink"), which stops unattended chats. Same folder either way; a chat or settings file that sets `autoMemoryDirectory` itself is left alone. `false`: leave it to Claude. |
| `idleMove` | `2` | Minutes a chat marked to move may sit idle before it reopens on its new account quietly (no message, no turn). `0`: only with the next message. |
| `modelFallback` | `sonnet` | Models to try on the same account when one model is capped. `""` turns it off. |
| `waitForReset` | `false` | When every account is out, wait for the first reset and continue the chat. |
| `notify` | `all` | `all`: heads-up at the threshold, limits and moves; `limits`: no heads-up; `off`: no notifications. Each is sent once per account and event. |
| `returnHome` | `auto` | `auto`: chats go back to their home account once its limit resets (also in advisory mode); `off`: they stay. |
| `returnAfterManualMove` | `false` | `true`: also bring back chats you moved yourself while home still had room. |
| `eventCommand` | off | A command run when a chat hits a limit or runs out of accounts (see below). |
| `notice` | `[switcch] {from} hit its usage limit — continuing on {to}.` | First message after a move. |
| `modelNotice` | `[switcch] {account} hit its {from} limit — continuing with {to}.` | First message after a model fallback. |
| `resumeMessage` | `[switcch] The usage limit has reset — continue where you left off.` | Sent when a waiting chat resumes. |

Config lives in `~/.config/switcch/config.json`.

## For other tools

`switcch status --json` describes every account and its live chats:

```json
{
  "schema": 1,
  "accounts": [
    {
      "slot": 1, "email": "you@work.com", "alias": "work", "limited": false,
      "fiveHour": {"utilization": 42, "resetsAt": "2026-11-18T19:00:00Z"},
      "sevenDay": {"utilization": 63, "resetsAt": "2026-11-21T08:00:00Z"},
      "models": [{"model": "Opus", "percent": 80, "active": true}],
      "sessions": [
        {"pid": 4242, "cwd": "/Users/you/code", "started": "2026-11-18T15:02:11Z",
         "sessionId": "6f1c…", "pool": [1, 2]}
      ]
    }
  ]
}
```

`limited` is true when a chat on that account hit a hard limit in the last 30 minutes. `models` lists per-model caps (`[]` when there are none). `pool` lists the chat's accounts (by slot) in failover order. `accounts`, `models`, `sessions` and `pool` are always lists, never `null`.

Some fields can be missing: `alias` when the account has none; `fiveHour` and `sevenDay` when usage couldn't be read, in which case `usageError` says why; a window's `resetsAt` when no reset time is known; and a session's `sessionId` until Claude has reported it (after the first message).

With `eventCommand` set, switcch runs it through `sh -c` and writes one line of JSON to its standard input:

```json
{"session_id": "6f1c…", "account": "you@work.com", "reason": "limit_hit", "timestamp": "2026-11-18T15:40:00Z"}
```

`reason` is `limit_hit` (the chat's account hit a limit) or `pool_exhausted` (no account the chat may use can take it). The command's output is discarded, and it is stopped after 10 seconds. For example: `switcch config set eventCommand 'cat >> ~/switcch-events.jsonl'`.

## Uninstall

```sh
switcch uninstall-hooks         # removes exactly the hooks switcch added
switcch remove work             # repeat for each account: deletes switcch's copy of its login and its profile folder
rm -rf ~/.config/switcch ~/.local/share/switcch
rm "$(command -v switcch)"
```

A few keychain items remain: `switcch-master-key`, and one `Claude Code-credentials-…` item per account profile. Delete them in Keychain Access if you like.

## License

MIT — see [LICENSE](LICENSE).
