package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/00mkp/switcch/internal/account"
	"github.com/00mkp/switcch/internal/launch"
)

// parseMCPList reads `claude mcp list` output ("name: target - ✔ Connected")
// into server name → short status.
func parseMCPList(out string) map[string]string {
	res := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, rest, ok := strings.Cut(line, ": ")
		if !ok || strings.TrimSpace(name) == "" {
			continue
		}
		i := strings.LastIndex(rest, " - ")
		if i < 0 {
			continue
		}
		st := rest[i+3:]
		switch {
		case strings.Contains(st, "Connected"):
			st = "ok"
		case strings.Contains(st, "Needs authentication"):
			st = "needs login"
		case strings.Contains(st, "Pending approval"):
			st = "needs approval"
		case strings.Contains(st, "Disabled"):
			st = "off here"
		case strings.Contains(st, "Failed"):
			st = "failed"
		default:
			st = strings.ToLower(strings.TrimSpace(strings.TrimLeft(st, "✔✗!⏸⊘ ")))
		}
		res[strings.TrimSpace(name)] = st
	}
	return res
}

// renderMCPTable lays out one column per setup (normal claude, then each
// account): every server any of them sees, its status, and MISSING where a
// setup lacks it. errs[i] != "" means that column couldn't be listed.
func renderMCPTable(cols []string, lists []map[string]string, errs []string) string {
	seen := map[string]bool{}
	for _, l := range lists {
		for n := range l {
			seen[n] = true
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	w0 := len("server")
	for _, n := range names {
		w0 = max(w0, len(n))
	}
	const cw = 16
	var b strings.Builder
	fmt.Fprintf(&b, "%-*s", w0+2, "server")
	for _, c := range cols {
		fmt.Fprintf(&b, "%-*s", cw, c)
	}
	b.WriteString("\n")
	for _, n := range names {
		fmt.Fprintf(&b, "%-*s", w0+2, n)
		for i := range cols {
			cell := lists[i][n]
			switch {
			case errs[i] != "":
				cell = "?"
			case cell == "":
				cell = "MISSING"
			}
			fmt.Fprintf(&b, "%-*s", cw, cell)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
	gaps := false
	for i, c := range cols {
		if errs[i] != "" {
			fmt.Fprintf(&b, "%s: couldn't list servers (%s)\n", c, errs[i])
			continue
		}
		if i == 0 || errs[0] != "" {
			continue
		}
		// What matters for moving chats: what this account lacks that the
		// first column (your normal setup) has.
		var lacks []string
		for _, n := range names {
			if lists[0][n] != "" && lists[i][n] == "" {
				lacks = append(lacks, n)
			}
		}
		if len(lacks) == 0 {
			fmt.Fprintf(&b, "%s has everything %s has.\n", c, cols[0])
			continue
		}
		gaps = true
		fmt.Fprintf(&b, "%s lacks %d that %s has: %s\n", c, len(lacks), cols[0], strings.Join(lacks, ", "))
	}
	if gaps {
		b.WriteString("claude.ai connectors belong to the account itself: connect them at claude.ai or in the\nClaude app (Settings → Connectors) while logged in as that account.\n")
	}
	b.WriteString("\"needs login\": start a chat on that account and log in with /mcp.\n")
	return b.String()
}

// mcpListFn runs `claude mcp list` in dir with env (test seam).
var mcpListFn = func(dir string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "mcp", "list")
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// runMCP compares the MCP servers and connectors normal `claude` sees in the
// current folder with what each account's switcch profile sees.
func runMCP(accts []account.Account) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	cols := []string{"normal claude"}
	var normal []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			normal = append(normal, e)
		}
	}
	envs := [][]string{normal}
	errs := []string{""}
	for _, a := range accts {
		cols = append(cols, cmp(a.Alias, a.Email))
		_, env, err := launch.Prepare(a) // also brings the shared config + MCP sync up to date
		envs = append(envs, env)
		if err != nil {
			errs = append(errs, shortErr(err))
		} else {
			errs = append(errs, "")
		}
	}
	fmt.Printf("Checking MCP servers and connectors as seen from %s …\n\n", dir)
	lists := make([]map[string]string, len(cols))
	var wg sync.WaitGroup
	for i := range cols {
		lists[i] = map[string]string{}
		if errs[i] != "" {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out, err := mcpListFn(dir, envs[i])
			if err != nil && strings.TrimSpace(out) == "" {
				errs[i] = shortErr(err)
				return
			}
			lists[i] = parseMCPList(out)
		}(i)
	}
	wg.Wait()
	fmt.Print(renderMCPTable(cols, lists, errs))
	return nil
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
