//go:build darwin

package supervise

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/00mkp/switcch/internal/account"
)

const ownerTranscript = `{"type":"session-owner","accountUuid":"work-acct","organizationUuid":"work-org","via":"login","sessionId":"sid-1"}
{"type":"user","message":{"content":"mentions \"accountUuid\":\"work-acct\" in text"},"sessionId":"sid-1"}
{"type":"session-owner", "accountUuid": "work-acct", "organizationUuid": "work-org", "sessionId":"sid-1"}
{"type":"assistant","message":{"content":"ok"}}
`

func TestStampOwnerRewritesOnlyOwnerRecords(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sid-1.jsonl")
	_ = os.WriteFile(p, []byte(ownerTranscript), 0o600)
	if err := stampFile(p, "pers-acct", "pers-org"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	lines := strings.Split(string(b), "\n")
	want := strings.Split(ownerTranscript, "\n")
	if len(lines) != len(want) || lines[1] != want[1] || lines[3] != want[3] {
		t.Fatalf("every other line stays byte-for-byte:\n%s", b)
	}
	for _, i := range []int{0, 2} {
		if !strings.Contains(lines[i], "pers-acct") || !strings.Contains(lines[i], "pers-org") || strings.Contains(lines[i], "work-") {
			t.Fatalf("owner record %d not stamped: %s", i, lines[i])
		}
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode kept, got %v", fi.Mode())
	}
	// Already right: the file isn't touched (Claude may be watching it).
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(p, old, old)
	if err := stampFile(p, "pers-acct", "pers-org"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); !fi.ModTime().Equal(old) {
		t.Fatal("an owner that already matches must not rewrite the file")
	}
}

// A move stamps the conversation's owner to the account it moves to — so it
// reopens there without Claude's account screen even without the setting.
func TestMoveStampsTheOwner(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "-proj")
	_ = os.MkdirAll(proj, 0o700)
	p := filepath.Join(proj, "sid-1.jsonl")
	_ = os.WriteFile(p, []byte(ownerTranscript), 0o600)
	t.Cleanup(func() { scriptedProjects = "" })
	scriptedProjects = dir
	w, pe := work, personal
	w.AccountUUID, w.OrgUUID = "work-acct", "work-org"
	pe.AccountUUID, pe.OrgUUID = "pers-acct", "pers-org"
	l, _, _, _ := scripted(t, reactive(), []account.Account{w, pe}, nil, []step{{10 * time.Millisecond, first(hardLimit)}})
	if len(l) != 2 || l[1].ConfigDir != "/profiles/personal" {
		t.Fatalf("moved to personal: %+v", l)
	}
	if b, _ := os.ReadFile(p); strings.Count(string(b), "pers-acct") != 2 {
		t.Fatalf("both owner records now name personal:\n%s", b)
	}
}

func TestStampOwnerOff(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "-proj"), 0o700)
	p := filepath.Join(dir, "-proj", "sid-1.jsonl")
	_ = os.WriteFile(p, []byte(ownerTranscript), 0o600)
	t.Cleanup(func() { scriptedProjects = "" })
	scriptedProjects = dir
	c := reactive()
	c.StampOwner = false
	pe := personal
	pe.AccountUUID, pe.OrgUUID = "pers-acct", "pers-org"
	scripted(t, c, []account.Account{work, pe}, nil, []step{{10 * time.Millisecond, first(hardLimit)}})
	if b, _ := os.ReadFile(p); string(b) != ownerTranscript {
		t.Fatal("stampOwner off: the transcript is never touched")
	}
}
