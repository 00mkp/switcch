# switcch: live settings + account in the status line — design (approved 2026-12-01)

**Status:** shipped in v0.1.5. After review: a slow status-line script is killed with everything it started (3 s); a status line that's already `switcch statusline`, or isn't a command object, is left alone.

**Intent:** the user runs 20+ switcch chats and doesn't want to restart them all to change a setting; and wants to see which account each chat is on, without editing Claude Code config by hand.

## 1. Live settings for running chats
- Running chats pick up changes to `~/.config/switcch/config.json` (every `switcch config` key) and to the account registry's fallback lists (`switcch fallback …`) within about a minute, on the chat's existing usage-poll cadence.
- Change detection: compare the two files' modification times (one `stat` each per poll); re-read only on change. Negligible cost.
- Launch overrides (`--threshold`, `--trigger`, `--mode`, `--pin`, `--fallback`) keep winning: the reload re-runs the same code launch uses (`effectiveConfig`, `resolvePool`) with the chat's original launch flags.
- Invalid/half-written file ⇒ keep the last good settings. Anything already in motion (an armed move) completes under the old settings. A fallback-list change while a chat is away from home leaves it where it is; only future moves use the new list. Home stays the launch account.
- Approaches: (1, chosen) check on each usage poll; (2) macOS file watchers — instant but a watcher per chat and fiddly with atomic saves; (3) `switcch config set` signals chats — misses direct file edits.

## 2. The account in Claude Code's status line (switcch-managed)
- `switcch setup` (and every launch, which already installs hooks) rewrites `statusLine.command` in `~/.claude/settings.json` from `X` to `'<switcch>' statusline --wrap '<X>'`. Same careful editor as the hooks (key order, nothing else touched). Re-running re-wraps a changed command; an already-wrapped one is left alone (or re-pointed at a new switcch binary).
- `switcch statusline --wrap '<X>'`: runs X exactly as Claude would (stdin passed through), and in a switcch chat prefixes its first line with the account: `work · ` or, when away from home, `personal (from work) · `. Outside switcch chats the output is X's, unchanged. X failing ⇒ the prefix alone.
- The supervisor writes the current label to a small file in the chat's signal dir on every launch/move.
- No status line configured ⇒ switcch adds nothing (no UI change for users without one); README shows how to add one.
- `switcch uninstall-hooks` restores the original command exactly.
- Approaches: (1, chosen) switcch wraps the configured status line automatically; (2) user adds a `switcch statusline` call to their own script — manual, per user.

**Non-goals:** live pickup of launch overrides; changing the status line's look beyond the prefix.
**Left to the builder:** exact quoting/unquoting, file names, test seams.
