//go:build darwin

// Package launch prepares an account's profile and execs Claude Code into it.
package launch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/credblob"
	"github.com/00mkp/switcch/internal/credfile"
	"github.com/00mkp/switcch/internal/credsync"
	"github.com/00mkp/switcch/internal/oauth"
	"github.com/00mkp/switcch/internal/profile"
)

// Indirected for tests.
var (
	// currentCred reads the freshest credential (Claude's live profile keychain,
	// else the backup) and syncs the backup — the capture-back that keeps the
	// token from going stale. Called before seeding, which clears the keychain.
	currentCred       = credsync.Current
	writeBackupCred   = credfile.Write
	refresh           = oauth.Refresh
	withRefreshLock   = oauth.WithRefreshLock
	seed              = profile.Seed
	syncShared        = profile.SyncShared
	profileDirFn      = profile.Dir
	defaultClaudeHome = func() string { home, _ := os.UserHomeDir(); return filepath.Join(home, ".claude") }
	recoverCred       = credsync.Recover
	profileLogin      = credsync.ProfileLogin
)

// Prepare readies account a's isolated profile and returns its CLAUDE_CONFIG_DIR
// and the environment to launch Claude Code with.
//
// Chats on an account share its profile, and the login there belongs to Claude:
// Claude refreshes it, and every refresh retires the previous token for every
// chat holding it. So a login already in the profile is left alone (never
// refreshed or replaced here) unless switcch's copy is genuinely newer. A login
// is written only under Claude's own refresh lock, so a chat refreshing at that
// moment can't lose its new token.
func Prepare(a account.Account) (string, []string, error) {
	dir := profileDirFn(a)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	if !liveLoginCurrent(a) {
		if err := withRefreshLock(dir, func() error {
			if liveLoginCurrent(a) {
				return nil // a chat put a current login there while we waited
			}
			cred, err := currentCred(a) // capture-back: the freshest copy
			if err != nil {
				return fmt.Errorf("load credential for slot %d: %w", a.Slot, err)
			}
			fb, err := credblob.Parse([]byte(cred))
			if err != nil {
				return fmt.Errorf("parse credential: %w", err)
			}
			// Refreshing here is safe: no chat holds this token (the profile has
			// no current login), and we hold the lock.
			if fb.IsExpired(time.Now()) {
				tr, err := refresh(context.Background(), fb.RefreshToken())
				if errors.Is(err, oauth.ErrInvalidGrant) {
					// Dead lineage (rotated outside switcch); self-heal from the
					// live login if this account is it.
					rec, rerr := recoverCred(a)
					if rerr != nil {
						return fmt.Errorf("refresh slot %d: %w", a.Slot, err)
					}
					return seed(a, rec)
				}
				if err != nil {
					return fmt.Errorf("refresh slot %d: %w", a.Slot, err)
				}
				fb.ApplyRefresh(tr.AccessToken, tr.RefreshToken, tr.ExpiresIn, tr.Scopes)
				nb, err := fb.Marshal()
				if err != nil {
					return err
				}
				cred = string(nb)
				if err := writeBackupCred(a.Slot, cred); err != nil {
					return err
				}
			}
			return seed(a, cred)
		}); err != nil {
			return "", nil, fmt.Errorf("launch: %w", err)
		}
	}
	if err := syncShared(dir, defaultClaudeHome()); err != nil {
		return "", nil, err
	}
	env := append([]string{"CLAUDE_CONFIG_DIR=" + dir}, profile.ScrubEnv(os.Environ())...)
	return dir, env, nil
}

// Share (re)links account a's profile to the shared config — e.g. after a
// hot upgrade brings in newly shared items — without touching its login.
func Share(a account.Account) error { return syncShared(profileDirFn(a), defaultClaudeHome()) }

// liveLoginCurrent: the profile already holds a login at least as new as any
// copy switcch has (capture-back also syncs switcch's backup from it).
func liveLoginCurrent(a account.Account) bool {
	live, ok := profileLogin(a)
	if !ok {
		return false
	}
	if live == "" {
		return true // there but unreadable (keychain locked): never overwrite it
	}
	cur, err := currentCred(a)
	return err != nil || credsync.ExpiresAtMs(live) >= credsync.ExpiresAtMs(cur)
}

// Exec replaces the current process with `claude` running under the prepared env.
func Exec(configDir string, env, claudeArgs []string) error {
	_ = configDir // carried for clarity; CLAUDE_CONFIG_DIR is already in env
	path, err := exec.LookPath("claude")
	if err != nil {
		return fmt.Errorf("launch: claude not found in PATH: %w", err)
	}
	return syscall.Exec(path, append([]string{"claude"}, claudeArgs...), env)
}
