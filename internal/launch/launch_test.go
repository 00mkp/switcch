//go:build darwin

package launch

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/oauth"
	"github.com/00mkp/switcch/internal/session"
)

func TestPrepareDoesNotRecord(t *testing.T) {
	// Prepare now also runs for a switch TARGET before the switch is certain;
	// the supervisor records the session once a Claude is actually running.
	saveRestore(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	acc := account.Account{Slot: 3, Email: "a@x.com"}
	valid := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"OK","refreshToken":"RT","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	currentCred = func(account.Account) (string, error) { return valid, nil }
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) { return oauth.TokenResponse{}, nil }
	withRefreshLock = func(string, func() error) error { return nil }
	seed = func(account.Account, string) error { return nil }
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }

	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
	if l, _ := session.List(); len(l) != 0 {
		t.Fatalf("Prepare must not record a session, got %+v", l)
	}
}

func saveRestore(t *testing.T) {
	t.Helper()
	a, b, c, d := currentCred, writeBackupCred, refresh, withRefreshLock
	e, f, g, h := seed, syncShared, profileDirFn, defaultClaudeHome
	i := profileLogin
	t.Cleanup(func() {
		currentCred, writeBackupCred, refresh, withRefreshLock = a, b, c, d
		seed, syncShared, profileDirFn, defaultClaudeHome = e, f, g, h
		profileLogin = i
	})
	// Default: a fresh profile (no login yet) — the seeding path.
	profileLogin = func(account.Account) (string, bool) { return "", false }
}

func TestPrepareRefreshesExpiredAndBuildsEnv(t *testing.T) {
	saveRestore(t)
	t.Setenv("ANTHROPIC_API_KEY", "leak")
	acc := account.Account{Slot: 1, Email: "a@x.com"}

	currentCred = func(account.Account) (string, error) {
		return `{"claudeAiOauth":{"accessToken":"OLD","refreshToken":"RT","expiresAt":1}}`, nil // expiresAt=1ms => expired
	}
	var persisted string
	writeBackupCred = func(slot int, cred string) error { persisted = cred; return nil }
	refreshCalls := 0
	refresh = func(ctx context.Context, rt string) (oauth.TokenResponse, error) {
		refreshCalls++
		if rt != "RT" {
			t.Fatalf("refresh with rt=%q, want RT", rt)
		}
		return oauth.TokenResponse{AccessToken: "NEW", RefreshToken: "RT2", ExpiresIn: 3600}, nil
	}
	withRefreshLock = func(dir string, fn func() error) error { return fn() }
	var seeded string
	seed = func(a account.Account, cred string) error { seeded = cred; return nil }
	syncShared = func(profileDir, home string) error { return nil }
	profileDirFn = func(a account.Account) string { return "/tmp/profiles/a" }
	defaultClaudeHome = func() string { return "/home/x/.claude" }

	dir, env, err := Prepare(acc)
	if err != nil {
		t.Fatal(err)
	}
	if refreshCalls != 1 {
		t.Fatalf("refresh called %d times, want 1", refreshCalls)
	}
	if dir != "/tmp/profiles/a" {
		t.Fatalf("dir = %q", dir)
	}
	if !strings.Contains(persisted, "NEW") || !strings.Contains(seeded, "NEW") {
		t.Fatalf("expected rotated token persisted+seeded; persisted=%s seeded=%s", persisted, seeded)
	}
	if !slices.Contains(env, "CLAUDE_CONFIG_DIR=/tmp/profiles/a") {
		t.Fatalf("env missing CLAUDE_CONFIG_DIR: %v", env)
	}
	for _, e := range env {
		if strings.HasPrefix(e, "ANTHROPIC_API_KEY") {
			t.Fatalf("auth-override var not scrubbed from launch env: %q", e)
		}
	}
}

// If a chat puts a current login into the profile while Prepare waits for the
// refresh lock, Prepare must re-check inside the lock and neither refresh (a
// double-spend of the rotating token) nor overwrite that login.
func TestPrepareReChecksInsideLock(t *testing.T) {
	saveRestore(t)
	acc := account.Account{Slot: 1, Email: "a@x.com"}
	expired := `{"claudeAiOauth":{"accessToken":"OLD","refreshToken":"RT0","expiresAt":1}}`
	fresh := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"NEW","refreshToken":"RT1","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	inLock := false
	profileLogin = func(account.Account) (string, bool) {
		if inLock {
			return fresh, true // a chat refreshed/seeded it while we waited
		}
		return "", false
	}
	currentCred = func(account.Account) (string, error) {
		if inLock {
			return fresh, nil
		}
		return expired, nil
	}
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) {
		t.Fatal("must not refresh: the login was refreshed while we waited")
		return oauth.TokenResponse{}, nil
	}
	withRefreshLock = func(_ string, fn func() error) error { inLock = true; defer func() { inLock = false }(); return fn() }
	seed = func(account.Account, string) error {
		t.Fatal("must not overwrite the chat's current login")
		return nil
	}
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }
	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareValidTokenSkipsRefresh(t *testing.T) {
	saveRestore(t)
	acc := account.Account{Slot: 1, Email: "a@x.com"}
	valid := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"OK","refreshToken":"RT","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	currentCred = func(account.Account) (string, error) { return valid, nil }
	writeBackupCred = func(slot int, cred string) error { return nil }
	refreshCalls := 0
	refresh = func(ctx context.Context, rt string) (oauth.TokenResponse, error) {
		refreshCalls++
		return oauth.TokenResponse{}, nil
	}
	withRefreshLock = func(dir string, fn func() error) error { return fn() }
	seed = func(a account.Account, cred string) error { return nil }
	syncShared = func(p, h string) error { return nil }
	profileDirFn = func(a account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }

	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
	if refreshCalls != 0 {
		t.Fatalf("valid token must not trigger refresh; calls=%d", refreshCalls)
	}
}

func TestPrepareCapturesBeforeSeeding(t *testing.T) {
	saveRestore(t)
	acc := account.Account{Slot: 1, Email: "a@x.com"}
	valid := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"FRESH","refreshToken":"RT","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	captured := false
	currentCred = func(account.Account) (string, error) { captured = true; return valid, nil }
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) { return oauth.TokenResponse{}, nil }
	withRefreshLock = func(_ string, fn func() error) error { return fn() }
	var seededCred string
	seed = func(a account.Account, cred string) error {
		if !captured {
			t.Fatal("seed ran before capture-back; Claude's rotation would be lost")
		}
		seededCred = cred
		return nil
	}
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h" }
	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seededCred, "FRESH") {
		t.Fatalf("seeded %q, want the captured Current credential", seededCred)
	}
}

func TestPrepareSelfHealsOnInvalidGrant(t *testing.T) {
	saveRestore(t)
	origRecover := recoverCred
	t.Cleanup(func() { recoverCred = origRecover })
	acc := account.Account{Slot: 1, Email: "a@x.com"}
	currentCred = func(account.Account) (string, error) {
		return `{"claudeAiOauth":{"accessToken":"OLD","refreshToken":"RT","expiresAt":1}}`, nil
	}
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) {
		return oauth.TokenResponse{}, oauth.ErrInvalidGrant
	}
	withRefreshLock = func(dir string, fn func() error) error { return fn() }
	healed := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"HEALED","refreshToken":"RT3","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	recovered := false
	recoverCred = func(account.Account) (string, error) { recovered = true; return healed, nil }
	var seeded string
	seed = func(a account.Account, cred string) error { seeded = cred; return nil }
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h" }
	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
	if !recovered {
		t.Fatal("should self-heal on invalid_grant")
	}
	if !strings.Contains(seeded, "HEALED") {
		t.Fatalf("seeded %q, want HEALED", seeded)
	}
}

// Chats on an account share its profile: a login already there belongs to
// Claude (which refreshes it). Launching or moving another chat onto the
// account must neither refresh it nor replace it — even when it's expired.
func TestPrepareLeavesALiveProfileLoginAlone(t *testing.T) {
	saveRestore(t)
	acc := account.Account{Slot: 1, Email: "a@x.com"}
	live := `{"claudeAiOauth":{"accessToken":"LIVE","refreshToken":"RT-LIVE","expiresAt":1000}}` // expired
	profileLogin = func(account.Account) (string, bool) { return live, true }
	currentCred = func(account.Account) (string, error) { return live, nil }
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) {
		t.Fatal("must not refresh a login Claude holds")
		return oauth.TokenResponse{}, nil
	}
	withRefreshLock = func(_ string, fn func() error) error { return fn() }
	seed = func(account.Account, string) error { t.Fatal("must not replace a login Claude holds"); return nil }
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }
	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
}

// Writing a login into a profile happens under Claude's own refresh lock, so a
// chat refreshing at that moment can't have its new token deleted.
func TestPrepareSeedsUnderTheRefreshLock(t *testing.T) {
	saveRestore(t)
	acc := account.Account{Slot: 1, Email: "a@x.com"}
	valid := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"OK","refreshToken":"RT","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	profileLogin = func(account.Account) (string, bool) { return "", false }
	currentCred = func(account.Account) (string, error) { return valid, nil }
	writeBackupCred = func(int, string) error { return nil }
	locked, seededInLock := false, false
	withRefreshLock = func(_ string, fn func() error) error { locked = true; defer func() { locked = false }(); return fn() }
	seed = func(account.Account, string) error { seededInLock = locked; return nil }
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }
	if _, _, err := Prepare(acc); err != nil {
		t.Fatal(err)
	}
	if !seededInLock {
		t.Fatal("the profile's login must be written under the refresh lock")
	}
}

// A login switcch can't read (keychain locked/denied) may be a live one: hands off.
func TestPrepareLeavesAnUnreadableLoginAlone(t *testing.T) {
	saveRestore(t)
	profileLogin = func(account.Account) (string, bool) { return "", true }
	currentCred = func(account.Account) (string, error) {
		return fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"B","refreshToken":"RT","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli()), nil
	}
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) {
		t.Fatal("no refresh")
		return oauth.TokenResponse{}, nil
	}
	withRefreshLock = func(_ string, fn func() error) error { return fn() }
	seed = func(account.Account, string) error { t.Fatal("must not overwrite a login it can't read"); return nil }
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }
	if _, _, err := Prepare(account.Account{Slot: 1}); err != nil {
		t.Fatal(err)
	}
}

// No login in the profile, and switcch's backup was refreshed (by the usage
// check of an idle account) while Prepare waited for the lock: Prepare must
// use the copy read inside the lock, not refresh the spent one again.
func TestPrepareReReadsTheBackupInsideTheLock(t *testing.T) {
	saveRestore(t)
	expired := `{"claudeAiOauth":{"accessToken":"OLD","refreshToken":"RT0","expiresAt":1}}`
	fresh := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"NEW","refreshToken":"RT1","expiresAt":%d}}`, time.Now().Add(time.Hour).UnixMilli())
	inLock := false
	currentCred = func(account.Account) (string, error) {
		if inLock {
			return fresh, nil
		}
		return expired, nil
	}
	writeBackupCred = func(int, string) error { return nil }
	refresh = func(context.Context, string) (oauth.TokenResponse, error) {
		t.Fatal("double-spend: refreshed the token already refreshed while we waited")
		return oauth.TokenResponse{}, nil
	}
	withRefreshLock = func(_ string, fn func() error) error { inLock = true; defer func() { inLock = false }(); return fn() }
	var seeded string
	seed = func(_ account.Account, c string) error { seeded = c; return nil }
	syncShared = func(string, string) error { return nil }
	profileDirFn = func(account.Account) string { return "/tmp/p" }
	defaultClaudeHome = func() string { return "/h/.claude" }
	if _, _, err := Prepare(account.Account{Slot: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seeded, "NEW") {
		t.Fatalf("seed the copy read inside the lock: %q", seeded)
	}
}
