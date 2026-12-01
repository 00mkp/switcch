package notifier

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type call struct {
	name string
	args []string
}

type recorder struct {
	mu       sync.Mutex
	calls    []call
	iconFail bool
}

func (r *recorder) index(n string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, c := range r.calls {
		if filepath.Base(c.name) == n {
			return i
		}
	}
	return -1
}

func (r *recorder) run(ctx context.Context, name string, args ...string) error {
	r.mu.Lock()
	r.calls = append(r.calls, call{name, args})
	r.mu.Unlock()
	switch filepath.Base(name) {
	case "swiftc", "iconutil": // pretend to build: create the -o target
		if filepath.Base(name) == "iconutil" && r.iconFail {
			return errors.New("iconutil failed")
		}
		for i, a := range args {
			if a == "-o" && i+1 < len(args) {
				_ = os.WriteFile(args[i+1], []byte("bin"), 0o755)
			}
		}
	case "make-icon": // the icon tool renders an .iconset dir
		if len(args) == 1 {
			_ = os.MkdirAll(args[0], 0o755)
			_ = os.WriteFile(filepath.Join(args[0], "icon_16x16.png"), []byte("png"), 0o644)
		}
	}
	return nil
}

func (r *recorder) named(n string) []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []call
	for _, c := range r.calls {
		if filepath.Base(c.name) == n {
			out = append(out, c)
		}
	}
	return out
}

func seams(t *testing.T, r *recorder, haveSwiftc bool) {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	o1, o2 := run, lookPath
	t.Cleanup(func() { run, lookPath = o1, o2 })
	run = r.run
	lookPath = func(n string) (string, error) {
		if n == "swiftc" && !haveSwiftc {
			return "", exec.ErrNotFound
		}
		return "/usr/bin/" + n, nil
	}
}

func TestInstallBuildsBundle(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	if err := Install("v0.1.3"); err != nil {
		t.Fatal(err)
	}
	plist, err := os.ReadFile(filepath.Join(AppPath(), "Contents", "Info.plist"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<key>CFBundleDisplayName</key><string>switcch</string>",
		"<key>CFBundleName</key><string>switcch</string>",
		"<key>CFBundleIdentifier</key><string>io.github.00mkp.switcch</string>",
		"<key>CFBundleExecutable</key><string>switcch-notify</string>",
		"<key>CFBundlePackageType</key><string>APPL</string>",
		"<key>LSUIElement</key><true/>",
		"<key>CFBundleShortVersionString</key><string>v0.1.3</string>",
	} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("Info.plist missing %s", want)
		}
	}
	exe := filepath.Join(AppPath(), "Contents", "MacOS", "switcch-notify")
	if _, err := os.Stat(exe); err != nil {
		t.Fatal("executable not installed")
	}
	if cs := r.named("codesign"); len(cs) != 1 || !strings.Contains(strings.Join(cs[0].args, " "), "--sign -") {
		t.Fatalf("ad-hoc codesign expected, got %+v", cs)
	}
	// macOS only asks for permission when the helper is launched as an app.
	o := r.named("open")
	if len(o) != 1 || strings.Join(o[0].args, " ") != "-W -g -n "+AppPath()+" --args --authorize" {
		t.Fatalf("setup must ask for permission once, via LaunchServices: %+v", o)
	}
}

func TestInstallWithoutSwiftc(t *testing.T) {
	r := &recorder{}
	seams(t, r, false)
	err := Install("v0.1.3")
	if err == nil || !strings.Contains(err.Error(), "Command Line Tools") {
		t.Fatalf("want an error pointing at the Command Line Tools, got %v", err)
	}
	if _, err := os.Stat(AppPath()); err == nil {
		t.Fatal("no partial app may be left behind")
	}
}

func TestPostUsesAppElseOsascript(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	PostSync("switcch", "work hit its limit", "limit:2", "work")
	if o := r.named("osascript"); len(o) != 1 {
		t.Fatalf("no app installed: osascript fallback expected, got %+v", r.calls)
	}
	exe := filepath.Join(AppPath(), "Contents", "MacOS", "switcch-notify")
	_ = os.MkdirAll(filepath.Dir(exe), 0o755)
	_ = os.WriteFile(exe, []byte("bin"), 0o755)
	PostSync("switcch", "work hit its limit", "limit:2", "work")
	a := r.named("switcch-notify")
	if len(a) != 1 {
		t.Fatalf("app installed: it must be used, got %+v", r.calls)
	}
	got := strings.Join(a[0].args, "|")
	if got != "--title|switcch|--body|work hit its limit|--id|limit:2|--thread|work" {
		t.Fatalf("app args = %q", got)
	}
}

func TestPostFallsBackWhenTheCenterIsUnavailable(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	exe := filepath.Join(AppPath(), "Contents", "MacOS", "switcch-notify")
	_ = os.MkdirAll(filepath.Dir(exe), 0o755)
	_ = os.WriteFile(exe, []byte("bin"), 0o755)
	run = func(ctx context.Context, name string, args ...string) error {
		r.run(ctx, name, args...)
		if filepath.Base(name) == "switcch-notify" {
			return &exitCodeErr{3}
		}
		return nil
	}
	PostSync("switcch", "x", "", "")
	if len(r.named("osascript")) != 1 {
		t.Fatal("helper exit 3 (notification center unusable) ⇒ osascript fallback")
	}
}

type exitCodeErr struct{ code int }

func (e *exitCodeErr) Error() string { return "exit" }
func (e *exitCodeErr) ExitCode() int { return e.code }

func TestPostNeverBlocks(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	done := make(chan struct{})
	run = func(ctx context.Context, name string, args ...string) error {
		defer close(done)
		select {
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
		}
		return errors.New("slow")
	}
	start := time.Now()
	Post("switcch", "x", "", "")
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("Post blocked for %v", d)
	}
	// Let the background post finish against the stub before cleanup puts the
	// real runner back — otherwise it could post a real "x" notification.
	<-done
}

func TestStatus(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	if s, err := Status(); err == nil || s != "" {
		t.Fatalf("no app ⇒ error, got %q %v", s, err)
	}
	exe := filepath.Join(AppPath(), "Contents", "MacOS", "switcch-notify")
	_ = os.MkdirAll(filepath.Dir(exe), 0o755)
	_ = os.WriteFile(exe, []byte("bin"), 0o755)
	o := output
	t.Cleanup(func() { output = o })
	output = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if filepath.Base(name) != "switcch-notify" || args[0] != "--status" {
			t.Fatalf("unexpected %s %v", name, args)
		}
		return []byte("denied\n"), nil
	}
	if s, err := Status(); err != nil || s != "denied" {
		t.Fatalf("status = %q %v", s, err)
	}
}

func TestInstallAddsIcon(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	for i := 0; i < 2; i++ { // re-running setup keeps the icon
		if err := Install("v0.1.4"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(AppPath(), "Contents", "Resources", "switcch.icns")); err != nil {
		t.Fatal("the icon must be in Contents/Resources/switcch.icns")
	}
	plist, _ := os.ReadFile(filepath.Join(AppPath(), "Contents", "Info.plist"))
	if !strings.Contains(string(plist), "<key>CFBundleIconFile</key><string>switcch</string>") {
		t.Fatalf("Info.plist must name the icon:\n%s", plist)
	}
	if ic, cs := r.index("iconutil"), r.index("codesign"); ic < 0 || cs < ic {
		t.Fatal("the icon must be in place before the app is signed")
	}
	if len(r.named("lsregister")) != 2 {
		t.Fatal("setup must re-register the app so Notification Center picks up the icon")
	}
	// Notification Center caches an app's icon from its first banner (v0.1.3
	// had none): restart it so banners show the new icon.
	// Only the upgrade (2nd install) restarts it: a first install must not,
	// since macOS is about to show the permission prompt.
	if k := r.named("killall"); len(k) != 1 || strings.Join(k[0].args, " ") != "NotificationCenter" || r.index("killall") < r.index("lsregister") {
		t.Fatalf("setup must restart Notification Center after re-registering, on upgrades only: %+v", k)
	}
	if !IconInstalled {
		t.Fatal("IconInstalled must report the icon")
	}
}

func TestInstallSurvivesIconFailure(t *testing.T) {
	r := &recorder{iconFail: true}
	seams(t, r, true)
	if err := Install("v0.1.4"); err != nil {
		t.Fatalf("an icon problem must never fail the install: %v", err)
	}
	if _, err := os.Stat(filepath.Join(AppPath(), "Contents", "MacOS", "switcch-notify")); err != nil {
		t.Fatal("the notifier must still be installed")
	}
	plist, _ := os.ReadFile(filepath.Join(AppPath(), "Contents", "Info.plist"))
	if strings.Contains(string(plist), "CFBundleIconFile") {
		t.Fatal("no icon ⇒ no CFBundleIconFile")
	}
	if IconInstalled {
		t.Fatal("IconInstalled must be false")
	}
}

func TestInstallSurvivesAHungIcon(t *testing.T) {
	r := &recorder{}
	seams(t, r, true)
	o := iconTimeout
	t.Cleanup(func() { iconTimeout = o })
	iconTimeout = 50 * time.Millisecond
	run = func(ctx context.Context, name string, args ...string) error {
		if filepath.Base(name) == "make-icon" { // the icon tool hangs
			<-ctx.Done()
			return ctx.Err()
		}
		if filepath.Base(name) == "codesign" && ctx.Err() != nil {
			return ctx.Err() // a shared, expired deadline would fail signing
		}
		return r.run(ctx, name, args...)
	}
	if err := Install("v0.1.4"); err != nil {
		t.Fatalf("a hung icon step must only cost the icon, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(AppPath(), "Contents", "MacOS", "switcch-notify")); err != nil || IconInstalled {
		t.Fatalf("notifier installed without icon expected: err=%v icon=%v", err, IconInstalled)
	}
}
