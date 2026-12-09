// Package state persists which issues the worker has claimed, so that the
// concurrency limit survives restarts.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
)

// Claim is an issue the worker moved to in_progress and started a session for.
type Claim struct {
	ItemID     string    `json:"item_id"`
	IssueRef   string    `json:"issue"`
	URL        string    `json:"url"`
	Dispatcher string    `json:"dispatcher"`
	SessionID  string    `json:"session_id,omitempty"`
	Trackable  bool      `json:"trackable,omitempty"`
	ClaimedAt  time.Time `json:"claimed_at"`
}

type file struct {
	Version int               `json:"version"`
	Project string            `json:"project"`
	Claims  map[string]*Claim `json:"claims"`
}

// Store is a JSON file of claims keyed by project item id.
type Store struct {
	mu      sync.Mutex
	path    string
	project string
	claims  map[string]*Claim
}

// DefaultPath returns the per-user state file for a project.
func DefaultPath(host, owner string, number int) (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%s/%s/%d", host, owner, number)
	sum := sha256.Sum256([]byte(key))
	name := fmt.Sprintf("%s-%d-%s.json", sanitize(owner), number, hex.EncodeToString(sum[:4]))
	return filepath.Join(dir, name), nil
}

func stateDir() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "t3aw"), nil
	}
	if runtime.GOOS == "linux" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".local", "state", "t3aw"), nil
	}
	// macOS: ~/Library/Application Support, Windows: %AppData%
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "t3aw"), nil
}

func sanitize(s string) string {
	b := []rune{}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b = append(b, r)
		} else {
			b = append(b, '_')
		}
	}
	return string(b)
}

// Open loads the store at path, creating an empty one if it does not exist.
func Open(path, project string) (*Store, error) {
	s := &Store{path: path, project: project, claims: map[string]*Claim{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("state file %s is corrupt: %w (delete it to start fresh)", path, err)
	}
	if f.Project != "" && f.Project != project {
		return nil, fmt.Errorf("state file %s belongs to project %s, not %s", path, f.Project, project)
	}
	if f.Claims != nil {
		s.claims = f.Claims
	}
	return s, nil
}

// Path returns the file path.
func (s *Store) Path() string { return s.path }

// Claims returns all claims ordered by claim time.
func (s *Store) Claims() []*Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Claim, 0, len(s.claims))
	for _, c := range s.claims {
		cp := *c
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimedAt.Before(out[j].ClaimedAt) })
	return out
}

// Has reports whether an item is claimed.
func (s *Store) Has(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.claims[itemID]
	return ok
}

// Len returns the number of claims.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.claims)
}

// Put adds or replaces a claim and saves the file.
func (s *Store) Put(c *Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *c
	s.claims[c.ItemID] = &cp
	return s.saveLocked()
}

// Delete removes a claim and saves the file.
func (s *Store) Delete(itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.claims[itemID]; !ok {
		return nil
	}
	delete(s.claims, itemID)
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(file{Version: 1, Project: s.project, Claims: s.claims}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*.json")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}
