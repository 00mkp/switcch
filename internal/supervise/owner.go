package supervise

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"

	"github.com/00mkp/switcch/internal/account"
)

// Claude Code (2.1.339+) records which account owns a conversation — a
// "session-owner" record in its transcript — and stops a conversation
// reopened under another account at "This session belongs to another
// account" (its "Copy" choice branches it). switcch starts Claude with that
// check off (accountScreenOff); as a safety net in case that setting ever
// goes away, it also stamps the owner records to the account the chat is
// about to run on — what "Copy" writes, minus the branch — so the check has
// nothing to object to. Same conversation, same id, same history.

// claudeProjects is where Claude keeps transcripts (shared by every account).
var claudeProjects = func() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

var (
	ownerType = regexp.MustCompile(`"type"\s*:\s*"session-owner"`)
	acctField = regexp.MustCompile(`"accountUuid"\s*:\s*"[^"]*"`)
	orgField  = regexp.MustCompile(`"organizationUuid"\s*:\s*"[^"]*"`)
)

// stampOwner makes account a the owner of conversation sid (no-op without a
// conversation or without a's ids).
func stampOwner(sid string, a account.Account) error {
	if sid == "" || a.AccountUUID == "" || a.OrgUUID == "" {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(claudeProjects(), "*", sid+".jsonl"))
	var first error
	for _, p := range paths {
		if err := stampFile(p, a.AccountUUID, a.OrgUUID); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// stampFile rewrites the owner records of one transcript, leaving every other
// byte as it was; an owner that already matches leaves the file untouched.
func stampFile(p, acct, org string) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	lines := bytes.Split(b, []byte("\n"))
	changed := false
	for i, l := range lines {
		if !ownerType.Match(l) {
			continue
		}
		n := acctField.ReplaceAll(l, []byte(`"accountUuid":"`+acct+`"`))
		n = orgField.ReplaceAll(n, []byte(`"organizationUuid":"`+org+`"`))
		if !bytes.Equal(n, l) {
			lines[i], changed = n, true
		}
	}
	if !changed {
		return nil
	}
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".switcch-owner-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(bytes.Join(lines, []byte("\n")))
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), fi.Mode().Perm())
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	return os.Rename(tmp.Name(), p)
}
