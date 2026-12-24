package worker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
	"github.com/u-nik/t3-code-agentic-worker/internal/jira"
	"github.com/u-nik/t3-code-agentic-worker/internal/jira/jiratest"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

var optionIDs = map[string]string{"Ready": "o-ready", "In Progress": "o-prog", "Needs Info": "o-q", "In Review": "o-rev", "Blocked": "o-fail", "Backlog": "o-back", "Reviewing": "o-rvw", "Approved": "o-ok", "To Classify": "o-tc", "Classifying": "o-cl"}

func project() *github.Project {
	p := &github.Project{ID: "PVT", Host: "github.com", Owner: "acme", Number: 1, Title: "Board", URL: "https://github.com/orgs/acme/projects/1",
		StatusField: github.Field{ID: "FIELD", Name: "Status"}}
	for _, n := range []string{"Backlog", "Ready", "In Progress", "Needs Info", "To Classify", "Classifying", "In Review", "Blocked", "Reviewing", "Approved"} {
		p.StatusField.Options = append(p.StatusField.Options, github.Option{ID: optionIDs[n], Name: n})
	}
	return p
}

// fakeBoard is a GitHub project behind the real GitHub tracker plugin.
type fakeBoard struct {
	mu       sync.Mutex
	items    []github.Item
	sets     []string // itemID=status
	failSet  map[string]bool
	labelOps []string // nodeID+label, nodeID-label
	// rival is a label another worker adds whenever t3aw adds one, as if
	// both pinned the issue at the same time.
	rival string
	// blockedBy maps an issue's node id to the node ids of the issues it is
	// blocked by; only open ones count.
	blockedBy  map[string][]string
	blockerErr error
	// assignOps records added assignees: nodeID@login.
	assignOps []string
	// comments records added comments: nodeID: body.
	comments []string
	// noAssign makes GitHub skip the assignment silently, as it does for a
	// user without access to the repository.
	noAssign bool
	// afterItems runs once after the next Items call, to change the board
	// between the poll and the start of an item.
	afterItems func()
}

// viewer is the user of the fake token.
var viewer = github.Viewer{ID: "U_robot", Login: "robot"}

func (b *fakeBoard) Viewer(context.Context) (github.Viewer, error) { return viewer, nil }

func (b *fakeBoard) IssueAssignees(_ context.Context, nodeID string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if is := b.issue(nodeID); is != nil {
		return slices.Clone(is.Assignees), nil
	}
	return nil, errors.New("issue not found")
}

func (b *fakeBoard) AddAssignee(_ context.Context, nodeID, userID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if userID != viewer.ID {
		return errors.New("unknown user")
	}
	b.assignOps = append(b.assignOps, nodeID+"@"+viewer.Login)
	if is := b.issue(nodeID); is != nil && !b.noAssign && !slices.Contains(is.Assignees, viewer.Login) {
		is.Assignees = append(is.Assignees, viewer.Login)
	}
	return nil
}

func (b *fakeBoard) AddComment(_ context.Context, nodeID, body string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.comments = append(b.comments, nodeID+": "+body)
	return nil
}

// assign sets the assignees of an issue, as a human would.
func (b *fakeBoard) assign(nodeID string, logins ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.issue(nodeID).Assignees = logins
}

func (b *fakeBoard) Blockers(_ context.Context, nodeID string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.blockerErr != nil {
		return nil, b.blockerErr
	}
	var open []string
	for _, id := range b.blockedBy[nodeID] {
		if is := b.issue(id); is != nil && is.State == "OPEN" {
			open = append(open, is.Ref())
		}
	}
	return open, nil
}

func (b *fakeBoard) Items(context.Context, *github.Project) ([]github.Item, error) {
	if f := b.afterItems; f != nil {
		b.afterItems = nil
		defer f() // after the unlock
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]github.Item, len(b.items))
	for i, it := range b.items {
		cp := it
		if it.Issue != nil {
			is := *it.Issue
			is.Labels = slices.Clone(is.Labels)
			is.Assignees = slices.Clone(is.Assignees)
			cp.Issue = &is
		}
		out[i] = cp
	}
	return out, nil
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

func (b *fakeBoard) issue(nodeID string) *github.Issue {
	for _, it := range b.items {
		if it.Issue != nil && it.Issue.NodeID == nodeID {
			return it.Issue
		}
	}
	return nil
}

func (b *fakeBoard) IssueLabels(_ context.Context, nodeID string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if is := b.issue(nodeID); is != nil {
		return slices.Clone(is.Labels), nil
	}
	return nil, errors.New("issue not found")
}

func (b *fakeBoard) AddLabel(_ context.Context, is *github.Issue, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.labelOps = append(b.labelOps, is.NodeID+"+"+name)
	if it := b.issue(is.NodeID); it != nil {
		it.Labels = append(it.Labels, name)
		if b.rival != "" {
			it.Labels = append(it.Labels, b.rival)
		}
	}
	return nil
}

func (b *fakeBoard) RemoveLabel(_ context.Context, is *github.Issue, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.labelOps = append(b.labelOps, is.NodeID+"-"+name)
	if it := b.issue(is.NodeID); it != nil {
		it.Labels = slices.DeleteFunc(it.Labels, func(l string) bool { return l == name })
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

func (b *fakeBoard) update(f func(items []github.Item) []github.Item) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items = f(b.items)
}

type fakeDispatcher struct {
	mu       sync.Mutex
	reqs     []dispatch.Request
	attempts int
	err      error           // returned for failing items; default "dispatch failed"
	fail     map[string]bool // item ref -> fail
	trackOK  bool
	sessions map[string]dispatch.SessionState
	prefix   string // of the session ids
	settled  []string
	// settleErr is returned by Settle.
	settleErr error
}

func (d *fakeDispatcher) Name() string { return "fake" }

func ref(req dispatch.Request) string { return req.Data["issue"].(map[string]any)["ref"].(string) }

func (d *fakeDispatcher) Dispatch(_ context.Context, req dispatch.Request) (dispatch.Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.attempts++
	if d.fail[ref(req)] {
		if d.err != nil {
			return dispatch.Session{}, d.err
		}
		return dispatch.Session{}, errors.New("dispatch failed")
	}
	d.reqs = append(d.reqs, req)
	return dispatch.Session{ID: d.prefix + "s-" + ref(req), Trackable: d.trackOK}, nil
}

type trackingDispatcher struct{ *fakeDispatcher }

func (d trackingDispatcher) SessionState(_ context.Context, id string) (dispatch.SessionState, error) {
	if s, ok := d.sessions[id]; ok {
		return s, nil
	}
	return dispatch.SessionState{Status: "running", Active: true}, nil
}

func (d trackingDispatcher) Settle(ctx context.Context, id string) error {
	if s, _ := d.SessionState(ctx, id); s.Active {
		return dispatch.ErrSessionActive
	}
	if d.settleErr != nil {
		return d.settleErr
	}
	d.settled = append(d.settled, id)
	return nil
}

func issue(id string, num int, status string, labels ...string) github.Item {
	return github.Item{ID: id, Status: status, Issue: &github.Issue{
		NodeID: "I_" + id, Number: num, Title: "Issue " + id, URL: "u", State: "OPEN",
		Repository: "acme/app", RepoOwner: "acme", RepoName: "app", Labels: labels,
	}}
}

func jiraIssue(n int, status string) *jiratest.Issue {
	return &jiratest.Issue{ID: string(rune('0' + n)), Key: "TEAM-" + string(rune('0'+n)), Summary: "Work item", Status: status}
}

const baseConfig = `
statuses: {ready: Ready, in_progress: In Progress, question: Needs Info, review: In Review, failed: Blocked}
`

// newWorker builds a worker for the trackers present: board (GitHub) and/or
// jf (Jira). Every tracker uses the dispatcher d.
func newWorker(t *testing.T, cfgYAML string, board *fakeBoard, jf *jiratest.Fake, d dispatch.Dispatcher) *Worker {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	sections := ""
	if board != nil && !strings.Contains(cfgYAML, "github:") {
		sections += "github: {owner: acme, project: 1}\n"
	}
	if jf != nil && !strings.Contains(cfgYAML, "jira:") {
		sections += "jira: {project: TEAM}\n"
	}
	if err := writeFile(path, sections+baseConfig+cfgYAML); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(dir, "state.json"), path)
	if err != nil {
		t.Fatal(err)
	}
	w := &Worker{
		Config: cfg, State: st,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Info: prompt.Worker{Name: "t3aw", Version: "test"},
		ID: "w1",
	}
	for _, ts := range cfg.Trackers() {
		var tr tracker.Tracker
		switch ts.Tracker {
		case config.TrackerGitHub:
			var gh *github.Tracker
			if gh, err = github.NewTracker(board, project(), ts.Statuses); err == nil && ts.UsesAssignee() {
				err = gh.LoadUser(context.Background())
			}
			tr = gh
		case config.TrackerJira:
			tr, err = jira.Open(context.Background(), jira.Options{Project: cfg.Jira.Project, OrderBy: cfg.Jira.OrderBy, Statuses: ts.Statuses, Others: cfg.StatusNames(ts.Tracker), User: ts.UsesAssignee(), Run: jf.Run})
		}
		if err != nil {
			t.Fatal(err)
		}
		w.Sources = append(w.Sources, &Source{Tracker: tr, Settings: ts, Dispatcher: d})
	}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	return w
}

func items(t *testing.T, src *Source) []tracker.Item {
	t.Helper()
	its, err := src.Tracker.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return its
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
	w := newWorker(t, "concurrency: 2\n", board, nil, d)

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
	if !strings.Contains(d.reqs[0].Prompt, "Issue b") || d.reqs[0].Title != "#2 Issue b" || d.reqs[0].Data["tracker"] != "github" {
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

	w := newWorker(t, "concurrency: 5\nfilters: {repositories: [ACME/app], labels: [agent], exclude_labels: [question]}\n", board, nil, &fakeDispatcher{})
	src := w.Sources[0]
	got := w.Candidates(src, items(t, src))
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("candidates = %+v", got)
	}
}

func TestDispatchFailureRevertsStatus(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{fail: map[string]bool{"acme/app#1": true}}
	w := newWorker(t, "concurrency: 1\n", board, nil, d)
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
	w := newWorker(t, "", board, nil, d)
	res, _ := w.Tick(context.Background())
	if len(res.Failed) != 1 || len(d.reqs) != 0 || w.State.Len() != 0 {
		t.Fatalf("res %+v reqs %d", res, len(d.reqs))
	}
}

func TestTrackedSessionEnded(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "", board, nil, d)
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "error", Error: "Claude API unreachable"}
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) {
		t.Fatalf("released %v", res.Released)
	}
	if last := board.sets[len(board.sets)-1]; last != "a=Blocked" {
		t.Errorf("issue must move to the failed status, sets = %v", board.sets)
	}
	// The comment tells people on the board why.
	if len(board.comments) != 1 || !strings.HasPrefix(board.comments[0], "I_a: ") ||
		!strings.Contains(board.comments[0], "Last error: Claude API unreachable") || !strings.Contains(board.comments[0], "s-acme/app#1") {
		t.Errorf("comments = %q", board.comments)
	}
}

func TestUsageLimitPausesTracker(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "concurrency: 1\n", board, nil, d)
	now := time.Now()
	w.Now = func() time.Time { return now }
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}

	// The thread stops at a usage limit: a goes back to ready, not to
	// Blocked, and b does not start on the same provider.
	d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "failed", Limited: true, Error: "Claude API rate limit reached."}
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) || len(res.Started) != 0 {
		t.Fatalf("released %v started %v", res.Released, res.Started)
	}
	if last := board.sets[len(board.sets)-1]; last != "a=Ready" {
		t.Errorf("issue must go back to ready, sets = %v", board.sets)
	}
	now = now.Add(limitPause - time.Minute)
	if res, _ := w.Tick(context.Background()); len(res.Started) != 0 {
		t.Fatalf("started %v during the pause", res.Started)
	}

	// After the pause, a continues in its thread.
	delete(d.sessions, "s-acme/app#1")
	now = now.Add(2 * time.Minute)
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if prev := d.reqs[len(d.reqs)-1].Previous; prev != "s-acme/app#1" {
		t.Errorf("previous = %q, want the limited thread", prev)
	}
}

func TestSlotHeldWhileThreadActive(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "concurrency: 1\n", board, nil, d)
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}

	// The agent set "review" but its thread still works: it waits for the
	// pull request's checks and AI reviews, then addresses their comments.
	board.setStatus("a", "In Review")
	for _, status := range []string{"waiting", "running"} {
		d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: status, Active: true}
		res, _ := w.Tick(context.Background())
		if len(res.Released) != 0 || len(res.Started) != 0 || res.Running != 1 {
			t.Fatalf("%s: the active thread must keep its slot: %+v", status, res)
		}
	}

	// The thread is idle: the slot frees up for b, a keeps its status.
	d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "completed"}
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) || !reflect.DeepEqual(res.Started, []string{"acme/app#2"}) {
		t.Fatalf("released %v started %v", res.Released, res.Started)
	}
	if st := board.items[0].Status; st != "In Review" {
		t.Errorf("status = %s, want In Review", st)
	}
}

func TestStaleAndRemoved(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	w := newWorker(t, "concurrency: 2\nstale_after: 1h\n", board, nil, &fakeDispatcher{})
	now := time.Now()
	w.Now = func() time.Time { return now }
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	board.update(func(items []github.Item) []github.Item { return items[:1] }) // b removed from the board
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
	w := newWorker(t, "concurrency: 1\n", board, nil, d)
	w.DryRun = true
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.WouldStart, []string{"acme/app#1"}) || len(board.sets) != 0 || len(d.reqs) != 0 {
		t.Fatalf("dry run changed something: %+v %v", res, board.sets)
	}
}

func TestBlockedIssueWaitsForItsBlocker(t *testing.T) {
	// #44 is in progress; #45 is blocked by #44 and was moved to Ready anyway.
	board := &fakeBoard{
		items:     []github.Item{issue("a", 44, "In Progress"), issue("b", 45, "Ready"), issue("c", 46, "Ready"), issue("d", 47, "Ready")},
		blockedBy: map[string][]string{"I_b": {"I_a"}},
	}
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 1\n", board, nil, d)
	var logs strings.Builder
	w.Log = slog.New(slog.NewTextHandler(&logs, nil))

	w.DryRun = true
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.WouldStart, []string{"acme/app#46"}) {
		t.Fatalf("dry run would start %v", res.WouldStart)
	}
	w.DryRun = false
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#46"}) || len(res.Failed) != 0 {
		t.Fatalf("started %v failed %v", res.Started, res.Failed)
	}
	if !reflect.DeepEqual(board.sets, []string{"c=In Progress"}) {
		t.Errorf("sets = %v", board.sets)
	}

	// Still blocked when the next slot frees up: #47 goes first. The wait is
	// logged once, not on every poll.
	board.setStatus("c", "In Review")
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#47"}) {
		t.Fatalf("started %v", res.Started)
	}
	if n := strings.Count(logs.String(), "issue is blocked"); n != 1 || !strings.Contains(logs.String(), "blocked_by=acme/app#44") {
		t.Errorf("blocked logged %d times:\n%s", n, logs.String())
	}

	// #44 is closed: #45 starts once a slot is free.
	board.update(func(items []github.Item) []github.Item {
		items[0].Issue.State = "CLOSED"
		return items
	})
	board.setStatus("d", "In Review")
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#45"}) {
		t.Fatalf("started %v", res.Started)
	}
	if len(w.waiting) != 0 {
		t.Errorf("waiting = %v", w.waiting)
	}
}

func TestBlockerCheckFailureSkipsIssue(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}, blockerErr: errors.New("boom")}
	w := newWorker(t, "concurrency: 1\n", board, nil, &fakeDispatcher{})
	res, _ := w.Tick(context.Background())
	if len(res.Started) != 0 || !reflect.DeepEqual(res.Failed, []string{"acme/app#1"}) || len(board.sets) != 0 || len(board.labelOps) != 0 {
		t.Fatalf("an issue that cannot be checked must not start: %+v sets %v labels %v", res, board.sets, board.labelOps)
	}
	if _, ok := w.backoff["a"]; !ok {
		t.Error("the check must be retried later")
	}
}

func TestJiraBlockedWorkItem(t *testing.T) {
	blocked := jiraIssue(1, "Ready")
	blocked.BlockedBy = []string{"TEAM-2"}
	jf := jiratest.New(blocked, jiraIssue(2, "In Review"), jiraIssue(3, "Ready"))
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 2\n", nil, jf, d)
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"TEAM-3"}) {
		t.Fatalf("started %v", res.Started)
	}
	jf.SetStatus("TEAM-2", "Done")
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) {
		t.Fatalf("started %v", res.Started)
	}
}

func TestBadTemplateFailsInit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	_ = writeFile(path, "github: {owner: a, project: 1}\nstatuses: {ready: Ready, in_progress: In Progress, question: Needs Info}\nprompt: \"{{.status.review}}\"\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ts, _ := cfg.Tracker(config.TrackerGitHub)
	tr, err := github.NewTracker(&fakeBoard{}, project(), ts.Statuses)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := state.Open(filepath.Join(dir, "s.json"), path)
	w := &Worker{Config: cfg, Sources: []*Source{{Tracker: tr, Settings: ts}}, State: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ID: "w1"}
	if err := w.Init(); err == nil || !strings.Contains(err.Error(), "review") || !strings.HasPrefix(err.Error(), "github: ") {
		t.Fatalf("expected template error, got %v", err)
	}
}

func TestSharedGitHubPromptFailsForJira(t *testing.T) {
	board := &fakeBoard{}
	dir := t.TempDir()
	path := filepath.Join(dir, config.FileName)
	_ = writeFile(path, "github: {owner: acme, project: 1}\njira: {project: TEAM}\n"+baseConfig+"prompt: \"{{.issue.item_id}}\"\n")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := state.Open(filepath.Join(dir, "s.json"), path)
	w := &Worker{Config: cfg, State: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ID: "w1"}
	gts, _ := cfg.Tracker(config.TrackerGitHub)
	jts, _ := cfg.Tracker(config.TrackerJira)
	gt, _ := github.NewTracker(board, project(), gts.Statuses)
	jt, err := jira.Open(context.Background(), jira.Options{Project: "TEAM", Statuses: jts.Statuses, Run: jiratest.New().Run})
	if err != nil {
		t.Fatal(err)
	}
	w.Sources = []*Source{{Tracker: gt, Settings: gts}, {Tracker: jt, Settings: jts}}
	err = w.Init()
	if err == nil || !strings.HasPrefix(err.Error(), "jira: ") || !strings.Contains(err.Error(), "set jira.prompt") {
		t.Fatalf("expected a hint to set jira.prompt, got %v", err)
	}
}

func TestConfigErrorStopsTick(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{fail: map[string]bool{"acme/app#1": true, "acme/app#2": true}, err: &dispatch.ConfigError{Err: errors.New("no default model"), Hint: "set model"}}
	w := newWorker(t, "concurrency: 2\n", board, nil, d)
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
	d := &fakeDispatcher{fail: map[string]bool{"acme/app#1": true}}
	w := newWorker(t, "poll_interval: 60s\n", board, nil, d)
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
		d := trackingDispatcher{&fakeDispatcher{trackOK: trackable, sessions: map[string]dispatch.SessionState{}}}
		w := newWorker(t, "", board, nil, d)
		if _, err := w.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if d.reqs[0].Previous != "" {
			t.Errorf("first start must not resume, got %q", d.reqs[0].Previous)
		}

		// The agent asks a question and ends its turn; a human answers and
		// moves the issue back.
		board.setStatus("a", "Needs Info")
		d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "completed"}
		if res, _ := w.Tick(context.Background()); len(res.Released) != 1 {
			t.Fatalf("released %v", res.Released)
		}
		board.setStatus("a", "Ready")
		if res, _ := w.Tick(context.Background()); len(res.Started) != 1 {
			t.Fatalf("started %v", res.Started)
		}
		want := ""
		if trackable {
			want = "s-acme/app#1" // only a trackable session (a T3 thread) can continue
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
	w := newWorker(t, "concurrency: 2\n", board, nil, &fakeDispatcher{trackOK: true})
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	board.update(func(items []github.Item) []github.Item {
		items[0].Issue.State = "CLOSED"
		items[1].Status = "In Review"
		return items
	})
	if res, _ := w.Tick(context.Background()); len(res.Released) != 2 {
		t.Fatalf("released %v", res.Released)
	}
	if _, ok := w.State.Previous("github", "a"); ok {
		t.Error("a closed issue must not keep its session")
	}
	if _, ok := w.State.Previous("github", "b"); !ok {
		t.Error("an issue in review must keep its session for review feedback")
	}
}

func TestClosedIssueSettlesItsThread(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready"), issue("c", 3, "Ready")}}
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "concurrency: 3\n", board, nil, d)
	ctx := context.Background()
	if res, _ := w.Tick(ctx); len(res.Started) != 3 {
		t.Fatalf("started %v", res.Started)
	}
	remembered := func(id string) bool { _, ok := w.State.Previous("github", id); return ok }

	// a was merged while its thread still works, b waits for its review, c
	// left the board.
	done := dispatch.SessionState{Status: "completed"}
	d.sessions["s-acme/app#2"], d.sessions["s-acme/app#3"] = done, done
	board.update(func(items []github.Item) []github.Item {
		items[0].Issue.State = "CLOSED"
		items[1].Status = "In Review"
		return items[:2]
	})
	if res, _ := w.Tick(ctx); len(res.Released) != 3 {
		t.Fatalf("released %v", res.Released)
	}
	if !slices.Equal(d.settled, []string{"s-acme/app#3"}) || !remembered("a") || !remembered("b") || remembered("c") {
		t.Fatalf("settled %v, want only c, forgotten; a remembered %v, b %v, c %v", d.settled, remembered("a"), remembered("b"), remembered("c"))
	}

	// The thread of a is idle, but T3 Code cannot be reached; the next poll
	// settles it. A dry run changes nothing.
	d.sessions["s-acme/app#1"] = done
	d.settleErr = errors.New("could not reach the T3 Code server")
	_, _ = w.Tick(ctx)
	if !remembered("a") {
		t.Error("a thread that could not be settled must be tried again")
	}
	d.settleErr, w.DryRun = nil, true
	_, _ = w.Tick(ctx)
	if len(d.settled) != 1 || !remembered("a") {
		t.Errorf("dry run settled %v", d.settled)
	}
	w.DryRun = false
	_, _ = w.Tick(ctx)
	_, _ = w.Tick(ctx)
	if !slices.Equal(d.settled, []string{"s-acme/app#3", "s-acme/app#1"}) || remembered("a") {
		t.Errorf("settled %v, a remembered %v", d.settled, remembered("a"))
	}
}

func TestOldT3ForgetsClosedIssuesWithoutSettling(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, settleErr: dispatch.ErrSettleUnsupported,
		sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "concurrency: 2\nsettle: session\n", board, nil, d)
	_, _ = w.Tick(context.Background())
	d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "completed"}
	d.sessions["s-acme/app#2"] = dispatch.SessionState{Status: "completed"}
	board.update(func(items []github.Item) []github.Item {
		items[0].Issue.State = "CLOSED"
		items[1].Status = "In Review"
		return items
	})
	_, _ = w.Tick(context.Background())
	if _, ok := w.State.Previous("github", "a"); ok {
		t.Error("a closed issue must be forgotten if t3 cannot settle threads")
	}
	if prev, ok := w.State.Previous("github", "b"); !ok || prev.Settled {
		t.Errorf("b must be remembered as not settled: %+v", prev)
	}
}

func TestSettleAfterEverySession(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   bool
	}{{"In Review", true}, {"Needs Info", false}, {"Blocked", false}} {
		board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
		d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
		w := newWorker(t, "settle: session\n", board, nil, d)
		tick := func() TickResult {
			t.Helper()
			res, err := w.Tick(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		tick()
		board.setStatus("a", tc.status)
		tick()
		if len(d.settled) != 0 {
			t.Fatalf("%s: settled an active thread", tc.status)
		}
		d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "completed"}
		tick()
		tick() // not again
		want := 0
		if tc.want {
			want = 1
		}
		if len(d.settled) != want {
			t.Fatalf("%s: settled %v, want %d", tc.status, d.settled, want)
		}

		// Back in ready, the issue continues in the same thread, which is
		// settled again after that session.
		board.setStatus("a", "Ready")
		delete(d.sessions, "s-acme/app#1")
		tick()
		if got := d.reqs[len(d.reqs)-1].Previous; got != "s-acme/app#1" {
			t.Errorf("%s: previous = %q", tc.status, got)
		}
		board.setStatus("a", "In Review")
		tick()
		if len(d.settled) != want {
			t.Fatalf("%s: settled the continued thread while it works", tc.status)
		}
		d.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "completed"}
		tick()
		if len(d.settled) != want+1 {
			t.Errorf("%s: settled %v after the second session", tc.status, d.settled)
		}
	}
}

func TestJiraLifecycle(t *testing.T) {
	jf := jiratest.New(jiraIssue(1, "Ready"), jiraIssue(2, "To Do"), jiraIssue(3, "Ready"))
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, fail: map[string]bool{"TEAM-3": true}}}
	w := newWorker(t, "concurrency: 2\n", nil, jf, d)
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) || !reflect.DeepEqual(res.Failed, []string{"TEAM-3"}) {
		t.Fatalf("started %v failed %v", res.Started, res.Failed)
	}
	// TEAM-3 could not start and goes back to Ready.
	if got := jf.Transitions(); !reflect.DeepEqual(got, []string{"TEAM-1=In Progress", "TEAM-3=In Progress", "TEAM-3=Ready"}) {
		t.Errorf("transitions = %v", got)
	}
	req := d.reqs[0]
	if req.Title != "TEAM-1 Work item" || req.Data["tracker"] != "jira" || !strings.Contains(req.Prompt, "acli jira workitem transition --key TEAM-1") {
		t.Errorf("request = %q %v\n%s", req.Title, req.Data["tracker"], req.Prompt)
	}
	if c := w.State.Claims(); len(c) != 1 || c[0].ItemID != "jira:1" || c[0].TrackerName() != "jira" {
		t.Errorf("claims = %+v", c)
	}

	// The agent asks a question and ends its turn; a human answers and moves
	// it back to Ready.
	jf.SetStatus("TEAM-1", "Needs Info")
	d.sessions = map[string]dispatch.SessionState{"s-TEAM-1": {Status: "completed"}}
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Released, []string{"TEAM-1"}) {
		t.Fatalf("released %v", res.Released)
	}
	jf.SetStatus("TEAM-1", "Ready")
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if d.reqs[1].Previous != "s-TEAM-1" || !strings.Contains(d.reqs[1].ResumePrompt, "TEAM-1 is back") {
		t.Errorf("must continue the earlier session: %q", d.reqs[1].Previous)
	}

	// The session ends without a status change: the work item is blocked.
	d.sessions = map[string]dispatch.SessionState{"s-TEAM-1": {Status: "completed"}}
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Released, []string{"TEAM-1"}) {
		t.Fatalf("released %v", res.Released)
	}
	if jf.Status("TEAM-1") != "Blocked" {
		t.Errorf("status = %s", jf.Status("TEAM-1"))
	}
	// Done: out of the watched statuses, the session is forgotten.
	jf.SetStatus("TEAM-1", "Done")
	_, _ = w.Tick(context.Background())
	if _, ok := w.State.Previous("jira", "jira:1"); ok {
		t.Error("a done work item must not keep its session")
	}
}

func TestTrackersShareConcurrency(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready"), issue("c", 3, "Ready"), issue("d", 4, "Ready")}}
	jf := jiratest.New(jiraIssue(1, "Ready"), jiraIssue(2, "Ready"), jiraIssue(3, "Ready"))
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 3\n", board, jf, d)

	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The trackers take turns.
	if !reflect.DeepEqual(res.Started, []string{"acme/app#1", "TEAM-1", "acme/app#2"}) || res.Running != 3 || res.Ready != 7 {
		t.Fatalf("started %v running %d ready %d", res.Started, res.Running, res.Ready)
	}
	// One slot frees up: it is Jira's turn, although GitHub comes first.
	board.setStatus("a", "In Review")
	res, _ = w.Tick(context.Background())
	if !reflect.DeepEqual(res.Started, []string{"TEAM-2"}) {
		t.Fatalf("started %v", res.Started)
	}
	jf.SetStatus("TEAM-1", "In Review")
	res, _ = w.Tick(context.Background())
	if !reflect.DeepEqual(res.Started, []string{"acme/app#3"}) {
		t.Fatalf("started %v", res.Started)
	}
}

func TestTrackerConcurrencyLimit(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	jf := jiratest.New(jiraIssue(1, "Ready"), jiraIssue(2, "Ready"), jiraIssue(3, "Ready"))
	w := newWorker(t, "concurrency: 4\njira: {project: TEAM, concurrency: 1}\n", board, jf, &fakeDispatcher{})
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#1", "TEAM-1"}) || res.Running != 2 {
		t.Fatalf("started %v running %d", res.Started, res.Running)
	}
	if res, _ := w.Tick(context.Background()); len(res.Started) != 0 {
		t.Fatalf("Jira is at its limit, started %v", res.Started)
	}
}

func TestTrackerOutageDoesNotStopOthers(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	jf := jiratest.New(jiraIssue(1, "Ready"))
	w := newWorker(t, "concurrency: 2\n", board, jf, &fakeDispatcher{})
	jf.SetSearchDown(true)
	res, err := w.Tick(context.Background())
	if err == nil || !strings.Contains(err.Error(), "jira: loading work items") {
		t.Fatalf("expected the Jira error, got %v", err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("GitHub must go on, started %v", res.Started)
	}
	jf.SetSearchDown(false)
	if res, err := w.Tick(context.Background()); err != nil || !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) {
		t.Fatalf("started %v, %v", res.Started, err)
	}
}

func TestOnlyWatchedTrackersCount(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	w := newWorker(t, "concurrency: 2\n", board, nil, &fakeDispatcher{})
	// A Jira session from a run with --tracker jira, unknown to this run.
	if err := w.State.Put(&state.Claim{ItemID: "jira:9", Tracker: "jira", IssueRef: "TEAM-9", ClaimedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Started) != 2 || res.Running != 2 || !w.State.Has("jira:9") {
		t.Fatalf("started %v running %d", res.Started, res.Running)
	}
}

func TestPinsStartedIssueAndSkipsOthersPins(t *testing.T) {
	board := &fakeBoard{items: []github.Item{
		issue("a", 1, "Ready"),
		issue("b", 2, "Ready", "t3aw:other"), // another worker's issue
		issue("c", 3, "Ready", "T3AW:W1"),    // pinned to this worker already
	}}
	w := newWorker(t, "concurrency: 5\n", board, nil, &fakeDispatcher{})
	if got := w.PinnedTo(items(t, w.Sources[0])[1]); got != "other" {
		t.Errorf("PinnedTo = %q", got)
	}
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#1", "acme/app#3"}) {
		t.Fatalf("started %v", res.Started)
	}
	if !reflect.DeepEqual(board.labelOps, []string{"I_a+t3aw:w1"}) {
		t.Errorf("label ops = %v", board.labelOps)
	}
	if !reflect.DeepEqual(board.sets, []string{"a=In Progress", "c=In Progress"}) {
		t.Errorf("sets = %v", board.sets)
	}
}

func TestPinRaceSmallerWorkerIDWins(t *testing.T) {
	// Worker "a" pins the issue at the same time and wins.
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}, rival: "t3aw:a"}
	d := &fakeDispatcher{}
	w := newWorker(t, "", board, nil, d)
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Started)+len(res.Failed) != 0 || len(d.reqs) != 0 || len(board.sets) != 0 || w.State.Len() != 0 {
		t.Fatalf("the losing worker must not touch the issue: %+v sets %v", res, board.sets)
	}
	if !reflect.DeepEqual(board.labelOps, []string{"I_a+t3aw:w1", "I_a-t3aw:w1"}) {
		t.Errorf("label ops = %v", board.labelOps)
	}
	if res, _ := w.Tick(context.Background()); res.Ready != 0 {
		t.Errorf("an issue pinned to another worker is no candidate: %+v", res)
	}

	// Worker "z" pins it at the same time and loses.
	board = &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}, rival: "t3aw:z"}
	w = newWorker(t, "", board, nil, &fakeDispatcher{})
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if !reflect.DeepEqual(board.labelOps, []string{"I_a+t3aw:w1"}) {
		t.Errorf("label ops = %v", board.labelOps)
	}
}

func TestFailedStartUnpinsNewIssueOnly(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready", "t3aw:w1")}}
	d := &fakeDispatcher{fail: map[string]bool{"acme/app#1": true, "acme/app#2": true}}
	w := newWorker(t, "concurrency: 2\n", board, nil, d)
	res, _ := w.Tick(context.Background())
	if len(res.Failed) != 2 {
		t.Fatalf("failed %v", res.Failed)
	}
	// b keeps its pin: its earlier thread lives with this worker.
	if !reflect.DeepEqual(board.labelOps, []string{"I_a+t3aw:w1", "I_a-t3aw:w1"}) {
		t.Errorf("label ops = %v", board.labelOps)
	}
}

func TestJiraPin(t *testing.T) {
	other := jiraIssue(2, "Ready")
	other.Labels = []string{"t3aw:other"}
	jf := jiratest.New(jiraIssue(1, "Ready"), other)
	w := newWorker(t, "concurrency: 2\n", nil, jf, &fakeDispatcher{})
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if got := jf.Labels("TEAM-1"); !reflect.DeepEqual(got, []string{"t3aw:w1"}) {
		t.Errorf("labels = %v", got)
	}
}

func TestReloadTakesOverChangedConfig(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 1\nprompt: old {{.issue.title}}\n", board, nil, d)
	next := newWorker(t, "concurrency: 2\nprompt: new {{.issue.title}}\n", board, nil, d)
	broken := next.Sources[0].Settings
	broken.Prompt = "{{.issue.nope}}"

	var reloads []func() (*config.Config, []*Source, error)
	w.Reload = func(context.Context) (*config.Config, []*Source, error) {
		f := reloads[0]
		reloads = reloads[1:]
		return f()
	}
	reloads = append(reloads,
		func() (*config.Config, []*Source, error) { return nil, nil, nil },
		func() (*config.Config, []*Source, error) { return nil, nil, errors.New("bad yaml") },
		func() (*config.Config, []*Source, error) {
			return next.Config, []*Source{{Tracker: next.Sources[0].Tracker, Settings: broken, Dispatcher: d}}, nil
		},
		func() (*config.Config, []*Source, error) { return next.Config, next.Sources, nil },
	)
	for range 3 {
		if w.reload(context.Background()) || w.Config.Concurrency != 1 {
			t.Fatal("unchanged, unloadable or unrenderable config must keep the previous one")
		}
	}
	if !w.reload(context.Background()) || w.Config.Concurrency != 2 {
		t.Fatal("changed config not taken over")
	}
	res, err := w.Tick(context.Background())
	if err != nil || len(res.Started) != 2 || !strings.HasPrefix(d.reqs[0].Prompt, "new ") {
		t.Fatalf("res %+v err %v prompt %q", res, err, d.reqs[0].Prompt)
	}
}

type namedDispatcher struct {
	*fakeDispatcher
	name string
}

func (d namedDispatcher) Name() string { return d.name }

func TestReloadKeepsSlotsOfRemovedTrackerAndReplacedDispatcher(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	jf := jiratest.New(jiraIssue(1, "Ready"))
	cli := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "concurrency: 1\n", board, jf, cli)
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}

	// GitHub is disabled and the dispatcher becomes one that cannot check threads.
	hook := namedDispatcher{&fakeDispatcher{}, "hook"}
	next := newWorker(t, "concurrency: 1\n", nil, jf, hook)
	w.Reload = func(context.Context) (*config.Config, []*Source, error) { return next.Config, next.Sources, nil }
	if !w.reload(context.Background()) {
		t.Fatal("not reloaded")
	}
	// The agent moved #1 to review while its thread still works: it keeps the slot.
	board.setStatus("a", "In Review")
	if res, _ := w.Tick(context.Background()); res.Running != 1 || len(res.Started) != 0 {
		t.Fatalf("the running session must keep its slot: %+v", res)
	}
	cli.sessions["s-acme/app#1"] = dispatch.SessionState{Status: "idle"}
	res, _ := w.Tick(context.Background())
	if !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) || !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) {
		t.Fatalf("released %v started %v", res.Released, res.Started)
	}
	if len(w.Sources) != 1 || w.Sources[0].Name() != config.TrackerJira {
		t.Errorf("the removed tracker must go once drained: %d sources", len(w.Sources))
	}
}

const reviewWorkflow = `
  workflows:
    review:
      statuses: {ready: In Review, in_progress: Reviewing, question: Needs Info, changes: Ready, approved: Approved}
      prompt: "Review {{.issue.ref}}, then set {{.status.approved}} or {{.status.changes}}"
`

func TestReviewWorkflow(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	build := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	review := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}, prefix: "review-"}}
	w := newWorker(t, "concurrency: 2\ngithub:\n  owner: acme\n  project: 1\n"+reviewWorkflow, board, nil, build)
	if len(w.Sources) != 2 || w.Sources[1].Name() != "github/review" {
		t.Fatalf("sources = %v", w.Sources)
	}
	w.Sources[1].Dispatcher = review
	tick := func() TickResult {
		t.Helper()
		res, err := w.Tick(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	done := dispatch.SessionState{Status: "completed"}

	if res := tick(); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) || len(build.reqs) != 1 {
		t.Fatalf("build: started %v", res.Started)
	}
	// The pull request is ready; the review waits until the build thread is idle.
	board.setStatus("a", "In Review")
	if res := tick(); len(res.Started) != 0 {
		t.Fatalf("the review must wait for the build thread: %+v", res)
	}
	build.sessions["s-acme/app#1"] = done
	if res := tick(); !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) || !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("review: released %v started %v", res.Released, res.Started)
	}
	if req := review.reqs[0]; req.Prompt != "Review acme/app#1, then set Approved or Ready" || req.Previous != "" {
		t.Errorf("review request: %q, previous %q", req.Prompt, req.Previous)
	}
	if last := board.sets[len(board.sets)-1]; last != "a=Reviewing" {
		t.Errorf("sets = %v", board.sets)
	}
	if c := w.State.Claims(); len(c) != 1 || c[0].TrackerName() != "github/review" {
		t.Errorf("claims = %+v", c)
	}

	// The review asks for changes: the build thread continues.
	board.setStatus("a", "Ready")
	review.sessions["review-s-acme/app#1"] = done
	if res := tick(); !reflect.DeepEqual(res.Released, []string{"acme/app#1"}) {
		t.Fatalf("released %v", res.Released)
	}
	if res := tick(); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if req := build.reqs[1]; req.Previous != "s-acme/app#1" || !strings.Contains(req.ResumePrompt, `back in "Ready"`) {
		t.Errorf("build must continue its thread: %q\n%s", req.Previous, req.ResumePrompt)
	}

	// Ready for review again: the review continues its thread.
	board.setStatus("a", "In Review")
	if res := tick(); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if req := review.reqs[1]; req.Previous != "review-s-acme/app#1" || !strings.Contains(req.ResumePrompt, `back in "In Review" and has been moved to "Reviewing"`) {
		t.Errorf("review must continue its thread: %q\n%s", req.Previous, req.ResumePrompt)
	}
}

func TestConcurrencyGroups(t *testing.T) {
	board := &fakeBoard{items: []github.Item{
		issue("a", 1, "Ready"), issue("b", 2, "Ready"), issue("c", 3, "In Review"),
		issue("d", 4, "To Classify"), issue("e", 5, "To Classify"), issue("f", 6, "To Classify"),
	}}
	// The build and the review share one slot; the classification has no cap.
	w := newWorker(t, `
concurrency_groups:
  build: {concurrency: 1, workflows: [github, github/review]}
github:
  owner: acme
  project: 1
  workflows:
    classify:
      statuses: {ready: To Classify, in_progress: Classifying, question: Needs Info, review: In Review}
      prompt: "Classify {{.issue.ref}}"
`+strings.TrimPrefix(reviewWorkflow, "\n  workflows:\n"), board, nil, &fakeDispatcher{})
	tick := func() TickResult {
		t.Helper()
		res, err := w.Tick(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := tick(); !reflect.DeepEqual(res.Started, []string{"acme/app#1", "acme/app#4", "acme/app#5", "acme/app#6"}) || res.Running != 4 {
		t.Fatalf("started %v running %d", res.Started, res.Running)
	}
	if res := tick(); len(res.Started) != 0 {
		t.Fatalf("the build group is full, started %v", res.Started)
	}
	if n := w.GroupRunning("build"); n != 1 {
		t.Errorf("build group running = %d", n)
	}
	// The build asks a question: the review takes the group's slot, it is its turn.
	board.setStatus("a", "Needs Info")
	if res := tick(); !reflect.DeepEqual(res.Started, []string{"acme/app#3"}) {
		t.Fatalf("released %v started %v", res.Released, res.Started)
	}
}

func TestWorkflowsWithTheSameReadyStatusStartAnItemOnce(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready", "bug"), issue("b", 2, "Ready", "bug")}}
	d := &fakeDispatcher{fail: map[string]bool{"acme/app#1": true}}
	w := newWorker(t, `concurrency: 2
github:
  owner: acme
  project: 1
  workflows:
    bugs:
      filters: {labels: [bug]}
      prompt: "Fix {{.issue.ref}}"
`, board, nil, d)
	w.DryRun = true
	res, err := w.Tick(context.Background())
	if err != nil || !reflect.DeepEqual(res.WouldStart, []string{"acme/app#1", "acme/app#2"}) {
		t.Fatalf("dry run (%v): would start %v", err, res.WouldStart)
	}
	w.DryRun = false
	res, err = w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// #1 fails once: the other workflow does not try it again in this poll.
	if !reflect.DeepEqual(res.Started, []string{"acme/app#2"}) || !reflect.DeepEqual(res.Failed, []string{"acme/app#1"}) || len(d.reqs) != 1 {
		t.Fatalf("started %v, failed %v, %d requests", res.Started, res.Failed, len(d.reqs))
	}
}

func TestJiraWorkflowKeepsTheBuildSession(t *testing.T) {
	jf := jiratest.New(jiraIssue(1, "Ready"))
	jf.Statuses = append(jf.Statuses, "Reviewing", "Approved")
	d := trackingDispatcher{&fakeDispatcher{trackOK: true, sessions: map[string]dispatch.SessionState{}}}
	w := newWorker(t, "concurrency: 2\njira:\n  project: TEAM\n"+reviewWorkflow, nil, jf, d)
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	jf.SetStatus("TEAM-1", "In Review")
	d.sessions["s-TEAM-1"] = dispatch.SessionState{Status: "completed"}
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"TEAM-1"}) {
		t.Fatalf("review: started %v", res.Started)
	}
	d.sessions = map[string]dispatch.SessionState{} // the review thread works
	// "Reviewing" is not a status of the build workflow, but the work item
	// is still on its board and keeps its build session.
	if _, err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.State.Previous("jira", "jira:1"); !ok {
		t.Error("the build session must be kept while the work item is in review")
	}
}

func TestAssigneeOfStartedIssues(t *testing.T) {
	board := &fakeBoard{items: []github.Item{
		issue("a", 1, "Ready"),
		issue("b", 2, "Ready"),
		issue("c", 3, "Ready"),
		issue("d", 4, "Ready"),
		issue("e", 5, "Ready", "t3aw:w1"),
	}}
	board.assign("I_b", "amy")          // another user's issue
	board.assign("I_c", "ROBOT")        // already this worker's user's (logins ignore case)
	board.assign("I_d", "amy", "robot") // shared with another user
	board.assign("I_e", "amy")          // reassigned after this worker started it earlier
	w := newWorker(t, "concurrency: 5\n", board, nil, &fakeDispatcher{})
	src := w.Sources[0]
	var others []string
	for _, it := range w.AssignedElsewhere(src, items(t, src)) {
		others = append(others, it.Ref+" "+tracker.Names(it.Assignees))
	}
	if want := []string{"acme/app#2 amy", "acme/app#5 amy"}; !reflect.DeepEqual(others, want) {
		t.Errorf("assigned elsewhere = %v", others)
	}

	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#1", "acme/app#3", "acme/app#4"}) || res.Ready != 3 {
		t.Fatalf("started %v ready %d", res.Started, res.Ready)
	}
	if !reflect.DeepEqual(board.assignOps, []string{"I_a@robot"}) {
		t.Errorf("assign ops = %v", board.assignOps)
	}
	if got, _ := board.IssueAssignees(context.Background(), "I_a"); !reflect.DeepEqual(got, []string{"robot"}) {
		t.Errorf("assignees of #1 = %v", got)
	}
	if slices.ContainsFunc(board.labelOps, func(op string) bool { return strings.HasPrefix(op, "I_b") }) {
		t.Errorf("another user's issue must not be pinned: %v", board.labelOps)
	}
}

func TestIssueAssignedMeanwhileIsLeftAlone(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	d := &fakeDispatcher{}
	w := newWorker(t, "concurrency: 1\n", board, nil, d)
	// Someone takes #1 for another user after the poll loaded it.
	board.afterItems = func() { board.assign("I_a", "amy") }
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#2"}) || len(res.Failed) != 0 {
		t.Fatalf("started %v failed %v", res.Started, res.Failed)
	}
	if !reflect.DeepEqual(board.sets, []string{"b=In Progress"}) || !reflect.DeepEqual(board.labelOps, []string{"I_b+t3aw:w1"}) {
		t.Errorf("#1 must stay untouched: sets %v label ops %v", board.sets, board.labelOps)
	}
	if _, waits := w.backoff["a"]; waits {
		t.Error("an issue of another user is no failure")
	}
}

func TestAssigneeSettings(t *testing.T) {
	// Work items of other users are taken too; GitHub adds the user.
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	board.assign("I_a", "amy")
	w := newWorker(t, "assignee: {skip_others: false}\n", board, nil, &fakeDispatcher{})
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if got, _ := board.IssueAssignees(context.Background(), "I_a"); !reflect.DeepEqual(got, []string{"amy", "robot"}) {
		t.Errorf("assignees = %v", got)
	}

	// No assignment, but the work items of other users are left alone.
	board = &fakeBoard{items: []github.Item{issue("a", 1, "Ready"), issue("b", 2, "Ready")}}
	board.assign("I_b", "amy")
	w = newWorker(t, "concurrency: 2\nassignee: {assign: false}\n", board, nil, &fakeDispatcher{})
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) {
		t.Fatalf("started %v", res.Started)
	}
	if len(board.assignOps) != 0 {
		t.Errorf("assign ops = %v", board.assignOps)
	}

	// Both off: the tracker does not need its user.
	board = &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}}
	board.assign("I_a", "amy")
	w = newWorker(t, "github: {owner: acme, project: 1, assignee: {assign: false, skip_others: false}}\n", board, nil, &fakeDispatcher{})
	if me := w.Sources[0].Tracker.Me(); me.ID != "" {
		t.Errorf("me = %+v", me)
	}
	if res, _ := w.Tick(context.Background()); len(res.Started) != 1 || len(board.assignOps) != 0 {
		t.Fatalf("started %v assign ops %v", res.Started, board.assignOps)
	}
}

func TestRefusedAssignmentDoesNotStopTheSession(t *testing.T) {
	board := &fakeBoard{items: []github.Item{issue("a", 1, "Ready")}, noAssign: true}
	d := &fakeDispatcher{}
	w := newWorker(t, "", board, nil, d)
	var logs strings.Builder
	w.Log = slog.New(slog.NewTextHandler(&logs, nil))
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"acme/app#1"}) || len(res.Failed) != 0 || !w.State.Has("a") {
		t.Fatalf("started %v failed %v", res.Started, res.Failed)
	}
	if !strings.Contains(logs.String(), "could not assign the issue") || strings.Contains(logs.String(), "assigned_to") {
		t.Errorf("logs:\n%s", logs.String())
	}
}

func TestJiraAssignee(t *testing.T) {
	mine, other, hidden := jiraIssue(2, "Ready"), jiraIssue(3, "Ready"), jiraIssue(4, "Ready")
	mine.Assignee = &jiratest.User{Name: "Robot", Email: "ROBOT@example.com"}
	other.Assignee = &jiratest.User{Name: "Amy", Email: "amy@example.com"}
	hidden.Assignee = &jiratest.User{Name: "Bob"} // Jira hides Bob's email address
	jf := jiratest.New(jiraIssue(1, "Ready"), mine, other, hidden)
	w := newWorker(t, "concurrency: 5\n", nil, jf, &fakeDispatcher{})
	if me := w.Sources[0].Tracker.Me(); me.ID != "robot@example.com" {
		t.Errorf("me = %+v", me)
	}
	res, err := w.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Started, []string{"TEAM-1", "TEAM-2"}) {
		t.Fatalf("started %v", res.Started)
	}
	if a := jf.Assignee("TEAM-1"); a == nil || a.Email != "robot@example.com" {
		t.Errorf("assignee of TEAM-1 = %+v", a)
	}
	var assigns []string
	for _, c := range jf.Calls {
		if strings.HasPrefix(c, "jira workitem assign") {
			assigns = append(assigns, c)
		}
	}
	if want := []string{"jira workitem assign --key TEAM-1 --assignee @me --yes"}; !reflect.DeepEqual(assigns, want) {
		t.Errorf("assign calls = %v", assigns)
	}

	// Jira has one assignee: taking other users' work items replaces it.
	jf = jiratest.New(other)
	w = newWorker(t, "jira: {project: TEAM, assignee: {skip_others: false}}\n", nil, jf, &fakeDispatcher{})
	if res, _ := w.Tick(context.Background()); !reflect.DeepEqual(res.Started, []string{"TEAM-3"}) {
		t.Fatalf("started %v", res.Started)
	}
	if a := jf.Assignee("TEAM-3"); a == nil || a.Name != "Robot" {
		t.Errorf("assignee = %+v", a)
	}
}
