package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "state.json")
	s, err := Open(path, "/repo/agentic-worker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.Put(&Claim{ItemID: "b", IssueRef: "acme/app#2", ClaimedAt: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(&Claim{ItemID: "a", IssueRef: "acme/app#1", ClaimedAt: now, SessionID: "th"}); err != nil {
		t.Fatal(err)
	}
	re, err := Open(path, "/repo/agentic-worker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	claims := re.Claims()
	if len(claims) != 2 || claims[0].ItemID != "a" || claims[0].SessionID != "th" {
		t.Fatalf("claims = %+v", claims)
	}
	if !re.Has("b") || re.Len() != 2 {
		t.Error("Has/Len wrong")
	}
	if err := re.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if err := re.Delete("missing"); err != nil {
		t.Fatal(err)
	}
	if re.Has("a") {
		t.Error("delete failed")
	}
}

func TestLegacyFileIsGitHub(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := `{"version":1,"project":"https://github.com/orgs/acme/projects/1",
		"claims":{"PVTI_a":{"item_id":"PVTI_a","issue":"acme/app#1","dispatcher":"cli","session_id":"th","trackable":true,"claimed_at":"2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, "/repo/agentic-worker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := s.Claims()
	if len(c) != 1 || c[0].TrackerName() != "github" || c[0].SessionID != "th" {
		t.Fatalf("claims = %+v", c)
	}
	if err := s.Put(&Claim{ItemID: "jira:1", Tracker: "jira"}); err != nil {
		t.Fatal(err)
	}
	re, _ := Open(path, "/repo/agentic-worker.yaml")
	trackers := map[string]string{}
	for _, c := range re.Claims() {
		trackers[c.ItemID] = c.TrackerName()
	}
	if trackers["PVTI_a"] != "github" || trackers["jira:1"] != "jira" {
		t.Errorf("trackers = %v", trackers)
	}
}

func TestReleaseRemembersSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Put(&Claim{ItemID: "a", SessionID: "th-a", Trackable: true})
	_ = s.Put(&Claim{ItemID: "b", SessionID: "th-b"})
	_ = s.Put(&Claim{ItemID: "c"})
	if err := s.Release("a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Release("b"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("c"); err != nil { // never started: nothing to remember
		t.Fatal(err)
	}
	if s.Len() != 0 {
		t.Errorf("released claims must not count, len = %d", s.Len())
	}
	re, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	if prev, ok := re.Previous("github", "a"); !ok || prev.SessionID != "th-a" || !prev.Trackable {
		t.Errorf("previous(a) = %+v, %v", prev, ok)
	}
	if _, ok := re.Previous("github", "c"); ok {
		t.Error("a deleted claim must not be remembered")
	}
	if err := re.Forget("github", "b"); err != nil {
		t.Fatal(err)
	}
	if err := re.MarkSettled("github", "a"); err != nil {
		t.Fatal(err)
	}
	re, _ = Open(path, "p")
	if prev := re.PreviousOf("github"); len(prev) != 1 || prev[0].ItemID != "a" || !prev[0].Settled {
		t.Errorf("previous = %+v, want only a, settled", prev)
	}
}

func TestPreviousPerWorkflow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	// The main workflow keys its previous sessions by item id, as versions
	// before workflows did, so they can read each other's files.
	legacy := `{"version": 1, "claims": {}, "previous": {"a": {"item_id": "a", "tracker": "jira", "session_id": "th-a"}}}`
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	if prev, ok := s.Previous("jira", "a"); !ok || prev.SessionID != "th-a" {
		t.Fatalf("main previous = %+v, %v", prev, ok)
	}
	// The review of a keeps its own session; the build session stays.
	_ = s.Put(&Claim{ItemID: "a", Tracker: "jira/review", SessionID: "th-r"})
	if err := s.Release("a"); err != nil {
		t.Fatal(err)
	}
	if prev, _ := s.Previous("jira", "a"); prev.SessionID != "th-a" {
		t.Errorf("build session = %+v", prev)
	}
	if prev, _ := s.Previous("jira/review", "a"); prev.SessionID != "th-r" {
		t.Errorf("review session = %+v", prev)
	}
	if err := s.Forget("jira/review", "a"); err != nil {
		t.Fatal(err)
	}
	if len(s.PreviousOf("jira/review")) != 0 || len(s.PreviousOf("jira")) != 1 {
		t.Error("forgetting the review session must keep the build session")
	}
}

func TestCorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, "p"); err == nil {
		t.Fatal("corrupt file must fail")
	}
}

func TestDefaultPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a, err := DefaultPath(filepath.Join("/repos", "my app", "agentic-worker.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := DefaultPath(filepath.Join("/repos", "other", "agentic-worker.yaml"))
	if a == b || !strings.HasPrefix(filepath.Base(a), "my_app-") {
		t.Errorf("paths: %s %s", a, b)
	}
	l1, err := LegacyGitHubPath("github.com", "acme corp", 1)
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := LegacyGitHubPath("github.com", "acme corp", 2)
	if l1 == l2 || !strings.Contains(filepath.Base(l1), "acme_corp-1-") {
		t.Errorf("legacy paths: %s %s", l1, l2)
	}
}

func TestMigrate(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "old.json"), filepath.Join(dir, "sub", "new.json")
	if copied, err := Migrate(from, to); copied || err != nil {
		t.Fatalf("nothing to migrate: %v %v", copied, err)
	}
	_ = os.WriteFile(from, []byte(`{"claims":{}}`), 0o644)
	if copied, err := Migrate(from, to); !copied || err != nil {
		t.Fatalf("migrate: %v %v", copied, err)
	}
	_ = os.WriteFile(from, []byte(`{"claims":{"x":{}}}`), 0o644)
	if copied, _ := Migrate(from, to); copied {
		t.Error("an existing state file must not be overwritten")
	}
	if raw, _ := os.ReadFile(to); string(raw) != `{"claims":{}}` {
		t.Errorf("new file = %s", raw)
	}
}
