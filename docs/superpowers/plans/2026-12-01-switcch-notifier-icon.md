# switcch Notifier Icon Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `switcch setup` gives the switcch notifier app the approved rotary-selector icon, so notifications show it.

**Architecture:** An icon-drawing Swift tool is embedded in the Go binary next to the notifier's Swift source. `notifier.Install` compiles and runs it into an `.iconset`, packs it with `iconutil`, places `switcch.icns` in the bundle and sets `CFBundleIconFile` — all before signing. Icon failure never blocks the notifier.

**Tech Stack:** Go 1.23, Swift/AppKit via `swiftc` (Command Line Tools), `iconutil`, `lsregister`.

**Spec:** `docs/superpowers/specs/2026-12-01-switcch-notifier-icon-design.md`

## Global Constraints

- Command Line Tools only (no Xcode, no asset catalogs); one icon (macOS auto-darkens).
- Look exactly as the approved sketch option B: dial gradient #FF9E38 → #F56B0D; pointer dark, turned to the right mark; right mark orange, left mark 35% white; tile gradient #2B2B30 → #0F0F12, 824/1024 tile, radius 185, shadow, 8% white edge.
- Iconset sizes: 16, 32, 128, 256, 512 at @1x and @2x (`icon_16x16.png` … `icon_512x512@2x.png`).
- Icon failure ⇒ app still installed, no `CFBundleIconFile`, setup reports it; never an error from `Install`.
- No binary icon checked in.

## Review Focus

- **Icon step fails (iconutil missing, render error):** notifier still installs and posts. → `TestInstallSurvivesIconFailure`.
- **Re-running setup:** replaces the old app incl. icon (no stale `Resources`). → covered by the existing staged-rename install; asserted in `TestInstallAddsIcon` (icon present after second install).
- **Signing after adding the icon:** codesign must run after `Resources/switcch.icns` exists (resources are sealed). → `TestInstallAddsIcon` checks order.
- **Stale cached icon in Notification Center:** setup re-registers the app; README documents the cache fix. → manual check (Task 2).
- **Small sizes legibility:** verified visually in Task 2 from the real `.icns`.

---

### Task 1: Build the icon into the notifier

**Files:** Create `internal/notifier/make-icon.swift` (embedded); Modify `internal/notifier/notifier.go`, `internal/notifier/notifier_test.go`, `cmd/switcch/main.go` (setup message), `README.md`.

**Interfaces:**
- Produces: `Install(version string) error` unchanged in signature; returns no error for icon problems. New package var `IconInstalled bool` set by the last `Install` (true when `switcch.icns` was added) so setup can report it.

- [ ] **Step 1: Failing tests**
  - `TestInstallAddsIcon`: stub `run` so `swiftc -o X` creates X, running the icon tool with `<out.iconset>` creates the dir with one png, and `iconutil -c icns <iconset> -o <file>` creates file. Assert: `Contents/Resources/switcch.icns` exists; Info.plist contains `<key>CFBundleIconFile</key><string>switcch</string>`; the codesign call comes after the iconutil call; an `lsregister -f <app>` call is made; `IconInstalled == true`; running `Install` twice still leaves the icon.
  - `TestInstallSurvivesIconFailure`: `iconutil` returns an error ⇒ `Install` returns nil, the executable is installed, no `CFBundleIconFile` in Info.plist, `IconInstalled == false`.
  - setup copy: `setupNotifierMessage` unchanged; add `iconNote(installed bool) string` in main.go — false ⇒ contains "without its icon"; test `TestIconNote`.
- [ ] **Step 2:** `go test ./internal/notifier/ ./cmd/switcch/` ⇒ FAIL.
- [ ] **Step 3: Implement.** `make-icon.swift` = the approved sketch's background + rotary glyph, writing the iconset sizes above; `Install`: after the notifier compiles, compile + run the tool, `iconutil -c icns`, copy to `Resources/switcch.icns`, write Info.plist with `CFBundleIconFile` only on success; then codesign; after the rename, `lsregister -f` (path `/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister`). README Uninstall/notes: the icon-cache fix line.
- [ ] **Step 4:** `go test ./... -count=1` ⇒ PASS.
- [ ] **Step 5:** commit `feat(notifier): rotary-selector icon, drawn at setup`.

### Task 2: Real check + release prep (executor, then user)

- [ ] Build the real app via a probe `Install` (as in v0.1.3); extract the icon (`sips -s format png …/switcch.icns --out …`) and view it: matches option B, legible at 32px.
- [ ] `switcch notify test` (from the branch build) ⇒ banner shows the icon (user confirms).
- [ ] Final review, then merge/tag/release `v0.1.4` only on the user's go-ahead.
