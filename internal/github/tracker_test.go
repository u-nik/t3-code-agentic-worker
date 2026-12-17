package github

import (
	"context"
	"strings"
	"testing"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

func fixtureProject() *Project {
	return &Project{
		ID: "PVT_1", Host: "github.com", Owner: "acme", Number: 3, Title: "Roadmap", URL: "https://github.com/orgs/acme/projects/3",
		StatusField: Field{ID: "PVTSSF_1", Name: "Status", Options: []Option{
			{ID: "o1", Name: "Ready"}, {ID: "o2", Name: "In Progress"}, {ID: "o3", Name: "Needs Info"},
			{ID: "o4", Name: "In Review"}, {ID: "o5", Name: "Blocked"},
		}},
	}
}

var roles = map[string]string{"ready": "Ready", "in_progress": "In Progress", "question": "Needs Info", "review": "In Review", "failed": "Blocked"}

type fakeBoard struct {
	items []Item
	sets  []string
}

func (b *fakeBoard) Items(context.Context, *Project) ([]Item, error) { return b.items, nil }
func (b *fakeBoard) IssueBody(_ context.Context, id string) (string, error) {
	return "body of " + id, nil
}
func (b *fakeBoard) SetStatus(_ context.Context, _ *Project, itemID, optionID string) error {
	b.sets = append(b.sets, itemID+"="+optionID)
	return nil
}
func (b *fakeBoard) IssueLabels(_ context.Context, id string) ([]string, error) {
	return []string{"labels of " + id}, nil
}
func (b *fakeBoard) AddLabel(_ context.Context, is *Issue, name string) error {
	b.sets = append(b.sets, is.NodeID+"+"+name)
	return nil
}
func (b *fakeBoard) RemoveLabel(_ context.Context, is *Issue, name string) error {
	b.sets = append(b.sets, is.NodeID+"-"+name)
	return nil
}
func (b *fakeBoard) Blockers(_ context.Context, id string) ([]string, error) {
	return []string{"blockers of " + id}, nil
}
func (b *fakeBoard) Viewer(context.Context) (Viewer, error) {
	return Viewer{ID: "U_robot", Login: "Robot"}, nil
}
func (b *fakeBoard) IssueAssignees(_ context.Context, id string) ([]string, error) {
	return []string{"amy", "assignee of " + id}, nil
}
func (b *fakeBoard) AddAssignee(_ context.Context, id, user string) error {
	b.sets = append(b.sets, id+"@"+user)
	return nil
}
func (b *fakeBoard) AddComment(_ context.Context, id, body string) error {
	b.sets = append(b.sets, id+":"+body)
	return nil
}

func TestResolveStatusesUnknown(t *testing.T) {
	_, err := ResolveStatuses(map[string]string{"ready": "Todo"}, fixtureProject())
	if err == nil || !strings.Contains(err.Error(), `"Todo"`) || !strings.Contains(err.Error(), `"In Review"`) {
		t.Fatalf("got %v", err)
	}
}

func TestTrackerItemsAndStatus(t *testing.T) {
	board := &fakeBoard{items: []Item{
		{ID: "i1", Status: "Ready", Issue: &Issue{NodeID: "I1", Number: 1, Title: "One", State: "OPEN", Repository: "acme/app", Labels: []string{"bug"}}},
		{ID: "i2", Status: "Ready"}, // draft issue: left out
		{ID: "i3", Status: "Done", Archived: true, Issue: &Issue{NodeID: "I3", Number: 3, State: "CLOSED", Repository: "acme/app"}},
	}}
	tr, err := NewTracker(board, fixtureProject(), roles)
	if err != nil {
		t.Fatal(err)
	}
	items, err := tr.Items(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Ref != "acme/app#1" || !items[0].Open() || !items[0].HasLabel("BUG") || items[0].Repository != "acme/app" {
		t.Fatalf("items = %+v", items)
	}
	if !items[1].Closed || !items[1].Removed {
		t.Errorf("closed and archived item = %+v", items[1])
	}
	if err := tr.SetStatus(context.Background(), items[0], "question"); err != nil {
		t.Fatal(err)
	}
	if err := tr.SetStatus(context.Background(), items[0], "nope"); err == nil {
		t.Error("unknown role must fail")
	}
	if len(board.sets) != 1 || board.sets[0] != "i1=o3" {
		t.Errorf("sets = %v", board.sets)
	}
	if body, _ := tr.Body(context.Background(), items[0]); body != "body of I1" {
		t.Errorf("body = %q", body)
	}
	if refs, err := tr.BlockedBy(context.Background(), items[0]); err != nil || len(refs) != 1 || refs[0] != "blockers of I1" {
		t.Errorf("blocked by = %v, %v", refs, err)
	}
	data := tr.IssueData(items[0], "b")
	if data["item_id"] != "i1" || data["node_id"] != "I1" || data["ref"] != "acme/app#1" || data["slug"] != "one" {
		t.Errorf("issue data = %v", data)
	}
}

func TestTrackerAssignees(t *testing.T) {
	board := &fakeBoard{items: []Item{
		{ID: "i1", Status: "Ready", Issue: &Issue{NodeID: "I1", Number: 1, State: "OPEN", Repository: "acme/app", Assignees: []string{"amy"}}},
	}}
	tr, err := NewTracker(board, fixtureProject(), roles)
	if err != nil {
		t.Fatal(err)
	}
	items, _ := tr.Items(context.Background())
	if a := items[0].Assignees; len(a) != 1 || !a[0].Is(tracker.User{ID: "AMY"}) || a[0].String() != "amy" {
		t.Errorf("assignees = %+v", a)
	}
	if me := tr.Me(); me.ID != "" {
		t.Errorf("me before LoadUser = %+v", me)
	}
	if err := tr.Assign(context.Background(), items[0]); err == nil {
		t.Error("assigning without the token's user must fail")
	}
	if err := tr.LoadUser(context.Background()); err != nil {
		t.Fatal(err)
	}
	if me := tr.Me(); me != (tracker.User{ID: "Robot", Name: "Robot"}) {
		t.Errorf("me = %+v", me)
	}
	if err := tr.Assign(context.Background(), items[0]); err != nil {
		t.Fatal(err)
	}
	if len(board.sets) != 1 || board.sets[0] != "I1@U_robot" {
		t.Errorf("sets = %v", board.sets)
	}
	got, err := tr.Assignees(context.Background(), items[0])
	if err != nil || tracker.Names(got) != "amy, assignee of I1" {
		t.Errorf("assignees = %v, %v", got, err)
	}
}

func TestDefaultPromptRenders(t *testing.T) {
	tr, err := NewTracker(&fakeBoard{}, fixtureProject(), roles)
	if err != nil {
		t.Fatal(err)
	}
	w := prompt.Worker{Name: "t3aw", Version: "1"}
	it, body := tr.Sample()
	data := prompt.New(Name, tr.ProjectData(), tr.IssueData(it, body), tr.Statuses(), w)
	for _, tmpl := range []string{config.DefaultPrompts[Name], config.DefaultResumePrompts[Name]} {
		out, err := prompt.Render("prompt", tmpl, data)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"--single-select-option-id", "Needs Info", "`o3`"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q", want)
			}
		}
		if strings.Contains(out, "GH_HOST") {
			t.Error("GH_HOST hint must only appear for enterprise hosts")
		}
	}
	p := fixtureProject()
	p.Host = "acme.ghe.com"
	tr, _ = NewTracker(&fakeBoard{}, p, roles)
	it, body = tr.Sample()
	out, _ := prompt.Render("prompt", config.DefaultPrompts[Name], prompt.New(Name, tr.ProjectData(), tr.IssueData(it, body), tr.Statuses(), w))
	if !strings.Contains(out, "GH_HOST=acme.ghe.com") {
		t.Error("missing GH_HOST hint for enterprise host")
	}
}
