// Package state persists which work items the worker has claimed, so that
// the concurrency limit survives restarts, and the last session of each item
// per workflow, so that an item that comes back to a workflow's ready status
// continues in that session. One state file holds the items of all trackers
// of a configuration.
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
	"strings"
	"sync"
	"time"
)

// LegacyTracker is the tracker of claims written before t3aw supported more
// than one tracker.
const LegacyTracker = "github"

// Claim is a work item the worker moved to in_progress and started a session
// for.
type Claim struct {
	ItemID string `json:"item_id"`
	// Tracker is the tracker the item belongs to, or tracker/workflow for a
	// further workflow of the tracker (empty: LegacyTracker).
	Tracker    string    `json:"tracker,omitempty"`
	IssueRef   string    `json:"issue"`
	URL        string    `json:"url"`
	Dispatcher string    `json:"dispatcher"`
	SessionID  string    `json:"session_id,omitempty"`
	Trackable  bool      `json:"trackable,omitempty"`
	ClaimedAt  time.Time `json:"claimed_at"`
	// Settled is true when the thread of a released claim was settled in
	// T3 Code.
	Settled bool `json:"settled,omitempty"`
}

// TrackerName returns the tracker of the claim.
func (c *Claim) TrackerName() string {
	if c.Tracker == "" {
		return LegacyTracker
	}
	return c.Tracker
}

type file struct {
	Version int `json:"version"`
	// Config is the configuration file the state belongs to (informational;
	// files written by older versions have a project URL instead).
	Config   string            `json:"config,omitempty"`
	Claims   map[string]*Claim `json:"claims"`
	Previous map[string]*Claim `json:"previous,omitempty"`
}

// Store is a JSON file of claims keyed by item id.
type Store struct {
	mu       sync.Mutex
	path     string
	config   string
	claims   map[string]*Claim
	previous map[string]*Claim // released claims: the last session per item and workflow (see previousKey)
}

// previousKey keys a previous session by item for a tracker's main workflow,
// as before workflows, and by workflow and item for a further workflow.
func previousKey(tracker, itemID string) string {
	if !strings.Contains(tracker, "/") {
		return itemID
	}
	return tracker + " " + itemID
}

// DefaultPath returns the per-user state file of a configuration file.
func DefaultPath(configPath string) (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs))
	name := fmt.Sprintf("%s-%s.json", sanitize(filepath.Base(filepath.Dir(abs))), hex.EncodeToString(sum[:4]))
	return filepath.Join(dir, name), nil
}

// LegacyGitHubPath returns where t3aw kept the state of a GitHub project
// before it supported more than one tracker.
func LegacyGitHubPath(host, owner string, number int) (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%s/%s/%d", host, owner, number)
	sum := sha256.Sum256([]byte(key))
	name := fmt.Sprintf("%s-%d-%s.json", sanitize(owner), number, hex.EncodeToString(sum[:4]))
	return filepath.Join(dir, name), nil
}

// Migrate copies the state file from to the path to, unless to exists
// already or from does not exist. It reports whether it copied.
func Migrate(from, to string) (bool, error) {
	if _, err := os.Stat(to); err == nil || !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	raw, err := os.ReadFile(from)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(to, raw, 0o644)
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
// config names the configuration file the state belongs to.
func Open(path, config string) (*Store, error) {
	s := &Store{path: path, config: config, claims: map[string]*Claim{}, previous: map[string]*Claim{}}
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
	if f.Claims != nil {
		s.claims = f.Claims
	}
	if f.Previous != nil {
		s.previous = f.Previous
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

// Delete removes a claim and saves the file. Use it when no session was
// started; Release keeps the session for later.
func (s *Store) Delete(itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.claims[itemID]; !ok {
		return nil
	}
	delete(s.claims, itemID)
	return s.saveLocked()
}

// Release removes a claim and remembers it as the item's previous session
// in the claim's workflow.
func (s *Store) Release(itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.claims[itemID]
	if !ok {
		return nil
	}
	delete(s.claims, itemID)
	s.previous[previousKey(c.TrackerName(), itemID)] = c
	return s.saveLocked()
}

// Previous returns the last released claim of an item in a workflow
// (Claim.Tracker).
func (s *Store) Previous(tracker, itemID string) (*Claim, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.previous[previousKey(tracker, itemID)]
	if !ok {
		return nil, false
	}
	cp := *c
	return &cp, true
}

// PreviousOf returns the last released claims of all items of a workflow
// (Claim.Tracker), ordered by claim time.
func (s *Store) PreviousOf(tracker string) []*Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*Claim
	for _, c := range s.previous {
		if c.TrackerName() == tracker {
			cp := *c
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimedAt.Before(out[j].ClaimedAt) })
	return out
}

// Forget drops the previous session of an item in a workflow.
func (s *Store) Forget(tracker, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.previous, previousKey(tracker, itemID))
	return s.saveLocked()
}

// MarkSettled records that the thread of an item's previous session in a
// workflow was settled.
func (s *Store) MarkSettled(tracker, itemID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.previous[previousKey(tracker, itemID)]
	if !ok {
		return nil
	}
	c.Settled = true
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(file{Version: 1, Config: s.config, Claims: s.claims, Previous: s.previous}, "", "  ")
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
