package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrNoAccount is returned when no registered account matches a reference.
var ErrNoAccount = errors.New("account: no matching account")

// Store is the set of registered accounts, backed by a JSON state file.
type Store struct {
	path     string
	Accounts []Account `json:"accounts"`
}

// Path is the account registry's location.
func Path() (string, error) { return statePath() }

// statePath is ${XDG_CONFIG_HOME:-~/.config}/switcch/state.json.
func statePath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "switcch", "state.json"), nil
}

// Load reads the state file, returning an empty store if it does not exist.
func Load() (*Store, error) {
	p, err := statePath()
	if err != nil {
		return nil, err
	}
	s := &Store{path: p}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("account: load: %w", err)
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("account: parse state: %w", err)
	}
	return s, nil
}

// Add registers a, assigning it the next free slot, and returns the stored copy.
func (s *Store) Add(a Account) (Account, error) {
	max := 0
	for _, x := range s.Accounts {
		if x.Slot > max {
			max = x.Slot
		}
	}
	a.Slot = max + 1
	s.Accounts = append(s.Accounts, a)
	return a, nil
}

// List returns the registered accounts.
func (s *Store) List() []Account { return s.Accounts }

// Resolve finds an account by slot number, email (case-insensitive), or alias.
func (s *Store) Resolve(ref string) (Account, error) {
	if n, err := strconv.Atoi(ref); err == nil {
		for _, a := range s.Accounts {
			if a.Slot == n {
				return a, nil
			}
		}
	}
	for _, a := range s.Accounts {
		if strings.EqualFold(a.Email, ref) || (a.Alias != "" && a.Alias == ref) {
			return a, nil
		}
	}
	return Account{}, ErrNoAccount
}

// Remove deletes the account matching ref.
func (s *Store) Remove(ref string) error {
	a, err := s.Resolve(ref)
	if err != nil {
		return err
	}
	out := s.Accounts[:0]
	for _, x := range s.Accounts {
		if x.Slot != a.Slot {
			x.Fallback = withoutSlot(x.Fallback, a.Slot)
			out = append(out, x)
		}
	}
	s.Accounts = out
	return nil
}

func withoutSlot(slots []int, drop int) []int {
	var out []int
	for _, s := range slots {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

// SetFallback sets ref's ordered fallback list (nil/empty clears it). Each entry
// must resolve to a different registered account.
func (s *Store) SetFallback(ref string, refs []string) error {
	a, err := s.Resolve(ref)
	if err != nil {
		return err
	}
	var slots []int
	for _, r := range refs {
		f, err := s.Resolve(r)
		if err != nil {
			return fmt.Errorf("fallback %q: %w", r, err)
		}
		if f.Slot == a.Slot {
			return fmt.Errorf("account %q cannot fall back to itself", ref)
		}
		slots = append(slots, f.Slot)
	}
	for i := range s.Accounts {
		if s.Accounts[i].Slot == a.Slot {
			s.Accounts[i].Fallback = slots
		}
	}
	return nil
}

// SetLimit sets ref's own usage line (1–100); 0 clears it (global threshold).
func (s *Store) SetLimit(ref string, pct float64) error {
	if pct < 0 || pct > 100 {
		return fmt.Errorf("limit must be between 1 and 100 (or --clear), got %v", pct)
	}
	a, err := s.Resolve(ref)
	if err != nil {
		return err
	}
	for i := range s.Accounts {
		if s.Accounts[i].Slot == a.Slot {
			s.Accounts[i].Limit = pct
		}
	}
	return nil
}

// SetLimitRules sets any of ref's limit (1–100), prepare (0–50 points) and
// overrun ("off" or 0–50 points); nil leaves that one unchanged.
func (s *Store) SetLimitRules(ref string, limit, prepare *float64, overrun *string) error {
	if limit != nil {
		if err := s.SetLimit(ref, *limit); err != nil {
			return err
		}
	}
	if prepare != nil && !(*prepare >= 0 && *prepare <= 50) {
		return fmt.Errorf("prepare must be from 0 to 50 points, got %v", *prepare)
	}
	if overrun != nil && *overrun != "off" {
		if n, err := strconv.ParseFloat(*overrun, 64); err != nil || !(n >= 0 && n <= 50) {
			return fmt.Errorf("overrun must be off or from 0 to 50 points, got %q", *overrun)
		}
	}
	a, err := s.Resolve(ref)
	if err != nil {
		return err
	}
	for i := range s.Accounts {
		if s.Accounts[i].Slot == a.Slot {
			if prepare != nil {
				p := *prepare
				s.Accounts[i].Prepare = &p
			}
			if overrun != nil {
				s.Accounts[i].Overrun = *overrun
			}
		}
	}
	return nil
}

// ClearLimit drops ref's limit and its prepare/overrun overrides.
func (s *Store) ClearLimit(ref string) error {
	a, err := s.Resolve(ref)
	if err != nil {
		return err
	}
	for i := range s.Accounts {
		if s.Accounts[i].Slot == a.Slot {
			s.Accounts[i].Limit, s.Accounts[i].Prepare, s.Accounts[i].Overrun = 0, nil, ""
		}
	}
	return nil
}

// Pool is the ordered account list a session on a uses: a, then a's own
// fallback list (no transitive chaining; vanished slots are skipped).
func (s *Store) Pool(a Account) []Account {
	pool := []Account{a}
	for _, slot := range a.Fallback {
		for _, x := range s.Accounts {
			if x.Slot == slot {
				pool = append(pool, x)
			}
		}
	}
	return pool
}

// Save writes the state file atomically at mode 0600.
func (s *Store) Save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
