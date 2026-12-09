package prompt

import (
	"testing"
)

func fixture() Data {
	st := Statuses{
		Names: map[string]string{"ready": "Ready", "in_progress": "In Progress", "question": "Needs Info", "review": "In Review", "failed": "Blocked"},
		IDs:   map[string]string{"ready": "o1", "in_progress": "o2", "question": "o3", "review": "o4", "failed": "o5"},
		All:   []string{"Ready", "In Progress", "Needs Info", "In Review", "Blocked"},
	}
	project := map[string]any{"title": "Roadmap", "status_field_id": "PVTSSF_1"}
	issue := map[string]any{"number": 9, "title": "Größe ändern!", "slug": Slug("Größe ändern!"), "labels": []string{"bug", "ui"}, "item_id": "PVTI_9"}
	return New("github", project, issue, st, Worker{Name: "t3aw", Version: "1.2.3"})
}

func TestRender(t *testing.T) {
	out, err := Render("prompt", `{{.tracker}} #{{.issue.number}} {{.issue.slug}} [{{join .issue.labels ","}}] {{.status.question}}={{.status_id.question}} {{.project.status_field_id}} {{.issue.item_id}} {{join .statuses "|"}} {{.worker.version}}`, fixture())
	if err != nil {
		t.Fatal(err)
	}
	want := "github #9 groesse-aendern [bug,ui] Needs Info=o3 PVTSSF_1 PVTI_9 Ready|In Progress|Needs Info|In Review|Blocked 1.2.3"
	if out != want {
		t.Errorf("got  %q\nwant %q", out, want)
	}
}

func TestMissingKeyIsError(t *testing.T) {
	if _, err := Render("prompt", "{{.status.does_not_exist}}", fixture()); err == nil {
		t.Fatal("expected error for unknown key")
	}
	if _, err := Render("prompt", "{{.issue.titel}}", fixture()); err == nil {
		t.Fatal("expected error for misspelled issue key")
	}
}

func TestPlaceholderIssue(t *testing.T) {
	data := New("jira", map[string]any{}, PlaceholderIssue([]string{"key", "labels"}), Statuses{Names: map[string]string{"review": "In Review"}}, Worker{})
	out, err := Render("prompt", `Work item {{.issue.key}} labels {{join .issue.labels ", "}} -> {{.status.review}}`, data)
	if err != nil {
		t.Fatal(err)
	}
	want := "Work item {{body.issue.key}} labels {{body.issue.labels}} -> In Review"
	if out != want {
		t.Errorf("got  %q\nwant %q", out, want)
	}
	if data["statuses"] == nil {
		t.Error("statuses must be an empty list, not nil")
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
