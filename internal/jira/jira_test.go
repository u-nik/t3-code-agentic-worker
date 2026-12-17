package jira

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/jira/jiratest"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

var roles = map[string]string{"ready": "Ready", "in_progress": "In Progress", "question": "needs info", "review": "In Review", "failed": "Blocked"}

func fake() *jiratest.Fake {
	return jiratest.New(
		&jiratest.Issue{ID: "1", Key: "TEAM-1", Summary: "First", Status: "Ready", Labels: []string{"agent"}, Reporter: "Grace",
			Description: map[string]any{"type": "doc", "version": 1, "content": []any{
				map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Do it."}}},
			}}},
		&jiratest.Issue{ID: "2", Key: "TEAM-2", Summary: "Backlog item", Status: "To Do"},
		&jiratest.Issue{ID: "3", Key: "TEAM-3", Summary: "Waiting", Status: "Needs Info"},
		&jiratest.Issue{ID: "4", Key: "TEAM-4", Summary: "Done", Status: "Done"},
	)
}

func open(t *testing.T, f *jiratest.Fake, o Options) *Tracker {
	t.Helper()
	o.Run = f.Run
	if o.Project == "" {
		o.Project = "team"
	}
	if o.Statuses == nil {
		o.Statuses = roles
	}
	tr, err := Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestOpenAndItems(t *testing.T) {
	f := fake()
	tr := open(t, f, Options{JQL: "labels = agent", OrderBy: "Rank ASC"})
	p := tr.Project()
	if p.Title != "Team (TEAM)" || p.URL != "https://acme.atlassian.net/browse/TEAM" {
		t.Errorf("project = %+v", p)
	}
	if got := tr.Statuses().All; !reflect.DeepEqual(got, []string{"Ready", "In Progress", "needs info", "In Review", "Blocked"}) {
		t.Errorf("statuses in workflow order = %v", got)
	}
	want := `project = "TEAM" AND status in ("Ready", "In Progress", "needs info", "In Review", "Blocked") AND (labels = agent) ORDER BY Rank ASC`
	if tr.Query() != want {
		t.Errorf("query\n got %s\nwant %s", tr.Query(), want)
	}
	items, err := tr.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("only items in a configured status, got %+v", items)
	}
	first := items[0]
	if first.ID != "jira:1" || first.Ref != "TEAM-1" || first.Number != 1 || first.URL != "https://acme.atlassian.net/browse/TEAM-1" || !first.HasLabel("AGENT") {
		t.Errorf("item = %+v", first)
	}
	// Jira returns "READY"/"NEEDS INFO"; the tracker reports the configured spelling.
	if first.Status != "Ready" || items[1].Status != "needs info" || !first.Open() {
		t.Errorf("statuses: %q %q", first.Status, items[1].Status)
	}
	body, err := tr.Body(context.Background(), first)
	if err != nil || body != "Do it." {
		t.Errorf("body = %q, %v", body, err)
	}
}

func TestDoneIsClosed(t *testing.T) {
	f := fake()
	tr := open(t, f, Options{Statuses: map[string]string{"ready": "Ready", "in_progress": "In Progress", "question": "Needs Info", "review": "Done"}})
	items, _ := tr.Items(context.Background())
	var done []string
	for _, it := range items {
		if it.Closed {
			done = append(done, it.Ref)
		}
	}
	if !reflect.DeepEqual(done, []string{"TEAM-4"}) {
		t.Errorf("closed = %v", done)
	}
}

func TestOpenErrors(t *testing.T) {
	f := fake()
	_, err := Open(context.Background(), Options{Project: "TEAM", Run: f.Run, Statuses: map[string]string{"ready": "Selected", "in_progress": "In Progress", "question": "Wait"}})
	if err == nil || !strings.Contains(err.Error(), `statuses.ready: "Selected"`) || !strings.Contains(err.Error(), `statuses.question: "Wait"`) || strings.Contains(err.Error(), "in_progress") {
		t.Fatalf("unknown statuses: %v", err)
	}
	// Statuses of other workflows are watched too and must exist.
	if all := open(t, fake(), Options{Others: []string{"Done"}}).Statuses().All; !slices.Contains(all, "Done") {
		t.Errorf("watched statuses = %v", all)
	}
	_, err = Open(context.Background(), Options{Project: "TEAM", Run: fake().Run, Statuses: roles, Others: []string{"Reviewing"}})
	if err == nil || !strings.Contains(err.Error(), `"Reviewing" (of another workflow`) {
		t.Fatalf("unknown status of another workflow: %v", err)
	}

	f = fake()
	f.LoggedOut = true
	if _, err := Open(context.Background(), Options{Project: "TEAM", Run: f.Run, Statuses: roles}); err == nil || !strings.Contains(err.Error(), "acli jira auth login") {
		t.Fatalf("logged out: %v", err)
	}
	// With a configured site acli's login is not asked for the site.
	tr := open(t, f, Options{Site: "https://other.atlassian.net/"})
	if tr.ProjectData()["site"] != "other.atlassian.net" {
		t.Errorf("site = %v", tr.ProjectData()["site"])
	}

	if _, err := Open(context.Background(), Options{Project: "NOPE", Run: fake().Run, Statuses: roles}); err == nil || !strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("unknown project: %v", err)
	}
}

func TestSetStatus(t *testing.T) {
	f := fake()
	tr := open(t, f, Options{})
	items, _ := tr.Items(context.Background())
	it := items[0]
	if err := tr.SetStatus(context.Background(), it, "in_progress"); err != nil {
		t.Fatal(err)
	}
	if f.Status("TEAM-1") != "In Progress" {
		t.Errorf("status = %s", f.Status("TEAM-1"))
	}
	// Already there: no transition.
	it.Status = "In Progress"
	if err := tr.SetStatus(context.Background(), it, "in_progress"); err != nil {
		t.Fatal(err)
	}
	if got := f.Transitions(); !reflect.DeepEqual(got, []string{"TEAM-1=In Progress"}) {
		t.Errorf("transitions = %v", got)
	}
	// acli exits successfully when the workflow has no such transition.
	f.NoTransition = map[string]bool{"TEAM-1": true}
	err := tr.SetStatus(context.Background(), it, "review")
	if err == nil || !strings.Contains(err.Error(), "No allowed transitions") {
		t.Fatalf("refused transition must fail, got %v", err)
	}
	if err := tr.SetStatus(context.Background(), it, "nope"); err == nil {
		t.Error("unknown role must fail")
	}
}

func TestIssueDataAndDefaultPrompts(t *testing.T) {
	tr := open(t, fake(), Options{})
	items, _ := tr.Items(context.Background())
	data := tr.IssueData(items[0], "Do it.")
	if data["key"] != "TEAM-1" || data["number"] != 1 || data["author"] != "Grace" || data["slug"] != "first" || data["type"] != "Story" {
		t.Errorf("issue data = %v", data)
	}
	w := prompt.Worker{Name: "t3aw", Version: "1"}
	it, body := tr.Sample()
	sample := prompt.New(Name, tr.ProjectData(), tr.IssueData(it, body), tr.Statuses(), w)
	for _, tmpl := range []string{config.DefaultPrompts[Name], config.DefaultResumePrompts[Name], config.DefaultTitles[Name]} {
		out, err := prompt.Render("prompt", tmpl, sample)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "gh project") || strings.Contains(out, "<no value>") {
			t.Errorf("GitHub instructions in the Jira prompt:\n%s", out)
		}
	}
	out, _ := prompt.Render("prompt", config.DefaultPrompts[Name], sample)
	for _, want := range []string{"acli jira workitem transition --key TEAM-42", `"needs info"`, "feature/TEAM-42-sample-work-item"} {
		if !strings.Contains(out, want) {
			t.Errorf("prompt misses %q:\n%s", want, out)
		}
	}
}

func TestQuote(t *testing.T) {
	if got := Quote(`In "Review" \ now`); got != `"In \"Review\" \\ now"` {
		t.Errorf("got %s", got)
	}
}

func TestTransitionOutput(t *testing.T) {
	a := &ACLI{Command: "acli", Timeout: 1, Run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte("not json"), nil
	}}
	if err := a.Transition(context.Background(), "TEAM-1", "Done"); err == nil {
		t.Error("unexpected output must fail")
	}
}

func TestADFText(t *testing.T) {
	doc := `{"type":"doc","version":1,"content":[
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Goal"}]},
		{"type":"paragraph","content":[
			{"type":"text","text":"Use "},{"type":"text","text":"acli","marks":[{"type":"code"}]},
			{"type":"text","text":" and "},{"type":"text","text":"docs","marks":[{"type":"link","attrs":{"href":"https://x.test"}}]},
			{"type":"hardBreak"},{"type":"mention","attrs":{"text":"@Ada"}},{"type":"text","text":" ","marks":[]},
			{"type":"emoji","attrs":{"shortName":":ok:","text":"👍"}}]},
		{"type":"bulletList","content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]},
				{"type":"orderedList","attrs":{"order":3},"content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"nested"}]}]}]}]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"two","marks":[{"type":"strong"}]}]}]}]},
		{"type":"taskList","content":[{"type":"taskItem","attrs":{"state":"DONE"},"content":[{"type":"text","text":"done"}]}]},
		{"type":"codeBlock","attrs":{"language":"go"},"content":[{"type":"text","text":"x := 1"}]},
		{"type":"blockquote","content":[{"type":"paragraph","content":[{"type":"text","text":"quoted"}]}]},
		{"type":"table","content":[
			{"type":"tableRow","content":[{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"A"}]}]},{"type":"tableHeader","content":[{"type":"paragraph","content":[{"type":"text","text":"B"}]}]}]},
			{"type":"tableRow","content":[{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"1"}]}]},{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"2|3"}]}]}]}]},
		{"type":"mediaSingle","content":[{"type":"media","attrs":{"alt":"shot.png"}}]},
		{"type":"rule"}]}`
	want := "## Goal\n\n" +
		"Use `acli` and [docs](https://x.test)\n@Ada 👍\n\n" +
		"- one\n  3. nested\n- **two**\n\n" +
		"- [x] done\n\n" +
		"```go\nx := 1\n```\n\n" +
		"> quoted\n\n" +
		"| A | B |\n| --- | --- |\n| 1 | 2\\|3 |\n\n" +
		"[attachment: shot.png]\n\n" +
		"---"
	if got := ADFText(json.RawMessage(doc)); got != want {
		t.Errorf("got\n%s\n\nwant\n%s", got, want)
	}
	if got := ADFText(json.RawMessage(`"plain text"`)); got != "plain text" {
		t.Errorf("string description = %q", got)
	}
	if got := ADFText(json.RawMessage(`null`)); got != "" {
		t.Errorf("null description = %q", got)
	}
}

func TestBlockersFromIssueLinks(t *testing.T) {
	// The shape of `acli jira workitem view KEY --fields issuelinks --json`.
	const view = `{"id":"10045","key":"TEAM-45","fields":{"issuelinks":[
		{"id":"1","type":{"name":"Blocks","inward":"is blocked by","outward":"blocks"},
		 "inwardIssue":{"key":"TEAM-44","fields":{"summary":"Tokens","status":{"name":"In Arbeit","statusCategory":{"key":"indeterminate"}}}}},
		{"id":"2","type":{"name":"Blocks","inward":"is blocked by","outward":"blocks"},
		 "inwardIssue":{"key":"TEAM-40","fields":{"summary":"Done","status":{"name":"Fertig","statusCategory":{"key":"done"}}}}},
		{"id":"3","type":{"name":"Blocks","inward":"is blocked by","outward":"blocks"},
		 "outwardIssue":{"key":"TEAM-46","fields":{"summary":"Blocked by me","status":{"name":"Backlog","statusCategory":{"key":"new"}}}}},
		{"id":"4","type":{"name":"Relates","inward":"relates to","outward":"relates to"},
		 "inwardIssue":{"key":"TEAM-47","fields":{"summary":"Related","status":{"name":"Backlog","statusCategory":{"key":"new"}}}}},
		{"id":"5","type":{"name":"Abhängigkeit","inward":"is blocked by","outward":"blocks"},
		 "inwardIssue":{"key":"OPS-3","fields":{"summary":"Renamed type","status":{"name":"Backlog","statusCategory":{"key":"new"}}}}}]}}`
	var args []string
	a := &ACLI{Command: "acli", Timeout: time.Second, Run: func(_ context.Context, _ string, a ...string) ([]byte, error) {
		args = a
		return []byte(view), nil
	}}
	got, err := a.Blockers(context.Background(), "TEAM-45")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"TEAM-44", "OPS-3"}) {
		t.Errorf("blockers = %v", got)
	}
	if strings.Join(args, " ") != "jira workitem view TEAM-45 --fields issuelinks --json" {
		t.Errorf("args = %v", args)
	}
}

func TestTrackerBlockedBy(t *testing.T) {
	f := fake()
	f.Issues[0].BlockedBy = []string{"TEAM-3", "TEAM-4"} // TEAM-4 is done
	tr := open(t, f, Options{})
	items, _ := tr.Items(context.Background())
	for _, it := range items {
		got, err := tr.BlockedBy(context.Background(), it)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]string{"TEAM-1": {"TEAM-3"}}[it.Ref]
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: blocked by %v, want %v", it.Ref, got, want)
		}
	}
	f.SetStatus("TEAM-3", "Done")
	if got, _ := tr.BlockedBy(context.Background(), items[0]); got != nil {
		t.Errorf("blocker done: blocked by %v", got)
	}
}

func TestAssignees(t *testing.T) {
	f := fake()
	f.Issues[0].Assignee = &jiratest.User{Name: "Amy", Email: "Amy@Example.com"}
	f.Issues[2].Assignee = &jiratest.User{Name: "Bob"} // email address hidden

	// Without User, acli's login is only asked for the site.
	if me := open(t, f, Options{}).Me(); me.ID != "" {
		t.Errorf("me = %+v", me)
	}
	tr := open(t, f, Options{User: true, Site: "acme.atlassian.net"})
	if me := tr.Me(); me != (tracker.User{ID: "robot@example.com", Name: "robot@example.com"}) {
		t.Errorf("me = %+v", me)
	}
	items, err := tr.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := items[0].Assignees; len(got) != 1 || got[0] != (tracker.User{ID: "amy@example.com", Name: "Amy"}) {
		t.Errorf("assignees of TEAM-1 = %+v", got)
	}
	if got := items[1].Assignees; len(got) != 1 || got[0].ID != "" || got[0].Is(tracker.User{}) || got[0].String() != "Bob" {
		t.Errorf("assignees of TEAM-3 = %+v", got)
	}
	if err := tr.Assign(context.Background(), items[0]); err != nil {
		t.Fatal(err)
	}
	got, err := tr.Assignees(context.Background(), items[0])
	if err != nil || len(got) != 1 || !got[0].Is(tr.Me()) || got[0].Name != "Robot" {
		t.Errorf("assignees after Assign = %+v, %v", got, err)
	}
	if last := f.Calls[len(f.Calls)-2]; last != "jira workitem assign --key TEAM-1 --assignee @me --yes" {
		t.Errorf("assign call = %q", last)
	}
	f.SetAssignee("TEAM-1", nil)
	if got, err := tr.Assignees(context.Background(), items[0]); err != nil || got != nil {
		t.Errorf("unassigned: %+v, %v", got, err)
	}

	// acli shows no email address: Me cannot be known.
	f = fake()
	f.Me.Email = ""
	if _, err := Open(context.Background(), Options{Project: "TEAM", Run: f.Run, Statuses: roles, User: true}); err == nil || !strings.Contains(err.Error(), "no email address") {
		t.Fatalf("got %v", err)
	}
	if _, err := Open(context.Background(), Options{Project: "TEAM", Run: f.Run, Statuses: roles}); err != nil {
		t.Fatalf("without User the email address is not needed: %v", err)
	}
}

func TestComment(t *testing.T) {
	f := fake()
	tr := open(t, f, Options{})
	if err := tr.Comment(context.Background(), tracker.Item{Ref: "TEAM-1"}, "why it is blocked"); err != nil {
		t.Fatal(err)
	}
	if last := f.Calls[len(f.Calls)-1]; last != "jira workitem comment create --key TEAM-1 --body why it is blocked" {
		t.Errorf("comment call = %q", last)
	}
}

func TestSearchArgs(t *testing.T) {
	f := fake()
	tr := open(t, f, Options{})
	if _, err := tr.Items(context.Background()); err != nil {
		t.Fatal(err)
	}
	last := f.Calls[len(f.Calls)-1]
	for _, want := range []string{"--paginate", "--json", "--fields key,summary,status"} {
		if !strings.Contains(last, want) {
			t.Errorf("search call %q misses %q", last, want)
		}
	}
	if !slices.ContainsFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, "jira auth status") }) {
		t.Error("the site must come from acli without jira.site")
	}
}
