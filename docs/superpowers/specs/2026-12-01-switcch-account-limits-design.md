# switcch: per-account limits and a usage reserve — design (approved 2026-12-01)

**Status:** shipped in v0.1.6. After review: the status line shows `(at limit)`; only accounts with their own limit hold; wait-for-reset never resumes into a reserve; a hold lifted with nothing held arms the chat (it moves at your next message) instead of starting a turn; in advisory mode a held chat isn't moved automatically; quitting while held prints the held messages.

**Intent (user):** work chats should leave work at 95%; personal has no fallback, so personal chats should *stop* at 90% to keep a reserve "in case I need it". Overflow from work must never eat that reserve either.

## Behaviour
- **One number per account:** `switcch limit <account> <1-100>` (`--clear` = use the global setting). Stored on the account (registry), shown by `switcch accounts`, picked up live by running chats. User's setup: work 95, personal 90.
- **An account's line** = its limit if set, else the global `threshold` (proactive) / 100 (reactive). Accounts with a limit are watched even when `trigger` is reactive.
- **Leaving:** a chat leaves an account at that account's line (as today, but per account).
- **Moving onto an account:** only while the target is under *its own* line — so work chats that fail over never push personal past 90%.
- **Holding (the reserve):** when a chat's account is at/over its line and no other account can take the chat, the chat holds: the running turn always finishes; the next message is **held** (not sent to Claude) with a note in the chat and one notification per account/window ("personal reached its 90% reserve — 3 chats on it are holding. Send `switcch use-reserve` in a chat to use the reserve.").
- **Held messages are kept**, not lost: switcch sends them, in order, when the hold lifts — on `switcch use-reserve` in that chat (that chat may then use the reserve until the account's next reset; others stay capped), or automatically when the account resets back under its line.
- **Status line** shows a holding chat as `personal (at limit) · …`.
- Return home, live settings, notifications (`notify` governs the reserve notice like a limit notice) unchanged otherwise.

## Approaches
1. **Chosen — per-account limit with hold-and-keep:** one number per account does both jobs (leave line for accounts with a fallback, reserve for pinned ones) and protects the fallback from overflow.
2. Separate settings for "leave at" and "reserve at" per account — more knobs, same outcome for the user's two-account setup.
3. Notify-only reserve — user chose a real stop (held messages).

**Non-goals:** a reserve that differs per chat; spending the reserve automatically.
**Left to the builder:** file names, signal kinds, exact copy beyond the above.
