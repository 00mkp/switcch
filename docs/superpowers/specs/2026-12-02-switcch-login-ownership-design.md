# switcch: chats own their account's login — design (2026-12-02)

**Status:** shipped in v0.1.8.

**Problem (user report):** after moving all chats onto switcch, Claude Code kept asking to `/login`.

**Cause:** an account's login is shared by every chat on it (one profile per account) and refresh tokens rotate — each refresh retires the previous token for every holder. switcch spent those tokens behind the chats' backs:
1. The usage check refreshed an expired login (idle chats overnight; or forced after a 401) and saved the new one only in switcch's backup, so every chat on the account was left holding a retired token.
2. Every launch or move onto an account deleted the profile's login and wrote switcch's copy, outside Claude's refresh lock — a chat refreshing at that moment lost its new token to an older copy.

**Rule:** a login in an account's profile (its keychain entry, or a seeded `.credentials.json` not yet migrated) belongs to Claude, which refreshes it.
- **Chats on the account (running):** switcch never refreshes or replaces their login. If it has expired (chats idle), the usage check backs off (5 min) and keeps serving the last reading until a chat is used and Claude refreshes it. A window whose reset has passed no longer counts as full when choosing a failover target, so a reading from before a reset can't block one.
- **No chat on the account:** nobody holds the login, so the usage check may refresh it — under Claude's refresh lock — and writes the new login back into the profile (and switcch's backup), where the next chat reads it. This keeps return-home and failover targets informed about accounts nobody is on.
- **Launch / move:** a login already in the profile is left alone unless switcch's copy is strictly newer. A login is written only into a profile without a current one, under Claude's refresh lock (`.oauth_refresh.lock`, the same lock Claude Code takes first; verified against its binary), re-checked inside the lock.
- **Unreadable keychain** (locked, access denied): treated as a login in use — never overwritten, never refreshed.
- `switcch list` shows "usage not checked yet" for an account waiting on its chats (no longer suggests re-adding it, which would make the account share plain `claude`'s login).

**Trade-off (deliberate):** a profile login that is already dead (refresh token spent elsewhere) is no longer replaced automatically — detecting that would mean spending a token. It stays until you run `/login` in a chat on that account. Self-heal from the plain `claude` login now only applies to a profile with no login.
