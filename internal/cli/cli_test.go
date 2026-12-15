package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/jira/jiratest"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
	"github.com/u-nik/t3-code-agentic-worker/internal/worker"
)

// fakeGitHub serves the GraphQL queries t3aw sends.
type fakeGitHub struct {
	mu     sync.Mutex
	status map[string]string   // item id -> status name
	labels map[string][]string // issue node id -> label names
	// assignees maps an issue node id to the logins of its assignees.
	assignees map[string][]string
	// blockedBy maps an issue node id to the numbers of the open issues it
	// is blocked by.
	blockedBy map[string][]int
}

var options = []map[string]string{
	{"id": "o-ready", "name": "Ready"}, {"id": "o-prog", "name": "In Progress"},
	{"id": "o-q", "name": "Needs Info"}, {"id": "o-rev", "name": "In Review"}, {"id": "o-fail", "name": "Blocked"},
}

func optionName(id string) string {
	for _, o := range options {
		if o["id"] == id {
			return o["name"]
		}
	}
	return ""
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var q struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.Unmarshal(raw, &q)
	var data any
	switch {
	case strings.Contains(q.Query, "issueDependenciesSummary"):
		nodes := []any{}
		for _, n := range f.blockedBy[q.Variables["id"].(string)] {
			nodes = append(nodes, map[string]any{"number": n, "state": "OPEN", "repository": map[string]any{"nameWithOwner": "acme/app"}})
		}
		data = map[string]any{"node": map[string]any{
			"issueDependenciesSummary": map[string]any{"blockedBy": len(nodes), "totalBlockedBy": len(nodes)},
			"blockedBy":                map[string]any{"nodes": nodes},
		}}
	case strings.Contains(q.Query, "repositoryOwner"):
		data = map[string]any{"repositoryOwner": map[string]any{"__typename": "Organization", "projectV2": map[string]any{
			"id": "PVT", "title": "Board", "url": "https://github.com/orgs/acme/projects/1", "number": 1, "closed": false,
			"field": map[string]any{"__typename": "ProjectV2SingleSelectField", "id": "FIELD", "name": "Status", "options": options},
		}}}
	case strings.Contains(q.Query, "viewer"):
		data = map[string]any{"viewer": map[string]any{"id": "U_robot", "login": "robot"}}
	case strings.Contains(q.Query, "addAssigneesToAssignable"):
		id := q.Variables["id"].(string)
		if q.Variables["users"].([]any)[0] == "U_robot" && !slices.Contains(f.assignees[id], "robot") {
			f.assignees[id] = append(f.assignees[id], "robot")
		}
		data = map[string]any{"addAssigneesToAssignable": map[string]any{}}
	case strings.Contains(q.Query, "assignees(first: 100)"):
		data = map[string]any{"node": map[string]any{"assignees": logins(f.assignees[q.Variables["id"].(string)])}}
	case strings.Contains(q.Query, "repository(owner"):
		data = map[string]any{"repository": map[string]any{"id": "R", "label": map[string]any{"id": "L:" + q.Variables["label"].(string)}}}
	case strings.Contains(q.Query, "addLabelsToLabelable"):
		id := q.Variables["id"].(string)
		f.labels[id] = append(f.labels[id], strings.TrimPrefix(q.Variables["labels"].([]any)[0].(string), "L:"))
		data = map[string]any{"addLabelsToLabelable": map[string]any{}}
	case strings.Contains(q.Query, "labels(first: 100)"):
		var nodes []any
		for _, l := range f.labels[q.Variables["id"].(string)] {
			nodes = append(nodes, map[string]any{"name": l})
		}
		data = map[string]any{"node": map[string]any{"labels": map[string]any{"nodes": nodes}}}
	case strings.Contains(q.Query, "updateProjectV2ItemFieldValue"):
		f.status[q.Variables["item"].(string)] = optionName(q.Variables["option"].(string))
		data = map[string]any{"updateProjectV2ItemFieldValue": map[string]any{"projectV2Item": map[string]any{"id": q.Variables["item"]}}}
	case strings.Contains(q.Query, "items("):
		var nodes []any
		for i, id := range []string{"i1", "i2", "i3"} {
			labels := []any{}
			for _, l := range f.labels["I_"+id] {
				labels = append(labels, map[string]any{"name": l})
			}
			nodes = append(nodes, map[string]any{
				"id": id, "isArchived": false,
				"fieldValueByName": map[string]any{"name": f.status[id]},
				"content": map[string]any{
					"__typename": "Issue", "id": "I_" + id, "number": i + 1, "title": "Issue " + id,
					"url": "https://github.com/acme/app/issues/" + id, "state": "OPEN",
					"repository": map[string]any{"nameWithOwner": "acme/app", "name": "app", "owner": map[string]any{"login": "acme"}},
					"labels":     map[string]any{"nodes": labels}, "assignees": logins(f.assignees["I_"+id]),
				},
			})
		}
		data = map[string]any{"node": map[string]any{"items": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": nodes}}}
	case strings.Contains(q.Query, "body"):
		data = map[string]any{"node": map[string]any{"body": "Please do the thing."}}
	default:
		http.Error(w, "unexpected query", http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// logins returns the assignees connection of a GraphQL issue.
func logins(users []string) map[string]any {
	nodes := []any{}
	for _, u := range users {
		nodes = append(nodes, map[string]any{"login": u})
	}
	return map[string]any{"nodes": nodes}
}

// fakeT3 answers the t3 CLI: thread start adds a running thread, thread
// show reports its status.
type fakeT3 struct {
	mu      sync.Mutex
	threads []fakeThread
}

type fakeThread struct{ title, prompt, status string }

func (f *fakeT3) run(_ context.Context, stdin, _ string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch strings.Join(args[:2], " ") {
	case "thread start":
		title := args[slices.Index(args, "--title")+1]
		f.threads = append(f.threads, fakeThread{title: title, prompt: stdin, status: "running"})
		return fmt.Appendf(nil, `{"threadId":"th-%d"}`, len(f.threads)), nil
	case "thread show":
		var n int
		_, _ = fmt.Sscanf(args[len(args)-1], "th-%d", &n)
		return fmt.Appendf(nil, `{"thread":{"status":%q}}`, f.threads[n-1].status), nil
	}
	return nil, fmt.Errorf("unexpected t3 call: %v", args)
}

// started returns the threads started so far.
func (f *fakeT3) started() []fakeThread {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.threads)
}

// idle marks the thread with the title as done working.
func (f *fakeT3) idle(title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.threads {
		if f.threads[i].title == title {
			f.threads[i].status = "idle"
		}
	}
}

func setup(t *testing.T) (dir string, gh *fakeGitHub, t3 *fakeT3) {
	t.Helper()
	dir, gh, _, t3 = setupWith(t, config.TrackerGitHub)
	return dir, gh, t3
}

// setupWith writes the example configuration for the trackers, wired to a
// fake GitHub, a fake acli and a fake t3 CLI.
func setupWith(t *testing.T, trackers ...string) (dir string, gh *fakeGitHub, jf *jiratest.Fake, t3 *fakeT3) {
	t.Helper()
	gh = &fakeGitHub{status: map[string]string{"i1": "Ready", "i2": "Ready", "i3": "Ready"}, labels: map[string][]string{}, assignees: map[string][]string{}}
	claimDelay = 0
	t.Cleanup(func() { claimDelay = worker.DefaultClaimDelay })
	ghSrv := httptest.NewServer(gh)
	t.Cleanup(ghSrv.Close)

	// The t3 launcher only has to exist; t3Run answers in its place.
	t3 = &fakeT3{}
	t3Run = t3.run
	t.Cleanup(func() { t3Run = nil })
	t3Home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(t3Home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(t3Home, "bin", "t3"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("T3CODE_HOME", t3Home)

	jf = jiratest.New(
		&jiratest.Issue{ID: "1", Key: "TEAM-1", Summary: "Jira one", Status: "Ready", Description: "Build it."},
		&jiratest.Issue{ID: "2", Key: "TEAM-2", Summary: "Jira two", Status: "Ready"},
		&jiratest.Issue{ID: "3", Key: "TEAM-3", Summary: "Later", Status: "To Do"},
	)
	jiraRun = jf.Run
	t.Cleanup(func() { jiraRun = nil })

	dir = t.TempDir()
	cfg := config.Example(trackers...)
	if slices.Contains(trackers, config.TrackerGitHub) {
		cfg = strings.Replace(cfg, "  owner: my-org\n", "  owner: acme\n  api_url: "+ghSrv.URL+"\n", 1)
		if !strings.Contains(cfg, ghSrv.URL) {
			t.Fatal("could not patch the example config")
		}
	}
	cfg = strings.Replace(cfg, "concurrency: 2", "concurrency: 2\nstate_file: "+filepath.Join(dir, "state.json"), 1)
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "test-token")
	t.Setenv("T3AW_WEBHOOK_URL", "")
	return dir, gh, jf, t3
}

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := New(BuildInfo{Version: "1.0.0-test", Commit: "c", Date: "d"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestRunOnce(t *testing.T) {
	dir, gh, t3 := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)

	out, err := run(t, "run", "--once", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	threads := t3.started()
	if len(threads) != 2 {
		t.Fatalf("expected 2 threads, got %d\n%s", len(threads), out)
	}
	if gh.status["i1"] != "In Progress" || gh.status["i2"] != "In Progress" || gh.status["i3"] != "Ready" {
		t.Errorf("statuses = %v", gh.status)
	}
	if threads[0].title != "#1 Issue i1" {
		t.Errorf("title = %q", threads[0].title)
	}
	if p := threads[0].prompt; !strings.Contains(p, "acme/app#1") || !strings.Contains(p, "`o-q`") {
		t.Errorf("prompt = %s", p)
	}

	// Agent finished #1: next run starts #3.
	gh.status["i1"] = "In Review"
	t3.idle("#1 Issue i1")
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(t3.started()); n != 3 || gh.status["i3"] != "In Progress" {
		t.Fatalf("expected #3 to start, threads=%d statuses=%v", n, gh.status)
	}

	out, err = run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Sessions started by t3aw: 2 of 2", "acme/app#2", "acme/app#3", "Ready queue: 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
}

func TestPinnedToOtherWorker(t *testing.T) {
	dir, gh, t3 := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)
	if err := os.WriteFile(filepath.Join(dir, config.LocalFileName), []byte("worker_id: b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gh.labels["I_i1"] = []string{"t3aw:a"} // worker a started #1 earlier

	out, err := run(t, "run", "--once", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(t3.started()); n != 2 || gh.status["i1"] != "Ready" || gh.status["i2"] != "In Progress" || gh.status["i3"] != "In Progress" {
		t.Fatalf("#1 must wait for worker a: threads=%d statuses=%v", n, gh.status)
	}
	if got := gh.labels["I_i2"]; !slices.Equal(got, []string{"t3aw:b"}) {
		t.Errorf("labels of #2 = %v", got)
	}

	out, err = run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Pinned to other workers: 1", "acme/app#1  Issue i1  (waits for worker a)", "Worker id: b"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
}

func TestAssignee(t *testing.T) {
	dir, gh, jf, t3 := setupWith(t, config.TrackerGitHub, config.TrackerJira)
	cfgPath := filepath.Join(dir, config.FileName)
	gh.assignees["I_i1"] = []string{"amy"} // another user's issue
	jf.SetAssignee("TEAM-2", &jiratest.User{Name: "Amy", Email: "amy@example.com"})

	out, err := run(t, "validate", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	both := " (assigned to the work items it starts; work items assigned to other users are left alone)"
	for _, want := range []string{"assignee:    robot" + both, "assignee:    robot@example.com" + both} {
		if !strings.Contains(out, want) {
			t.Errorf("validate output missing %q:\n%s", want, out)
		}
	}
	out, err = run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Assigned to other users: 2", "acme/app#1  Issue i1  (assigned to amy)", "TEAM-2  Jira two  (assigned to Amy)", "Ready queue: 3"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}

	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(t3.started()); n != 2 || gh.status["i1"] != "Ready" || jf.Status("TEAM-2") != "Ready" {
		t.Fatalf("the issues of other users must wait: threads=%d statuses=%v TEAM-2 %s", n, gh.status, jf.Status("TEAM-2"))
	}
	if got := gh.assignees["I_i2"]; !slices.Equal(got, []string{"robot"}) {
		t.Errorf("assignees of #2 = %v", got)
	}
	if a := jf.Assignee("TEAM-1"); a == nil || a.Email != "robot@example.com" {
		t.Errorf("assignee of TEAM-1 = %+v", a)
	}

	// Without the restriction, the other user's issue is next.
	if err := os.WriteFile(filepath.Join(dir, config.LocalFileName), []byte("assignee: {skip_others: false}\nconcurrency: 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = run(t, "validate", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "assignee:    robot (assigned to the work items it starts)\n") {
		t.Errorf("validate (%v):\n%s", err, out)
	}
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := gh.assignees["I_i1"]; gh.status["i1"] != "In Progress" || !slices.Equal(got, []string{"amy", "robot"}) {
		t.Errorf("status %s, assignees of #1 = %v", gh.status["i1"], got)
	}
}

func TestBlockedIssueIsNotStarted(t *testing.T) {
	dir, gh, t3 := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)
	gh.blockedBy = map[string][]int{"I_i1": {9}} // #1 is blocked by the open #9

	// A second workflow with the same ready status lists no item twice.
	local := filepath.Join(dir, config.LocalFileName)
	if err := os.WriteFile(local, []byte("github:\n  workflows:\n    again:\n      prompt: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"[github/again]", "Ready queue: 2", "Blocked by unfinished work items: 1", "acme/app#1  Issue i1  (blocked by acme/app#9)"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}

	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(t3.started()); n != 2 || gh.status["i1"] != "Ready" || gh.status["i2"] != "In Progress" || gh.status["i3"] != "In Progress" {
		t.Fatalf("#1 must wait for #9: threads=%d statuses=%v", n, gh.status)
	}
	if len(gh.labels["I_i1"]) != 0 {
		t.Errorf("a blocked issue must not be pinned: %v", gh.labels["I_i1"])
	}
}

func TestValidateAndPrompt(t *testing.T) {
	dir, _, _ := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)

	out, err := run(t, "validate", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "OK") || !strings.Contains(out, "dispatcher:  cli ") || !strings.Contains(out, "thread start … "+dir) {
		t.Errorf("validate output:\n%s", out)
	}
	t.Setenv("T3AW_WEBHOOK_URL", "http://127.0.0.1:3773/api/hooks/h/token")
	if _, err := run(t, "validate", "-c", cfgPath); err == nil || !strings.Contains(err.Error(), "webhook dispatcher was removed") {
		t.Errorf("a leftover webhook URL must stop validate, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.LocalFileName), []byte("dispatcher: {type: cli}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "validate", "-c", cfgPath); err != nil {
		t.Errorf("an explicit type: cli must ignore the variable: %v\n%s", err, out)
	}
	_ = os.Remove(filepath.Join(dir, config.LocalFileName))
	t.Setenv("T3AW_WEBHOOK_URL", "")

	out, err = run(t, "prompt", "--issue", "2", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "acme/app#2 – Issue i2") {
		t.Errorf("issue prompt:\n%s", out)
	}
	out, err = run(t, "prompt", "--issue", "2", "--resume", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "acme/app#2 is back in \"Ready\"") {
		t.Errorf("resume prompt:\n%s", out)
	}
	if _, err := run(t, "prompt", "--resume", "-c", cfgPath); err == nil {
		t.Error("--resume without --issue must fail")
	}
	if _, err := run(t, "prompt", "-c", cfgPath); err == nil {
		t.Error("prompt without flags must fail")
	}
	if _, err := run(t, "prompt", "--issue", "99", "-c", cfgPath); err == nil {
		t.Error("unknown issue must fail")
	}
}

func TestValidateReportsUnknownStatus(t *testing.T) {
	dir, _, _ := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)
	raw, _ := os.ReadFile(cfgPath)
	_ = os.WriteFile(cfgPath, bytes.Replace(raw, []byte("question: Needs Info"), []byte("question: Waiting"), 1), 0o644)
	_, err := run(t, "validate", "-c", cfgPath)
	if err == nil || !strings.Contains(err.Error(), `"Waiting"`) || !strings.Contains(err.Error(), `available options`) {
		t.Fatalf("got %v", err)
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	if out, err := run(t, "init", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := run(t, "init", dir); err == nil {
		t.Error("second init must refuse to overwrite")
	}
	if _, err := run(t, "init", "--force", dir); err != nil {
		t.Error(err)
	}
	if _, err := config.Load(filepath.Join(dir, config.FileName)); err != nil {
		t.Errorf("generated config invalid: %v", err)
	}
	out, err := run(t, "init", "--force", "--tracker", "jira", "--tracker", "github", dir)
	if err != nil || !strings.Contains(out, "jira.project") || !strings.Contains(out, "github.owner") {
		t.Fatalf("%v\n%s", err, out)
	}
	cfg, err := config.Load(filepath.Join(dir, config.FileName))
	if err != nil || len(cfg.Trackers()) != 2 {
		t.Errorf("generated config: %v", err)
	}
	if _, err := run(t, "init", "--force", "--tracker", "trello", dir); err == nil || !strings.Contains(err.Error(), "unknown tracker") {
		t.Errorf("unknown tracker must fail, got %v", err)
	}
}

func TestRunOnceJira(t *testing.T) {
	dir, _, jf, t3 := setupWith(t, config.TrackerJira)
	cfgPath := filepath.Join(dir, config.FileName)

	out, err := run(t, "run", "--once", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	threads := t3.started()
	if len(threads) != 2 || jf.Status("TEAM-1") != "In Progress" || jf.Status("TEAM-2") != "In Progress" {
		t.Fatalf("threads=%d statuses %s %s\n%s", len(threads), jf.Status("TEAM-1"), jf.Status("TEAM-2"), out)
	}
	if threads[0].title != "TEAM-1 Jira one" {
		t.Errorf("title = %q", threads[0].title)
	}
	if p := threads[0].prompt; !strings.Contains(p, "acli jira workitem transition --key TEAM-1") || strings.Contains(p, "gh project") {
		t.Errorf("prompt = %s", p)
	}

	jf.SetStatus("TEAM-1", "Needs Info")
	out, err = run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"[jira] Team (TEAM)", "Sessions started by t3aw: 2 of 2", "TEAM-1  Needs Info", "Needs Info           1", "Ready queue: 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}

	jf.SetStatus("TEAM-1", "Ready")
	for _, q := range []string{"TEAM-1", "team-1", "1"} {
		out, err = run(t, "prompt", "--issue", q, "-c", cfgPath)
		if err != nil || !strings.Contains(out, "Work item: TEAM-1 – Jira one") {
			t.Errorf("prompt --issue %s (%v):\n%s", q, err, out)
		}
	}
	out, err = run(t, "validate", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "[jira]") || !strings.Contains(out, "site:        acme.atlassian.net") || !strings.Contains(out, `query:       project = "TEAM"`) {
		t.Errorf("validate (%v):\n%s", err, out)
	}
}

func TestBothTrackers(t *testing.T) {
	dir, gh, jf, t3 := setupWith(t, config.TrackerGitHub, config.TrackerJira)
	cfgPath := filepath.Join(dir, config.FileName)

	out, err := run(t, "validate", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "[github]") || !strings.Contains(out, "[jira]") || !strings.Contains(out, "shared by github, jira") {
		t.Fatalf("validate (%v):\n%s", err, out)
	}
	if _, err := run(t, "prompt", "--issue", "1", "-c", cfgPath); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("#1 and TEAM-1 must be ambiguous, got %v", err)
	}

	// Only Jira.
	if out, err := run(t, "run", "--once", "--tracker", "jira", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(t3.started()); n != 2 || gh.status["i1"] != "Ready" || jf.Status("TEAM-2") != "In Progress" {
		t.Fatalf("only Jira must start: threads=%d github=%v", n, gh.status)
	}

	// Both: the two Jira sessions fill the shared slots.
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := len(t3.started()); n != 2 {
		t.Fatalf("no free slot, threads=%d", n)
	}
	jf.SetStatus("TEAM-1", "In Review")
	t3.idle("TEAM-1 Jira one")
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if threads := t3.started(); len(threads) != 3 || gh.status["i1"] != "In Progress" || threads[2].title != "#1 Issue i1" {
		t.Fatalf("GitHub must get the free slot: threads=%v statuses=%v", threads, gh.status)
	}
	out, err = run(t, "status", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "Sessions started by t3aw: 2 of 2") || !strings.Contains(out, "acme/app#1") || !strings.Contains(out, "TEAM-2") {
		t.Errorf("status (%v):\n%s", err, out)
	}

	if _, err := run(t, "run", "--once", "--tracker", "trello", "-c", cfgPath); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("unknown --tracker must fail, got %v", err)
	}
}

func TestTakesOverLegacyStateFile(t *testing.T) {
	dir, _, _, _ := setupWith(t, config.TrackerGitHub)
	cfgPath := filepath.Join(dir, config.FileName)
	raw, _ := os.ReadFile(cfgPath)
	cfg := strings.Replace(string(raw), "state_file: "+filepath.Join(dir, "state.json")+"\n", "", 1)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	legacy, err := state.LegacyGitHubPath("github.com", "acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(legacy), 0o755)
	old := `{"version":1,"project":"https://github.com/orgs/acme/projects/1","claims":{"i1":{"item_id":"i1","issue":"acme/app#1","dispatcher":"webhook","claimed_at":"2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(legacy, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	newPath, _ := state.DefaultPath(cfgPath)
	if !strings.Contains(out, "Sessions started by t3aw: 1 of 2") || !strings.Contains(out, "acme/app#1") || !strings.Contains(out, newPath) {
		t.Errorf("the running session must survive the upgrade:\n%s", out)
	}
}

func TestConfigReloaderRetriesFailedChange(t *testing.T) {
	dir, _, jf, _ := setupWith(t, config.TrackerJira)
	path := filepath.Join(dir, config.FileName)
	g := &globals{configPath: path, build: BuildInfo{Version: "test"}}
	e, err := g.setup(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(path)
	reload := g.configReloader(e, configContent(path))
	if cfg, _, err := reload(context.Background()); cfg != nil || err != nil {
		t.Fatalf("unchanged config reloaded: %v %v", cfg, err)
	}

	changed := strings.Replace(string(original), "concurrency: 2", "concurrency: 3", 1)
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	jiraRun = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("acli down") }
	if _, _, err := reload(context.Background()); err == nil {
		t.Fatal("expected the outage to be reported")
	}
	if cfg, _, err := reload(context.Background()); cfg != nil || err != nil {
		t.Fatalf("the same failure must be reported once: %v %v", cfg, err)
	}
	jiraRun = jf.Run
	cfg, sources, err := reload(context.Background())
	if err != nil || cfg == nil || cfg.Concurrency != 3 || len(sources) != 1 || sources[0].Dispatcher == nil {
		t.Fatalf("change not taken over after the outage: %v %v", cfg, err)
	}
	if cfg, _, err := reload(context.Background()); cfg != nil || err != nil {
		t.Fatalf("adopted config reloaded again: %v %v", cfg, err)
	}
}

func TestJiraReviewWorkflow(t *testing.T) {
	dir, _, jf, t3 := setupWith(t, config.TrackerJira)
	jf.Statuses = append(jf.Statuses, "Reviewing", "Approved")
	cfgPath := filepath.Join(dir, config.FileName)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(raw), "  project: TEAM\n", `  project: TEAM
  workflows:
    review:
      statuses: {ready: In Review, in_progress: Reviewing, question: Needs Info, changes: Ready, approved: Approved}
      prompt: "Review {{.issue.key}}"
`, 1)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := run(t, "validate", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "[jira/review]") || !strings.Contains(out, "shared by jira, jira/review") {
		t.Fatalf("validate (%v):\n%s", err, out)
	}
	if out, err := run(t, "prompt", "--issue", "TEAM-1", "-c", cfgPath); err != nil || !strings.Contains(out, "TEAM-1") || strings.HasPrefix(out, "Review") {
		t.Errorf("the main workflow's prompt (%v):\n%s", err, out)
	}
	if out, err := run(t, "prompt", "--issue", "TEAM-1", "--tracker", "jira/review", "-c", cfgPath); err != nil || out != "Review TEAM-1" {
		t.Errorf("the review's prompt (%v): %q", err, out)
	}

	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	jf.SetStatus("TEAM-1", "In Review")
	t3.idle("TEAM-1 Jira one")
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	threads := t3.started()
	if len(threads) != 3 || threads[2].title != "review: TEAM-1 Jira one" || threads[2].prompt != "Review TEAM-1" || jf.Status("TEAM-1") != "Reviewing" {
		t.Fatalf("the review must start in its own thread: threads=%v status=%s", threads, jf.Status("TEAM-1"))
	}
	out, err = run(t, "status", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "[jira/review]") || !strings.Contains(out, "ready: In Review") || !strings.Contains(out, "Sessions started by t3aw: 2 of 2") {
		t.Errorf("status (%v):\n%s", err, out)
	}
	// The review's claim blocks TEAM-1 also while only the main workflow runs.
	if out, err = run(t, "status", "--tracker", "jira", "-c", cfgPath); err != nil || !strings.Contains(out, "TEAM-1  (jira/review is not watched)") {
		t.Errorf("status of the main workflow (%v):\n%s", err, out)
	}
}

func TestConcurrencyGroupsInValidateAndStatus(t *testing.T) {
	dir, _, _, _ := setupWith(t, config.TrackerJira)
	cfgPath := filepath.Join(dir, config.FileName)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(raw), "concurrency: 2\n", "concurrency_groups: {build: {concurrency: 1, workflows: [jira]}}\n", 1)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "validate", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "concurrency: no overall limit") || !strings.Contains(out, "group build: at most 1 (shared by jira)") {
		t.Fatalf("validate (%v):\n%s", err, out)
	}
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = run(t, "status", "-c", cfgPath)
	if err != nil || !strings.Contains(out, "Sessions started by t3aw: 1\n") || !strings.Contains(out, "group build: 1 of at most 1") {
		t.Errorf("status (%v):\n%s", err, out)
	}
}
