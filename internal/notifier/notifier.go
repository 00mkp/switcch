// Package notifier posts switcch's notifications as a real macOS app,
// "switcch" (a tiny helper built from source by `switcch setup`), and falls
// back to osascript (shown as Script Editor) when the helper isn't installed
// or the notification center can't be used.
package notifier

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed switcch-notify.swift
var swiftSource []byte

//go:embed make-icon.swift
var iconSource []byte

const lsregister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

const (
	bundleID = "io.github.00mkp.switcch"
	exeName  = "switcch-notify"
	timeout  = 10 * time.Second
)

// Seams.
var (
	run = func(ctx context.Context, name string, args ...string) error {
		return exec.CommandContext(ctx, name, args...).Run()
	}
	lookPath = exec.LookPath
	output   = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).Output()
	}
)

// Status asks the installed helper what macOS allows: "authorized", "denied",
// "notDetermined", "provisional" or "ephemeral".
func Status() (string, error) {
	if _, err := os.Stat(exePath()); err != nil {
		return "", errors.New("the switcch notifier isn't installed (run switcch setup)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	b, err := output(ctx, exePath(), "--status")
	return strings.TrimSpace(string(b)), err
}

// iconTimeout bounds the icon step on its own, so a stall can only cost the icon.
var iconTimeout = 90 * time.Second

// IconInstalled reports whether the last Install added the app icon.
var IconInstalled bool

// AppPath is where the helper app lives.
func AppPath() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "switcch", "switcch-notify.app")
}

func exePath() string { return filepath.Join(AppPath(), "Contents", "MacOS", exeName) }

// Install builds the helper app from the embedded Swift source (needs the Xcode
// Command Line Tools), signs it ad hoc, installs it, and asks macOS for
// permission to post notifications.
func Install(version string) error {
	if _, err := lookPath("swiftc"); err != nil {
		return errors.New("swiftc not found — install the Xcode Command Line Tools (xcode-select --install) to get switcch's own notifications")
	}
	tmp, err := os.MkdirTemp("", "switcch-notify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "switcch-notify.swift")
	if err := os.WriteFile(src, swiftSource, 0o600); err != nil {
		return err
	}

	final := AppPath()
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return err
	}
	stage := final + ".new"
	_ = os.RemoveAll(stage)
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := os.MkdirAll(filepath.Join(stage, "Contents", "MacOS"), 0o755); err != nil {
		return err
	}
	arch := "arm64"
	if runtime.GOARCH == "amd64" {
		arch = "x86_64"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	exe := filepath.Join(stage, "Contents", "MacOS", exeName)
	if err := run(ctx, "swiftc", "-O", "-target", arch+"-apple-macos13.0", "-o", exe, src); err != nil {
		return fmt.Errorf("building the notifier failed: %w", err)
	}
	// The icon is a nice-to-have: any trouble drawing it leaves the notifier
	// working, just without an icon.
	ictx, icancel := context.WithTimeout(ctx, iconTimeout)
	IconInstalled = buildIcon(ictx, tmp, stage, arch) == nil
	icancel()
	if err := os.WriteFile(filepath.Join(stage, "Contents", "Info.plist"), []byte(infoPlist(version, IconInstalled)), 0o644); err != nil {
		return err
	}
	if err := run(ctx, "codesign", "--force", "--sign", "-", "--identifier", bundleID, stage); err != nil {
		return fmt.Errorf("signing the notifier failed: %w", err)
	}
	_, statErr := os.Stat(final)
	upgrading := statErr == nil
	_ = os.RemoveAll(final)
	if err := os.Rename(stage, final); err != nil {
		return err
	}
	ok = true
	// Tell LaunchServices about the (new) app so Notification Center shows its
	// current icon rather than a cached one.
	_ = run(ctx, lsregister, "-f", final)
	// Notification Center caches an app's icon from its first banner, so an
	// upgrade (e.g. from a version without an icon) keeps showing the old one
	// until it restarts. macOS relaunches it at once; only banners on screen
	// right now are cleared.
	// Only on upgrades: a first install has nothing cached, and macOS is about
	// to show the permission prompt.
	if IconInstalled && upgrading {
		_ = run(ctx, "killall", "NotificationCenter")
	}
	// Ask now, so the permission prompt appears at setup, not mid-chat. macOS
	// only asks when the helper is launched as an app (via LaunchServices).
	_ = run(ctx, "open", "-W", "-g", "-n", final, "--args", "--authorize")
	return nil
}

// buildIcon compiles and runs the icon tool and packs its .iconset into
// <stage>/Contents/Resources/switcch.icns.
func buildIcon(ctx context.Context, tmp, stage, arch string) error {
	src := filepath.Join(tmp, "make-icon.swift")
	if err := os.WriteFile(src, iconSource, 0o600); err != nil {
		return err
	}
	tool := filepath.Join(tmp, "make-icon")
	if err := run(ctx, "swiftc", "-O", "-target", arch+"-apple-macos13.0", "-o", tool, src); err != nil {
		return err
	}
	set := filepath.Join(tmp, "switcch.iconset")
	if err := run(ctx, tool, set); err != nil {
		return err
	}
	res := filepath.Join(stage, "Contents", "Resources")
	if err := os.MkdirAll(res, 0o755); err != nil {
		return err
	}
	return run(ctx, "iconutil", "-c", "icns", set, "-o", filepath.Join(res, "switcch.icns"))
}

func infoPlist(version string, icon bool) string {
	iconKey := ""
	if icon {
		iconKey = "\n\t<key>CFBundleIconFile</key><string>switcch</string>"
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key><string>switcch</string>
	<key>CFBundleDisplayName</key><string>switcch</string>
	<key>CFBundleIdentifier</key><string>` + bundleID + `</string>
	<key>CFBundleExecutable</key><string>` + exeName + `</string>
	<key>CFBundlePackageType</key><string>APPL</string>
	<key>CFBundleInfoDictionaryVersion</key><string>6.0</string>
	<key>CFBundleShortVersionString</key><string>` + version + `</string>
	<key>CFBundleVersion</key><string>1</string>
	<key>LSMinimumSystemVersion</key><string>13.0</string>
	<key>LSUIElement</key><true/>` + iconKey + `
</dict>
</plist>
`
}

// Post sends a notification without blocking the caller.
func Post(title, body, id, thread string) {
	go PostSync(title, body, id, thread)
}

// PostSync sends a notification and waits (up to 10s) for it to be handed over.
func PostSync(title, body, id, thread string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if _, err := os.Stat(exePath()); err == nil {
		args := []string{"--title", title, "--body", body}
		if id != "" {
			args = append(args, "--id", id)
		}
		if thread != "" {
			args = append(args, "--thread", thread)
		}
		err := run(ctx, exePath(), args...)
		var ec interface{ ExitCode() int }
		if err == nil || !(errors.As(err, &ec) && ec.ExitCode() == 3) {
			return // posted, or notifications are off for switcch (respected)
		}
	}
	q := func(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
	_ = run(ctx, "osascript", "-e", "display notification "+q(body)+" with title "+q(title))
}
