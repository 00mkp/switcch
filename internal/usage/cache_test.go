package usage

import (
	"context"
	"errors"
	"github.com/00mkp/switcch/internal/credfile"
	"github.com/00mkp/switcch/internal/oauth"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
)

func saveSeams(t *testing.T) {
	t.Helper()
	a, b, c, d, e, j := serveTTL, nowFn, fetch, tokenFor, forceRefresh, jitterFn
	t.Cleanup(func() { serveTTL, nowFn, fetch, tokenFor, forceRefresh, jitterFn = a, b, c, d, e, j })
	jitterFn = func() time.Duration { return 0 } // deterministic TTL in tests
}

func TestCacheBacksOffOn429AndServesStale(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	saveSeams(t)
	cur := time.Now()
	nowFn = func() time.Time { return cur }
	tokenFor = func(account.Account) (string, error) { return "AT", nil }
	forceRefresh = func(account.Account) (string, error) { return "AT", nil }
	calls := 0
	fetch = func(ctx context.Context, tok string) (Usage, error) {
		calls++
		if calls == 1 {
			return Usage{FiveHour: Window{Utilization: 5}}, nil
		}
		return Usage{}, &RateLimitedError{RetryAfter: 300 * time.Second}
	}
	a := account.Account{Slot: 1}

	if _, _, err := Cached(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	cur = cur.Add(serveTTL + time.Second) // force a refetch → hits the 429
	u, _, err := Cached(context.Background(), a)
	if err != nil {
		t.Fatalf("on 429 with a prior reading, Cached should serve stale, got %v", err)
	}
	if u.FiveHour.Utilization != 5 {
		t.Fatalf("served usage = %v, want the stale 5", u.FiveHour.Utilization)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	cur = cur.Add(10 * time.Second) // still inside the 300s backoff window
	if _, _, err := Cached(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("within backoff window Cached must not refetch; calls = %d", calls)
	}
}

func TestCacheServesWithinTTLThenRefetches(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	saveSeams(t)
	base := time.Now()
	cur := base
	nowFn = func() time.Time { return cur }
	tokenFor = func(account.Account) (string, error) { return "AT", nil }
	forceRefresh = func(account.Account) (string, error) { return "AT2", nil }
	calls := 0
	fetch = func(ctx context.Context, tok string) (Usage, error) {
		calls++
		return Usage{FiveHour: Window{Utilization: float64(calls)}}, nil
	}
	a := account.Account{Slot: 1}

	if _, _, err := Cached(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("first call should fetch; calls=%d", calls)
	}
	if _, _, err := Cached(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("within TTL should serve cache; calls=%d", calls)
	}
	cur = base.Add(serveTTL + time.Second)
	if _, _, err := Cached(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("after TTL should refetch; calls=%d", calls)
	}
}

func TestCacheRefreshesOn401(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	saveSeams(t)
	nowFn = time.Now
	tokenFor = func(account.Account) (string, error) { return "stale", nil }
	refreshCalls := 0
	forceRefresh = func(account.Account) (string, error) { refreshCalls++; return "fresh", nil }
	fcalls := 0
	fetch = func(ctx context.Context, tok string) (Usage, error) {
		fcalls++
		if tok == "stale" {
			return Usage{}, ErrUnauthorized
		}
		return Usage{}, nil
	}
	if _, _, err := Cached(context.Background(), account.Account{Slot: 1}); err != nil {
		t.Fatal(err)
	}
	if refreshCalls != 1 {
		t.Fatalf("expected 1 force-refresh, got %d", refreshCalls)
	}
	if fcalls != 2 {
		t.Fatalf("expected fetch retried once after 401, got %d", fcalls)
	}
}

func TestCacheCorruptFileRefetches(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	saveSeams(t)
	nowFn = time.Now
	tokenFor = func(account.Account) (string, error) { return "AT", nil }
	forceRefresh = func(account.Account) (string, error) { return "AT", nil }
	calls := 0
	fetch = func(ctx context.Context, tok string) (Usage, error) { calls++; return Usage{}, nil }

	_ = os.MkdirAll(filepath.Dir(cachePath()), 0o700)
	_ = os.WriteFile(cachePath(), []byte("{not json"), 0o600)

	if _, _, err := Cached(context.Background(), account.Account{Slot: 1}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("corrupt cache should refetch; calls=%d", calls)
	}
}

// liveSeams stubs the login-ownership seams for one test.
func liveSeams(t *testing.T, login string, ok bool, chats int) (refreshed *int, seeded *string) {
	t.Helper()
	o1, o2, o3, o4 := profileLogin, chatsOnSlot, seedProfile, oauthRefresh
	t.Cleanup(func() { profileLogin, chatsOnSlot, seedProfile, oauthRefresh = o1, o2, o3, o4 })
	profileLogin = func(account.Account) (string, bool) { return login, ok }
	chatsOnSlot = func(int) int { return chats }
	var n int
	var sd string
	oauthRefresh = func(context.Context, string) (oauth.TokenResponse, error) {
		n++
		return oauth.TokenResponse{AccessToken: "NEW", RefreshToken: "RT2", ExpiresIn: 3600}, nil
	}
	seedProfile = func(_ account.Account, cred string) error { sd = cred; return nil }
	return &n, &sd
}

const expiredLogin = `{"claudeAiOauth":{"accessToken":"OLD","refreshToken":"RT","expiresAt":1000}}`

// The usage check must never refresh a login a chat can be using: the refresh
// would retire the token every chat on that account holds (→ "/login").
func TestUsageNeverRefreshesALiveLogin(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	refreshed, _ := liveSeams(t, expiredLogin, true, 2)
	a := account.Account{Slot: 1}
	for _, force := range []bool{false, true} {
		if _, err := refreshToken(a, force); !errors.Is(err, ErrLoginInUse) {
			t.Fatalf("chats on it (force=%v): usage waits for them, got %v", force, err)
		}
	}
	if *refreshed != 0 {
		t.Fatal("must not refresh a login chats hold")
	}
}

// An account with no chat running has nobody to break: refresh it, and put
// the new login where the next chat will read it (else usage for it — and
// returning home to it — would go dark for good).
func TestUsageRefreshesAnIdleAccountAndSeedsIt(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	_ = credfile.Write(1, expiredLogin)
	refreshed, seeded := liveSeams(t, expiredLogin, true, 0)
	tok, err := refreshToken(account.Account{Slot: 1}, false)
	if err != nil || tok != "NEW" || *refreshed != 1 {
		t.Fatalf("idle account refreshed: tok=%q err=%v refreshes=%d", tok, err, *refreshed)
	}
	if !strings.Contains(*seeded, "NEW") {
		t.Fatalf("the new login goes into the account's profile: %q", *seeded)
	}
	if b, _ := credfile.Read(1); !strings.Contains(b, "NEW") {
		t.Fatal("and into switcch's backup")
	}
}

// A login switcch can't read (keychain locked/denied) is treated as in use.
func TestUsageUnreadableLoginIsInUse(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	refreshed, _ := liveSeams(t, "", true, 0)
	if _, err := refreshToken(account.Account{Slot: 1}, false); !errors.Is(err, ErrLoginInUse) || *refreshed != 0 {
		t.Fatalf("unreadable login: hands off, got %v (refreshes %d)", err, *refreshed)
	}
}

// While a login waits for its chats, the last reading keeps serving, and the
// check backs off instead of retrying every poll.
func TestCachedServesLastReadingWhileLoginInUse(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	saveSeams(t)
	cur := time.Now()
	nowFn = func() time.Time { return cur }
	tokenFor = func(account.Account) (string, error) { return "AT", nil }
	fetch = func(context.Context, string) (Usage, error) {
		return Usage{FiveHour: Window{Utilization: 42}}, nil
	}
	a := account.Account{Slot: 1}
	if _, _, err := Cached(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	cur = cur.Add(serveTTL + time.Second)
	calls := 0
	tokenFor = func(account.Account) (string, error) { calls++; return "", ErrLoginInUse }
	for i := 0; i < 2; i++ {
		u, _, err := Cached(context.Background(), a)
		if err != nil || u.FiveHour.Utilization != 42 {
			t.Fatalf("serve the last reading: %+v %v", u, err)
		}
		cur = cur.Add(time.Minute)
	}
	if calls != 1 {
		t.Fatalf("back off after the first try, got %d tries", calls)
	}
}
