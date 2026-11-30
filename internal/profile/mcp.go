package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
)

// projectMCPKeys are the per-project MCP settings Claude Code keeps in
// .claude.json besides the servers themselves: its on/off choices (e.g. a
// claude.ai connector disabled for one folder).
var projectMCPKeys = []string{
	"disabledMcpServers", "enabledMcpServers",
	"disabledMcpjsonServers", "enabledMcpjsonServers", "enableAllProjectMcpServers",
}

// preferenceKeys are the user preferences Claude Code keeps at the top level of
// .claude.json, copied into every account so each behaves the same. Only
// preferences and dismissed one-time prompts — never identity, subscription,
// org or cache state, which belong to each account.
var preferenceKeys = []string{
	"autoUpdates", "autoUpdatesProtectedForNative", "editorMode", "theme", "verbose",
	"preferredNotifChannel", "messageIdleNotifThresholdMs", "autoConnectIde",
	"autoInstallIdeExtension", "diffTool", "claudeInChromeDefaultEnabled",
	"hasCompletedClaudeInChromeOnboarding", "diffSidebarOpen", "showSpinnerTree",
	"leftArrowOpensAgents", "optionAsMetaKeyInstalled", "shiftEnterKeyBindingInstalled",
	"hasCompletedOnboarding", "hasIdeAutoConnectDialogBeenShown",
	"effortCalloutDismissed", "effortCalloutV2Dismissed", "hasSeenStashHint",
	"hasSeenTasksHint", "remoteDialogSeen",
}

// mcpManifest records what SyncMCP put in a profile, so a server or setting
// later removed from ~/.claude.json is removed from the profile too, while
// servers added inside the profile itself are left alone.
type mcpManifest struct {
	User     []string                 `json:"user"`
	Projects map[string]projectSynced `json:"projects"`
}

type projectSynced struct {
	Servers []string `json:"servers"`
	Keys    []string `json:"keys"`
}

type obj = map[string]json.RawMessage

// SyncMCP copies the MCP configuration from mainPath (~/.claude.json, the
// file plain `claude mcp add` writes) into the profile's own .claude.json:
// user-scope servers, each project's servers and MCP on/off settings, folder
// trust (only ever granted, never revoked), and user preferences (preferenceKeys).
// ~/.claude.json is the source of truth for everything it defines and is only
// ever read. Nothing else in the profile file (its account identity, history,
// trust state) is touched. A missing ~/.claude.json, or an unreadable file on
// either side, means nothing is changed.
func SyncMCP(profileDir, mainPath string) error {
	mb, err := os.ReadFile(mainPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var main obj
	if json.Unmarshal(mb, &main) != nil {
		return nil
	}
	userSrv := objAt(main, "mcpServers")
	mainProjects := map[string]obj{}
	for p, raw := range objAt(main, "projects") {
		var po obj
		if json.Unmarshal(raw, &po) == nil && po != nil {
			mainProjects[p] = po
		}
	}

	path := filepath.Join(profileDir, ".claude.json")
	manPath := filepath.Join(profileDir, ".switcch-mcp.json")
	var man mcpManifest
	if b, err := os.ReadFile(manPath); err == nil {
		_ = json.Unmarshal(b, &man)
	}

	for range 3 {
		pb, err := os.ReadFile(path)
		prof := obj{}
		switch {
		case errors.Is(err, os.ErrNotExist):
			if len(userSrv) == 0 && !anyProjectMCP(mainProjects) && !anyPreference(main) {
				return nil // nothing to sync: don't create a profile file
			}
			pb = nil
		case err != nil:
			return err
		default:
			if json.Unmarshal(pb, &prof) != nil || prof == nil {
				return nil // never overwrite a file we can't parse
			}
		}

		for _, k := range preferenceKeys {
			if v, ok := main[k]; ok {
				prof[k] = v
			}
		}
		next := mcpManifest{Projects: map[string]projectSynced{}}
		ps, synced := mergeServers(objAt(prof, "mcpServers"), userSrv, man.User)
		setObj(prof, "mcpServers", ps)
		next.User = synced

		projects := objAt(prof, "projects")
		for p, mp := range mainProjects {
			old := man.Projects[p]
			mainSrv := objAt(mp, "mcpServers")
			hasKeys := false
			for _, k := range projectMCPKeys {
				if _, ok := mp[k]; ok {
					hasKeys = true
				}
			}
			trusted := string(mp["hasTrustDialogAccepted"]) == "true"
			if len(mainSrv) == 0 && !hasKeys && !trusted && len(old.Servers) == 0 && len(old.Keys) == 0 {
				continue // nothing to carry for this project: leave it alone
			}
			po := objAt(projects, p)
			// Claude ignores a folder's own settings (its .mcp.json approvals,
			// hooks) until the folder is trusted, and trust is per account: a
			// folder trusted normally is trusted here too. Never revoked.
			if trusted {
				po["hasTrustDialogAccepted"] = json.RawMessage("true")
			}
			srv, syncedSrv := mergeServers(objAt(po, "mcpServers"), mainSrv, old.Servers)
			setObj(po, "mcpServers", srv)
			var keys []string
			for _, k := range projectMCPKeys {
				if v, ok := mp[k]; ok {
					po[k] = v
					keys = append(keys, k)
				} else if contains(old.Keys, k) {
					delete(po, k)
				}
			}
			setObj(projects, p, po)
			if len(syncedSrv) > 0 || len(keys) > 0 {
				next.Projects[p] = projectSynced{Servers: syncedSrv, Keys: keys}
			}
		}
		// Projects ~/.claude.json no longer has: drop what we put there.
		for p, old := range man.Projects {
			if _, ok := mainProjects[p]; ok {
				continue
			}
			po := objAt(projects, p)
			srv, _ := mergeServers(objAt(po, "mcpServers"), nil, old.Servers)
			setObj(po, "mcpServers", srv)
			for _, k := range old.Keys {
				delete(po, k)
			}
			setObj(projects, p, po)
		}
		setObj(prof, "projects", projects)

		out, err := json.MarshalIndent(prof, "", "  ")
		if err != nil {
			return err
		}
		if bytes.Equal(out, pb) {
			return writeManifest(manPath, next)
		}
		// A Claude running on this profile may have saved meanwhile: redo the
		// merge on its version rather than overwrite it.
		if now, err := os.ReadFile(path); (err == nil && !bytes.Equal(now, pb)) || (err != nil && pb != nil) {
			continue
		}
		if err := atomicWrite(path, out, 0o600); err != nil {
			return err
		}
		return writeManifest(manPath, next)
	}
	return nil // kept changing: it is retried on the next launch
}

// mergeServers returns cur with every server in src set (src wins), minus the
// servers synced last time that src no longer has; servers only cur has (added
// inside the profile) stay. It also returns the names now synced.
func mergeServers(cur, src obj, prevSynced []string) (obj, []string) {
	if cur == nil {
		cur = obj{}
	}
	for _, n := range prevSynced {
		if _, ok := src[n]; !ok {
			delete(cur, n)
		}
	}
	names := make([]string, 0, len(src))
	for n, v := range src {
		cur[n] = v
		names = append(names, n)
	}
	sort.Strings(names)
	return cur, names
}

func anyPreference(main obj) bool {
	for _, k := range preferenceKeys {
		if _, ok := main[k]; ok {
			return true
		}
	}
	return false
}

func anyProjectMCP(projects map[string]obj) bool {
	for _, p := range projects {
		if string(p["hasTrustDialogAccepted"]) == "true" {
			return true
		}
		if len(objAt(p, "mcpServers")) > 0 {
			return true
		}
		for _, k := range projectMCPKeys {
			if _, ok := p[k]; ok {
				return true
			}
		}
	}
	return false
}

func objAt(o obj, key string) obj {
	var out obj
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &out)
	}
	if out == nil {
		out = obj{}
	}
	return out
}

// setObj stores v under key; an empty v is only written where the key existed.
func setObj(o obj, key string, v obj) {
	if len(v) == 0 {
		if _, had := o[key]; had {
			o[key] = json.RawMessage("{}")
		}
		return
	}
	b, _ := json.Marshal(v)
	o[key] = b
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func writeManifest(p string, m mcpManifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(p, b, 0o600)
}
