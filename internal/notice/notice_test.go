package notice

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sink struct {
	mu   sync.Mutex
	sent []string
}

func (s *sink) send(title, body, id, thread string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, body)
}

func (s *sink) n() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.sent) }

var w1 = time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)

func TestPostOncePerWindow(t *testing.T) {
	root, s := t.TempDir(), &sink{}
	e := Event{Key: "limit:2", Window: w1, Text: "work hit its limit"}
	if !Post(root, e, s.send) || Post(root, e, s.send) {
		t.Fatal("first post sends, the second (same key+window) must not")
	}
	e.Window = w1.Add(5 * time.Hour)
	if !Post(root, e, s.send) || s.n() != 2 {
		t.Fatalf("a new window must notify again, sent %d", s.n())
	}
	if !Post(root, Event{Key: "limit:3", Window: w1, Text: "x"}, s.send) {
		t.Fatal("another key is a different event")
	}
}

func TestPostConcurrent(t *testing.T) {
	root, s := t.TempDir(), &sink{}
	var posted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if Post(root, Event{Key: "threshold:2", Window: w1, Text: "x"}, s.send) {
				posted.Add(1)
			}
		}()
	}
	wg.Wait()
	if s.n() != 1 || posted.Load() != 1 {
		t.Fatalf("20 chats, one event: want exactly 1 notification, got %d (posted=%d)", s.n(), posted.Load())
	}
}

func TestPostZeroWindowExpires(t *testing.T) {
	root, s := t.TempDir(), &sink{}
	o := now
	t.Cleanup(func() { now = o })
	base := time.Now()
	now = func() time.Time { return base }
	e := Event{Key: "limit:2", Text: "x"} // reset time unknown
	Post(root, e, s.send)
	now = func() time.Time { return base.Add(4 * time.Hour) }
	if Post(root, e, s.send) {
		t.Fatal("unknown window: a repeat within 5h is the same event")
	}
	now = func() time.Time { return base.Add(6 * time.Hour) }
	if !Post(root, e, s.send) {
		t.Fatal("unknown window: after 5h it may notify again")
	}
}

func TestBumpCounts(t *testing.T) {
	root := t.TempDir()
	for i := 1; i <= 3; i++ {
		if n := Bump(root, "moved:1:2", w1); n != i {
			t.Fatalf("bump %d = %d", i, n)
		}
	}
	if Count(root, "moved:1:2", w1) != 3 {
		t.Fatal("count")
	}
	if n := Bump(root, "moved:1:2", w1.Add(5*time.Hour)); n != 1 {
		t.Fatalf("a new window starts over, got %d", n)
	}
}

func TestPostSurvivesBadStateFile(t *testing.T) {
	root, s := t.TempDir(), &sink{}
	_ = os.WriteFile(filepath.Join(root, "notices.json"), []byte("{garbage"), 0o600)
	if !Post(root, Event{Key: "limit:2", Window: w1, Text: "x"}, s.send) || s.n() != 1 {
		t.Fatal("a corrupt state file must not stop notifications")
	}
	if Post(root, Event{Key: "limit:2", Window: w1, Text: "x"}, s.send) {
		t.Fatal("…and it must be rewritten so de-duplication works again")
	}
	ro := filepath.Join(t.TempDir(), "ro")
	_ = os.MkdirAll(ro, 0o500)
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	if !Post(ro, Event{Key: "limit:2", Window: w1, Text: "x"}, s.send) {
		t.Fatal("an unwritable dir: still notify (a duplicate beats silence)")
	}
}

// Readings of the same window report its reset a few µs apart (computed per
// request): still one event.
func TestSameWindowDespiteJitter(t *testing.T) {
	root := t.TempDir()
	n := 0
	send := func(_, _, _, _ string) { n++ }
	w := time.Date(2026, 12, 2, 22, 29, 59, 663396000, time.UTC)
	for _, d := range []time.Duration{0, 3 * time.Microsecond, -time.Second, 2 * time.Minute} {
		Post(root, Event{Key: "moved:1:2", Window: w.Add(d), Text: "x"}, send)
	}
	if n != 1 {
		t.Fatalf("one window, one notification — got %d", n)
	}
	Post(root, Event{Key: "moved:1:2", Window: w.Add(5 * time.Hour), Text: "x"}, send)
	if n != 2 {
		t.Fatal("the next window is a new event")
	}
}
