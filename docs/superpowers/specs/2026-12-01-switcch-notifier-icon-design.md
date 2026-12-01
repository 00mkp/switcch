# switcch notifier icon — design (approved 2026-12-01)

**Status:** shipped in v0.1.4.

**Intent:** switcch's notifications should carry a recognisable switcch icon instead of the blank default. The user wants it in place before restarting chats on v0.1.3+.

**Look (user's choice, option B of four rendered options):** a rotary selector — an orange dial (gradient #FF9E38 → #F56B0D) with a dark pointer turned toward the right of two position marks (right mark orange, left mark dim white), on a dark rounded square (gradient #2B2B30 → #0F0F12, macOS icon grid: 824/1024 tile, corner radius 185, soft drop shadow, faint 8% white edge). Orange-on-dark like the user's other apps. Must read at notification size (32–64 px).

**Light/dark:** one icon; macOS auto-darkens it. Separate dark/tinted variants need Xcode-only tooling (asset catalogs / Icon Composer), which the user ruled out for their Mac apps (no full Xcode). Verified rendering on light and dark backgrounds.

**Approaches:**
1. **Chosen — draw at setup:** `switcch setup` already compiles the notifier's Swift; it also compiles an embedded icon-drawing Swift tool, renders an `.iconset` (16–1024, @1x/@2x), packs it with `iconutil -c icns` into `Contents/Resources/switcch.icns`, and sets `CFBundleIconFile`. No binary icon checked in (as in the user's mutewake).
2. Check in a pre-generated `.icns` — simpler setup, but a binary in the repo and manual regeneration.
3. Draw at runtime — doesn't work: notifications use the bundle icon.

**Behaviour:** icon failure never blocks the notifier: the app installs without an icon and setup says so. After install, setup re-registers the app with LaunchServices (`lsregister -f`) so Notification Center picks up the icon. README notes the user's known cache fix for a stale blank icon (`sudo rm -rf /Library/Caches/com.apple.iconservices.store; killall Dock`).

**Non-goals:** dark/tinted variants; a full Xcode build; changing notification content.

**Left to the builder:** exact drawing code (match the approved sketch), sizes list, how the tool is compiled/run (temp dir), test seams.

**Release:** v0.1.4; user runs `switcch setup` once.
