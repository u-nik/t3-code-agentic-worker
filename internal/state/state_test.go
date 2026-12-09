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
	s, err := Open(path, "https://github.com/orgs/acme/projects/1")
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
	re, err := Open(path, "https://github.com/orgs/acme/projects/1")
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
	if _, err := Open(path, "https://github.com/orgs/other/projects/1"); err == nil || !strings.Contains(err.Error(), "belongs to project") {
		t.Errorf("project mismatch must fail, got %v", err)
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
	if prev, ok := re.Previous("a"); !ok || prev.SessionID != "th-a" || !prev.Trackable {
		t.Errorf("previous(a) = %+v, %v", prev, ok)
	}
	if _, ok := re.Previous("c"); ok {
		t.Error("a deleted claim must not be remembered")
	}
	if err := re.Prune(func(id string) bool { return id == "a" }); err != nil {
		t.Fatal(err)
	}
	if _, ok := re.Previous("b"); ok {
		t.Error("prune must forget b")
	}
	if _, ok := re.Previous("a"); !ok {
		t.Error("prune must keep a")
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
	a, err := DefaultPath("github.com", "acme corp", 1)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := DefaultPath("github.com", "acme corp", 2)
	if a == b || !strings.Contains(filepath.Base(a), "acme_corp-1-") {
		t.Errorf("paths: %s %s", a, b)
	}
}
