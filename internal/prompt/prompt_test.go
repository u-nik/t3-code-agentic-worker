package prompt

import (
	"strings"
	"testing"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
)

func fixture() (*github.Project, Statuses, Worker) {
	p := &github.Project{
		ID: "PVT_1", Host: "github.com", Owner: "acme", Number: 3, Title: "Roadmap", URL: "https://github.com/orgs/acme/projects/3",
		StatusField: github.Field{ID: "PVTSSF_1", Name: "Status", Options: []github.Option{
			{ID: "o1", Name: "Ready"}, {ID: "o2", Name: "In Progress"}, {ID: "o3", Name: "Needs Info"},
			{ID: "o4", Name: "In Review"}, {ID: "o5", Name: "Blocked"},
		}},
	}
	st := Statuses{
		Names: map[string]string{"ready": "Ready", "in_progress": "In Progress", "question": "Needs Info", "review": "In Review", "failed": "Blocked"},
		IDs:   map[string]string{"ready": "o1", "in_progress": "o2", "question": "o3", "review": "o4", "failed": "o5"},
		All:   p.StatusField.OptionNames(),
	}
	return p, st, Worker{Name: "t3aw", Version: "1.2.3"}
}

func TestRenderIssue(t *testing.T) {
	p, st, w := fixture()
	item := github.Item{ID: "PVTI_9", Issue: &github.Issue{
		NodeID: "I_9", Number: 9, Title: "Größe ändern!", URL: "https://github.com/acme/app/issues/9",
		Repository: "acme/app", RepoOwner: "acme", RepoName: "app", Labels: []string{"bug", "ui"},
	}}
	data := Build(p, item, "Body text", st, w)
	out, err := Render("prompt", `#{{.issue.number}} {{.issue.slug}} [{{join .issue.labels ","}}] {{.status.question}}={{.status_id.question}} {{.project.status_field_id}} {{.issue.item_id}} {{join .statuses "|"}} {{.worker.version}}`, data)
	if err != nil {
		t.Fatal(err)
	}
	want := "#9 groesse-aendern [bug,ui] Needs Info=o3 PVTSSF_1 PVTI_9 Ready|In Progress|Needs Info|In Review|Blocked 1.2.3"
	if out != want {
		t.Errorf("got  %q\nwant %q", out, want)
	}
}

func TestMissingKeyIsError(t *testing.T) {
	p, st, w := fixture()
	_, err := Render("prompt", "{{.status.does_not_exist}}", Sample(p, st, w))
	if err == nil {
		t.Fatal("expected error for unknown key")
	}
	_, err = Render("prompt", "{{.issue.titel}}", Sample(p, st, w))
	if err == nil {
		t.Fatal("expected error for misspelled issue key")
	}
}

func TestPlaceholders(t *testing.T) {
	p, st, w := fixture()
	out, err := Render("prompt", `Issue {{.issue.number}} in {{.issue.repository}} labels {{join .issue.labels ", "}} -> {{.status.review}}`, Placeholders(p, st, w))
	if err != nil {
		t.Fatal(err)
	}
	want := "Issue {{body.issue.number}} in {{body.issue.repository}} labels {{body.issue.labels}} -> In Review"
	if out != want {
		t.Errorf("got  %q\nwant %q", out, want)
	}
}

func TestDefaultPromptRendersInAllModes(t *testing.T) {
	p, st, w := fixture()
	for name, data := range map[string]Data{"sample": Sample(p, st, w), "placeholders": Placeholders(p, st, w)} {
		out, err := Render("prompt", config.DefaultPrompt, data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, want := range []string{"--single-select-option-id", "Needs Info", "`o3`", "PVTSSF_1"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q", name, want)
			}
		}
		if strings.Contains(out, "GH_HOST") {
			t.Errorf("%s: GH_HOST hint must only appear for enterprise hosts", name)
		}
	}
	p.Host = "acme.ghe.com"
	out, _ := Render("prompt", config.DefaultPrompt, Sample(p, st, w))
	if !strings.Contains(out, "GH_HOST=acme.ghe.com") {
		t.Error("missing GH_HOST hint for enterprise host")
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Add login page":                               "add-login-page",
		"  Fix: crash on start!! ":                     "fix-crash-on-start",
		"Übersetzung für Größen":                       "uebersetzung-fuer-groessen",
		"日本語":                                          "",
		"a very long title that keeps going and going": "a-very-long-title-that-keeps-going-and-g",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFuncs(t *testing.T) {
	out, err := Render("t", `{{default "none" .x}}|{{upper "a"}}|{{indent 2 "a\nb"}}`, Data{"x": ""})
	if err != nil {
		t.Fatal(err)
	}
	if out != "none|A|  a\n  b" {
		t.Errorf("got %q", out)
	}
}
