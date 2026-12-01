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
	mu    sync.Mutex
	calls []call
}

func (r *recorder) run(ctx context.Context, name string, args ...string) error {
	r.mu.Lock()
	r.calls = append(r.calls, call{name, args})
	r.mu.Unlock()
	if name == "swiftc" { // pretend to compile: create the -o target
		for i, a := range args {
			if a == "-o" && i+1 < len(args) {
				_ = os.WriteFile(args[i+1], []byte("bin"), 0o755)
			}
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
	run = func(ctx context.Context, name string, args ...string) error {
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
		}
		return errors.New("slow")
	}
	start := time.Now()
	Post("switcch", "x", "", "")
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("Post blocked for %v", d)
	}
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
