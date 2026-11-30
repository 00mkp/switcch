package profile

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

const mainJSON = `{
  "oauthAccount": {"emailAddress": "p@x.com"},
  "userID": "personal-id",
  "mcpServers": {"u1": {"type": "http", "url": "https://u1"}},
  "projects": {
    "/w": {
      "mcpServers": {"dotwork": {"type": "http", "url": "https://dotwork"}},
      "disabledMcpServers": ["claude.ai Jira"],
      "enabledMcpServers": ["computer-use"],
      "allowedTools": [],
      "history": [{"display": "private prompt"}]
    }
  }
}`

func TestSyncMCPCopiesServersAndTogglesOnly(t *testing.T) {
	dir := t.TempDir()
	mainP := filepath.Join(dir, "main.json")
	prof := filepath.Join(dir, "prof")
	_ = os.MkdirAll(prof, 0o700)
	_ = os.WriteFile(mainP, []byte(mainJSON), 0o600)
	_ = os.WriteFile(filepath.Join(prof, ".claude.json"), []byte(`{"oauthAccount":{"emailAddress":"w@x.com"},"userID":"work-id","projects":{"/w":{"hasTrustDialogAccepted":true}}}`), 0o600)
	before, _ := os.ReadFile(mainP)

	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatal(err)
	}
	m := readJSON(t, filepath.Join(prof, ".claude.json"))
	if m["oauthAccount"].(map[string]any)["emailAddress"] != "w@x.com" || m["userID"] != "work-id" {
		t.Fatalf("the profile's own identity must be untouched: %v", m)
	}
	if _, ok := m["mcpServers"].(map[string]any)["u1"]; !ok {
		t.Fatalf("user-scope servers must be copied: %v", m["mcpServers"])
	}
	w := m["projects"].(map[string]any)["/w"].(map[string]any)
	if _, ok := w["mcpServers"].(map[string]any)["dotwork"]; !ok {
		t.Fatalf("project servers must be copied: %v", w)
	}
	if l := w["disabledMcpServers"].([]any); len(l) != 1 || l[0] != "claude.ai Jira" {
		t.Fatalf("per-project on/off toggles must be copied: %v", w)
	}
	if w["hasTrustDialogAccepted"] != true {
		t.Fatal("the profile's own project state must be kept")
	}
	if _, ok := w["history"]; ok {
		t.Fatal("only MCP keys may be copied (not prompt history)")
	}
	if after, _ := os.ReadFile(mainP); !bytes.Equal(before, after) {
		t.Fatal("~/.claude.json must never be written")
	}
}

func TestSyncMCPKeepsProfileAddedServersAndDropsRemovedOnes(t *testing.T) {
	dir := t.TempDir()
	mainP := filepath.Join(dir, "main.json")
	prof := filepath.Join(dir, "prof")
	_ = os.MkdirAll(prof, 0o700)
	_ = os.WriteFile(mainP, []byte(`{"mcpServers":{"u1":{"url":"1"},"u2":{"url":"2"}}}`), 0o600)
	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatal(err)
	}
	// A server added inside a switcch chat on this account:
	m := readJSON(t, filepath.Join(prof, ".claude.json"))
	m["mcpServers"].(map[string]any)["mine"] = map[string]any{"url": "m"}
	writeJSON(t, filepath.Join(prof, ".claude.json"), m)
	// u2 removed with plain `claude mcp remove`:
	_ = os.WriteFile(mainP, []byte(`{"mcpServers":{"u1":{"url":"1b"}}}`), 0o600)
	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, filepath.Join(prof, ".claude.json"))["mcpServers"].(map[string]any)
	if _, ok := s["u2"]; ok {
		t.Fatal("a server removed from ~/.claude.json must be removed from the profile")
	}
	if _, ok := s["mine"]; !ok {
		t.Fatal("a server added in the profile must be kept")
	}
	if s["u1"].(map[string]any)["url"] != "1b" {
		t.Fatal("~/.claude.json wins for servers it defines")
	}
}

func TestSyncMCPMissingOrBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "prof")
	_ = os.MkdirAll(prof, 0o700)
	if err := SyncMCP(prof, filepath.Join(dir, "absent.json")); err != nil {
		t.Fatalf("no ~/.claude.json: nothing to do, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(prof, ".claude.json")); err == nil {
		t.Fatal("nothing to sync must not create a profile file")
	}
	mainP := filepath.Join(dir, "main.json")
	_ = os.WriteFile(mainP, []byte(mainJSON), 0o600)
	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatal(err)
	}
	if _, ok := readJSON(t, filepath.Join(prof, ".claude.json"))["mcpServers"]; !ok {
		t.Fatal("a missing profile file is created with the servers")
	}
	_ = os.WriteFile(filepath.Join(prof, ".claude.json"), []byte("{not json"), 0o600)
	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatalf("a broken profile file is left alone, not an error: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(prof, ".claude.json")); string(b) != "{not json" {
		t.Fatal("a broken profile file must not be overwritten")
	}
}

func TestSyncSharedAlsoSyncsMCP(t *testing.T) {
	h := t.TempDir() // stands in for $HOME
	home := filepath.Join(h, ".claude")
	_ = os.MkdirAll(home, 0o700)
	_ = os.WriteFile(filepath.Join(h, ".claude.json"), []byte(mainJSON), 0o600)
	prof := filepath.Join(h, "prof")
	if err := SyncShared(prof, home); err != nil {
		t.Fatal(err)
	}
	w := readJSON(t, filepath.Join(prof, ".claude.json"))["projects"].(map[string]any)["/w"].(map[string]any)
	if _, ok := w["mcpServers"].(map[string]any)["dotwork"]; !ok {
		t.Fatal("every launch must bring ~/.claude.json's MCP servers into the profile")
	}
}

func TestSyncMCPCarriesFolderTrustNeverRevokes(t *testing.T) {
	// Claude ignores a folder's own settings (e.g. its .mcp.json approvals)
	// until the folder is trusted, and trust is kept per account.
	dir := t.TempDir()
	mainP := filepath.Join(dir, "main.json")
	prof := filepath.Join(dir, "prof")
	_ = os.MkdirAll(prof, 0o700)
	_ = os.WriteFile(mainP, []byte(`{"projects":{"/t":{"hasTrustDialogAccepted":true,"history":[1]},"/f":{"hasTrustDialogAccepted":false}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(prof, ".claude.json"), []byte(`{"projects":{"/f":{"hasTrustDialogAccepted":true}}}`), 0o600)
	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatal(err)
	}
	pr := readJSON(t, filepath.Join(prof, ".claude.json"))["projects"].(map[string]any)
	tp, ok := pr["/t"].(map[string]any)
	if !ok || tp["hasTrustDialogAccepted"] != true {
		t.Fatalf("a folder trusted normally must be trusted in the profile: %v", pr)
	}
	if _, leaked := tp["history"]; leaked {
		t.Fatal("only trust is copied, not the folder's history")
	}
	if pr["/f"].(map[string]any)["hasTrustDialogAccepted"] != true {
		t.Fatal("switcch must never un-trust a folder the profile trusted")
	}
}

func TestSyncMCPCarriesPreferencesNotAccountState(t *testing.T) {
	dir := t.TempDir()
	mainP := filepath.Join(dir, "main.json")
	prof := filepath.Join(dir, "prof")
	_ = os.MkdirAll(prof, 0o700)
	_ = os.WriteFile(mainP, []byte(`{"autoUpdates":false,"claudeInChromeDefaultEnabled":true,"editorMode":"vim","effortCalloutDismissed":true,
		"hasAvailableSubscription":false,"penguinModeOrgEnabled":false,"oauthAccount":{"emailAddress":"p@x.com"},"cachedFeatureFlags":{"a":1}}`), 0o600)
	_ = os.WriteFile(filepath.Join(prof, ".claude.json"), []byte(`{"penguinModeOrgEnabled":true,"oauthAccount":{"emailAddress":"w@x.com"}}`), 0o600)
	if err := SyncMCP(prof, mainP); err != nil {
		t.Fatal(err)
	}
	m := readJSON(t, filepath.Join(prof, ".claude.json"))
	if m["autoUpdates"] != false || m["claudeInChromeDefaultEnabled"] != true || m["editorMode"] != "vim" || m["effortCalloutDismissed"] != true {
		t.Fatalf("preferences must be carried: %v", m)
	}
	if m["penguinModeOrgEnabled"] != true || m["oauthAccount"].(map[string]any)["emailAddress"] != "w@x.com" {
		t.Fatalf("account/org state must stay the profile's own: %v", m)
	}
	if _, ok := m["hasAvailableSubscription"]; ok {
		t.Fatal("account-specific keys must not be copied")
	}
	if _, ok := m["cachedFeatureFlags"]; ok {
		t.Fatal("caches must not be copied")
	}
}
