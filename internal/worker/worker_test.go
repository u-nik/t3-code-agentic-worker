package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
)

var optionIDs = map[string]string{"Ready": "o-ready", "In Progress": "o-prog", "Needs Info": "o-q", "In Review": "o-rev", "Blocked": "o-fail", "Backlog": "o-back"}

func project() *github.Project {
	p := &github.Project{ID: "PVT", Host: "github.com", Owner: "acme", Number: 1, Title: "Board", URL: "https://github.com/orgs/acme/projects/1",
		StatusField: github.Field{ID: "FIELD", Name: "Status"}}
	for _, n := range []string{"Backlog", "Ready", "In Progress", "Needs Info", "In Review", "Blocked"} {
		p.StatusField.Options = append(p.StatusField.Options, github.Option{ID: optionIDs[n], Name: n})
	}
	return p
}

type fakeBoard struct {
	mu      sync.Mutex
	items   []github.Item
	sets    []string // itemID=status
	failSet map[string]bool
}

func (b *fakeBoard) Items(context.Context, *github.Project) ([]github.Item, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]github.Item(nil), b.items...), nil
}

func (b *fakeBoard) IssueBody(context.Context, string) (string, error) { return "body", nil }

func (b *fakeBoard) SetStatus(_ context.Context, _ *github.Project, itemID, optionID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failSet[itemID] {
		return errors.New("boom")
	}
	name := ""
	for n, id := range optionIDs {
		if id == optionID {
			name = n
		}
	}
	b.sets = append(b.sets, itemID+"="+name)
	for i := range b.items {
		if b.items[i].ID == itemID {
			b.items[i].Status = name
		}
	}
	return nil
}

func (b *fakeBoard) setStatus(itemID, status string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.items {
		if b.items[i].ID == itemID {
			b.items[i].Status = status
		}
	}
}

type fakeDispatcher struct {
	reqs     []dispatch.Request
	attempts int
	err      error        // returned for failing issues; default "dispatch failed"
	fail     map[int]bool // issue number -> fail
	trackOK  bool
	sessions map[string]dispatch.SessionState
}

func (d *fakeDispatcher) Name() string { return "fake" }

func (d *fakeDispatcher) Dispatch(_ context.Context, req dispatch.Request) (dispatch.Session, error) {
	d.attempts++
	num := req.Data["issue"].(map[string]any)["number"].(int)
	if d.fail[num] {
		if d.err != nil {
			return dispatch.Session{}, d.err
		}
		return dispatch.Session{}, errors.New("dispatch failed")
	}
	d.reqs = append(d.reqs, req)
	return dispatch.Session{ID: "s-" + req.Data["issue"].(map[string]any)["item_id"].(string), Trackable: d.trackOK}, nil
}

type trackingDispatcher struct{ *fakeDispatcher }

func (d trackingDispatcher) SessionState(_ context.Context, id string) (dispatch.SessionState, error) {
	if s, ok := d.sessions[id]; ok {
		return s, nil
	}
	return dispatch.SessionState{Status: "running", Active: true}, nil
}

func issue(id string, num int, status string, labels ...string) github.Item {
	return github.Item{ID: id, Status: status, Issue: &github.Issue{
		NodeID: "I_" + id, Number: num, Title: "Issue " + id, URL: "u", State: "OPEN",
		Repository: "acme/app", RepoOwner: "acme", RepoName: "app", Labels: labels,
	}}
}

func newWorker(t *testing.T, cfgYAML string, board *fakeBoard, d dispatch.Dispatcher) *Worker {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	base := `
github: {owner: acme, project: 1}
statuses: {ready: Ready, in_progress: In Progress, question: Needs Info, review: In Review, failed: Blocked}
`
	if err := writeFile(path, base+cfgYAML); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(dir, "state.json"), "p")
	if err != nil {
		t.Fatal(err)
	}
	w := &Worker{
		Config: cfg, Project: project(), Board: board, Dispatcher: d, State: st,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Info: prompt.Worker{Name: "t3aw", Version: "test"},
	}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestConcurrencyAndBoardOrder(t *testing.T) {
	board := &fakeBoard{items: []github.Item{
		issue("a", 1, "Backlog"),
		issue("b", 2, "Ready"),
		issue("c", 3, "Ready"),
		issue("d", 4, "Ready"),
		issue("e", 5, "In Progress"), // started by a human: does not count
	}}
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 2\n", board, d)

	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#2", "acme/app#3"}) || res.Running != 2 {
		t.Fatalf("started %v running %d", res.Started, res.Running)
	}
	if !reflect.DeepEqual(board.sets, []string{"b=In Progress", "c=In Progress"}) {
		t.Errorf("sets = %v", board.sets)
	}
	if !strings.Contains(d.reqs[0].Prompt, "Issue b") || d.reqs[0].Title != "#2 Issue b" {
		t.Errorf("request = %+v", d.reqs[0])
	}

	// Full: nothing new starts.
	res, _ = w.Tick(context.Background())
	if len(res.Started) != 0 || res.Running != 2 {
		t.Fatalf("expected no new session, got %+v", res)
	}

	// The agent asks a question on #2: slot frees up, #4 starts.
	board.setStatus("b", "Needs Info")
	res, _ = w.Tick(context.Background())
	if !reflect.DeepEqual(res.Released, []string{"acme/app#2"}) || !reflect.DeepEqual(res.Started, []string{"acme/app#4"}) {
		t.Fatalf("released %v started %v", res.Released, res.Started)
	}

	// A human answers and moves #2 back to Ready; it is picked up again once a slot is free.
	board.setStatus("b", "Ready")
	board.setStatus("c", "In Review")
	res, _ = w.Tick(context.Background())
	if !reflect.DeepEqual(res.Started, []string{"acme/app#2"}) {
		t.Fatalf("started %v", res.Started)
	}
}

func TestFilters(t *testing.T) {
	board := &fakeBoard{items: []github.Item{
		issue("a", 1, "Ready", "question"),
		issue("b", 2, "Ready", "agent"),
		issue("c", 3, "Ready"),
		{ID: "draft", Status: "Ready"}, // draft issue / PR
	}}
	closed := issue("d", 4, "Ready", "agent")
	closed.Issue.State = "CLOSED"
	other := issue("e", 5, "Ready", "agent")
	other.Issue.Repository = "acme/other"
	board.items = append(board.items, closed, other)

	w := newWorker(t, "concurrency: 5\nfilters: {repositories: [ACME/app], labels: [agent], exclude_labels: [question]}\n", board, &fakeDispatcher{})
	got := w.Candidates(board.items)
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("candidates = %+v", got)
	}
}

func TestDispatchFailureRevertsStatus(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{fail: map[int]bool{1: true}}
	w := newWorker(t, "concurrency: 1\n", board, d)
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Failed, []string{"acme/app#1"}) || !reflect.DeepEqual(res.Started, []string{"acme/app#2"}) {
		t.Fatalf("failed %v started %v", res.Failed, res.Started)
	}
	if !reflect.DeepEqual(board.sets, []string{"a=In Progress", "a=Ready", "b=In Progress"}) {
		t.Errorf("sets = %v", board.sets)
	}
	if w.State.Has("a") || !w.State.Has("b") {
		t.Error("state must only hold the started issue")
	}
}

func TestClaimFailureSkipsIssue(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}, failSet: map[string]bool{"a": true}}
	d := &fakeDispatcher{}
	w := newWorker(t, "", board, d)
	res, _ := w.Tick(context.Background())
	if len(res.Failed) != 1 || len(d.reqs) != 0 || w.State.Len() != 0 {
		t.Fatalf("res %+v reqs %d", res, len(d.reqs))
	}
}

func TestTrackedSessionEnded(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "", board, d)
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.sessions["s-a"] = dispatch.SessionState{Status: "completed", Active: false}
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) {
		t.Fatalf("released %v", res.Released)
	}
	if last := board.sets[len(board.sets)-1]; last != "a=Blocked" {
		t.Errorf("issue must move to the failed status, sets = %v", board.sets)
	}
}

func TestStaleAndRemoved(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	w := newWorker(t, "concurrency: 2\nstale_after: 1h\n", board, &fakeDispatcher{})
	now := time.Now()
	w.Now = func() time.Time { return now }
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	board.mu.Lock()
	board.items = board.items[:1] // b removed from the board
	board.mu.Unlock()
	w.Now = func() time.Time { return now.Add(2 * time.Hour) }
	res, _ := w.Tick(context.Background())
	if len(res.Released) != 2 {
		t.Fatalf("released %v", res.Released)
	}
	if st := board.items[0].Status; st != "In Progress" {
		t.Errorf("stale issue must stay in progress, got %s", st)
	}
}

func TestDryRun(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 1\n", board, d)
	w.DryRun = true
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.WouldStart, []string{"acme/app#1"}) || len(board.sets) != 0 || len(d.reqs) != 0 {
		t.Fatalf("dry run changed something: %+v %v", res, board.sets)
	}
}

func TestUnknownStatusFailsInit(t *testing.T) {
	_, err := Statuses(&config.Config{Statuses: map[string]string{"ready": "Todo"}}, project())
	if err == nil || !strings.Contains(err.Error(), `"Todo"`) || !strings.Contains(err.Error(), `"In Review"`) {
		t.Fatalf("got %v", err)
	}
}

func TestBadTemplateFailsInit(t *testing.T) {
	board := &fakeBoard{}
	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	_ = writeFile(path, "github: {owner: a, project: 1}\nstatuses: {ready: Ready, in_progress: In Progress, question: Needs Info}\nprompt: \"{{.status.review}}\"\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := state.Open(filepath.Join(dir, "s.json"), "p")
	w := &Worker{Config: cfg, Project: project(), Board: board, State: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := w.Init(); err == nil || !strings.Contains(err.Error(), "review") {
		t.Fatalf("expected template error, got %v", err)
	}
}

func TestConfigErrorStopsTick(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{fail: map[int]bool{1: true, 2: true}, err: &dispatch.ConfigError{Err: errors.New("no default model"), Hint: "set model"}}
	w := newWorker(t, "concurrency: 2\n", board, d)
	_, err := w.Tick(context.Background())
	if !dispatch.IsConfigError(err) || !strings.Contains(err.Error(), "stopping") {
		t.Fatalf("expected config error, got %v", err)
	}
	if d.attempts != 1 {
		t.Errorf("must stop after the first config error, attempts = %d", d.attempts)
	}
	if !reflect.DeepEqual(board.sets, []string{"a=In Progress", "a=Ready"}) {
		t.Errorf("sets = %v", board.sets)
	}
	// Run returns the error instead of polling forever.
	if err := w.Run(context.Background()); !dispatch.IsConfigError(err) {
		t.Errorf("Run must stop on config errors, got %v", err)
	}
}

func TestBackoffAfterFailure(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	d := &fakeDispatcher{fail: map[int]bool{1: true}}
	w := newWorker(t, "poll_interval: 60s\n", board, d)
	now := time.Now()
	w.Now = func() time.Time { return now }

	tick := func(at time.Duration) TickResult {
		w.Now = func() time.Time { return now.Add(at) }
		res, err := w.Tick(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	tick(0) // failure 1: wait 2m
	if res := tick(time.Minute); len(res.Failed) != 0 || res.Ready != 0 {
		t.Fatalf("must not retry during backoff: %+v", res)
	}
	tick(2 * time.Minute) // failure 2: wait 4m
	if res := tick(5 * time.Minute); len(res.Failed) != 0 {
		t.Fatalf("must still back off: %+v", res)
	}
	d.fail = nil
	if res := tick(6 * time.Minute); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("expected start after backoff: %+v", res)
	}
	if d.attempts != 3 {
		t.Errorf("attempts = %d", d.attempts)
	}
	if _, ok := w.backoff["a"]; ok {
		t.Error("backoff must be cleared after a successful start")
	}
	for i := 0; i < 10; i++ {
		w.recordFailure("x")
	}
	if wait := w.backoff["x"].until.Sub(w.now()); wait != maxBackoff {
		t.Errorf("backoff must be capped at %s, got %s", maxBackoff, wait)
	}
}

func TestReadyAgainContinuesPreviousSession(t *testing.T) {
	for _, trackable := range []bool{true, false} {
		board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
		d := trackingDispatcher{&fakeDispatcher{trackOK: trackable}}
		w := newWorker(t, "", board, d)
		if _, err := w.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if d.reqs[0].Previous != "" {
			t.Errorf("first start must not resume, got %q", d.reqs[0].Previous)
		}

		// The agent asks a question; a human answers and moves the issue back.
		board.setStatus("a", "Needs Info")
		if res, _ := w.Tick(context.Background()); len(res.Released) != 1 {
			t.Fatalf("released %v", res.Released)
		}
		board.setStatus("a", "Ready")
		if res, _ := w.Tick(context.Background()); len(res.Started) != 1 {
			t.Fatalf("started %v", res.Started)
		}
		want := ""
		if trackable {
			want = "s-a" // only a trackable session (a T3 thread) can continue
		}
		if got := d.reqs[1].Previous; got != want {
			t.Errorf("trackable=%v: previous = %q, want %q", trackable, got, want)
		}
		if !strings.Contains(d.reqs[1].ResumePrompt, "acme/app#1") || !strings.Contains(d.reqs[1].ResumePrompt, "`o-q`") {
			t.Errorf("resume prompt = %s", d.reqs[1].ResumePrompt)
		}
	}
}

func TestClosedIssueForgetsPreviousSession(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	w := newWorker(t, "concurrency: 2\n", board, &fakeDispatcher{trackOK: true})
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	board.mu.Lock()
	board.items[0].Issue.State = "CLOSED"
	board.items[1].Status = "In Review"
	board.mu.Unlock()
	if res, _ := w.Tick(context.Background()); len(res.Released) != 2 {
		t.Fatalf("released %v", res.Released)
	}
	if _, ok := w.State.Previous("a"); ok {
		t.Error("a closed issue must not keep its session")
	}
	if _, ok := w.State.Previous("b"); !ok {
		t.Error("an issue in review must keep its session for review feedback")
	}
}
