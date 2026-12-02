# switcch: hot upgrade + no lost intercepted messages — design (approved 2026-12-01)

**Status:** shipped in v0.1.7. After review: the takeover never depends on re-resolving the launch (the state carries pool, settings, claude path and installed path; fresh ones are used when they resolve); if the chat can't be supervised the new switcch still waits on Claude and passes its exit status through; the candidate binary is pinned by a hard link in the signal dir so the one checked is the one exec'd; the compatibility check runs in the background (with a timeout and 3 tries, then one notification); no handoff once Claude has exited; the held/intercept lists are flock'd.

**Intent (user):** move every chat onto switcch once; from then on, switcch upgrades (and settings) reach running chats without closing them, so work continues while other chats run.

## Hot upgrade
- Each supervisor remembers the identity (inode) of the installed switcch (`Options.Exe`, the stable path the hooks use). Once per usage poll it checks whether that file was replaced (`go install`).
- **Compatibility:** before handing over, it runs `<new> __handoff-schema`; the new binary must support this supervisor's state schema. Otherwise: no handoff, one notification ("restart this chat to use the new switcch"), not re-asked for that binary.
- **Safe point only:** no turn running (no busy marker), no move in progress (between polls, `tick` returned nothing).
- **Handoff:** the supervisor writes its state (`handoff.json` in its signal dir: account, session, away/return, armed target, hold + reserve, wait-for-reset, model state, registry bookkeeping, carried message) and `exec`s the new binary with the same argv + `SWITCCH_ADOPT=<state>`. exec keeps the PID, so Claude stays its child and is never touched; the signal dir and its markers (armed/hold/label/held) carry over.
- **Adopt:** the new binary resolves the launch exactly as at launch (fresh config/registry), skips starting Claude, restores the state, and waits on the running Claude's pid. If exec fails, the old binary adopts in-process (nothing lost).
- One notification per new install: "switcch vX — N chats updated in place." (v0.1.9: sent once, when the count has stopped changing for 90 s, by whichever chat sees that first — v0.1.7/0.1.8 re-posted it per chat, one banner each.)
- Interrupt keys during the exec window: Ctrl-C stays caught until the exec and is ignored across it; the new process catches Ctrl-C/Ctrl-\\ as it initialises (Go doesn't keep an inherited ignore for SIGQUIT).
- `SWITCCH_ADOPT` is never passed on to Claude.

## No lost intercepted messages (#2)
- Messages typed while a chat is armed go to an ordered list (`intercepts`, JSONL) instead of a single overwritten signal; all are carried, in order.
- Old supervisors (v0.1.6 chats) only know the single signal, and hooks update instantly: supervisors advertise `caps: intercepts` in their signal dir; the hook uses the list only when advertised, else the old single signal.

**Non-goals:** upgrading Claude Code itself; adding new hook events without a reload (designed around: none added).
