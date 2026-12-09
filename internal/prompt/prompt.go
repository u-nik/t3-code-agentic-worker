// Package prompt builds template data for an issue and renders the prompt,
// title and branch templates.
package prompt

import (
	"fmt"
	"reflect"
	"strings"
	"text/template"
	"unicode"

	"github.com/u-nik/t3-code-agentic-worker/internal/github"
)

// Data is the template data. Keys mirror the JSON body sent to webhooks, so
// {{.issue.number}} in a template corresponds to {{body.issue.number}} in a
// T3 Code webhook task prompt.
type Data map[string]any

// Worker identifies this program in template data.
type Worker struct {
	Name    string
	Version string
}

// Statuses maps status roles to option names and option ids.
type Statuses struct {
	Names map[string]string // role -> option name
	IDs   map[string]string // role -> option id
	All   []string          // all option names of the field
}

// IssueFields lists the keys of .issue, in documentation order.
var IssueFields = []string{
	"number", "title", "body", "url", "slug", "repository", "repo_owner",
	"repo_name", "labels", "assignees", "author", "item_id", "node_id",
}

// Build returns template data for a concrete issue.
func Build(p *github.Project, item github.Item, body string, st Statuses, w Worker) Data {
	is := item.Issue
	issue := map[string]any{
		"number":     is.Number,
		"title":      is.Title,
		"body":       body,
		"url":        is.URL,
		"slug":       Slug(is.Title),
		"repository": is.Repository,
		"repo_owner": is.RepoOwner,
		"repo_name":  is.RepoName,
		"labels":     nonNil(is.Labels),
		"assignees":  nonNil(is.Assignees),
		"author":     is.Author,
		"item_id":    item.ID,
		"node_id":    is.NodeID,
	}
	return base(p, st, w, issue)
}

// Placeholders returns template data where every issue-specific value is a
// T3 Code webhook placeholder such as {{body.issue.number}}. Rendering the
// prompt with it yields a prompt for a T3 Code scheduled task with a webhook
// trigger: the instructions stay trusted, T3 Code fills in issue data.
func Placeholders(p *github.Project, st Statuses, w Worker) Data {
	issue := map[string]any{}
	for _, k := range IssueFields {
		issue[k] = "{{body.issue." + k + "}}"
	}
	return base(p, st, w, issue)
}

// Sample returns template data for a made-up issue, used to validate templates.
func Sample(p *github.Project, st Statuses, w Worker) Data {
	item := github.Item{
		ID: "PVTI_sample",
		Issue: &github.Issue{
			NodeID: "I_sample", Number: 42, Title: "Sample issue", URL: "https://github.com/acme/app/issues/42",
			Repository: "acme/app", RepoOwner: "acme", RepoName: "app", Author: "octocat",
			Labels: []string{"enhancement"}, Assignees: []string{"octocat"},
		},
	}
	return Build(p, item, "Sample body", st, w)
}

func base(p *github.Project, st Statuses, w Worker, issue map[string]any) Data {
	status := map[string]any{}
	for k, v := range st.Names {
		status[k] = v
	}
	statusID := map[string]any{}
	for k, v := range st.IDs {
		statusID[k] = v
	}
	return Data{
		"issue": issue,
		"project": map[string]any{
			"id":              p.ID,
			"host":            p.Host,
			"owner":           p.Owner,
			"number":          p.Number,
			"title":           p.Title,
			"url":             p.URL,
			"status_field":    p.StatusField.Name,
			"status_field_id": p.StatusField.ID,
		},
		"status":    status,
		"status_id": statusID,
		"statuses":  nonNil(st.All),
		"worker":    map[string]any{"name": w.Name, "version": w.Version},
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Render executes a template with the data. Unknown keys are errors.
func Render(name, text string, data Data) (string, error) {
	t, err := template.New(name).Option("missingkey=error").Funcs(funcs).Parse(text)
	if err != nil {
		return "", fmt.Errorf("%s template: %w", name, err)
	}
	var b strings.Builder
	if err := t.Execute(&b, map[string]any(data)); err != nil {
		return "", fmt.Errorf("%s template: %w", name, err)
	}
	return b.String(), nil
}

var funcs = template.FuncMap{
	"join":  join,
	"lower": strings.ToLower,
	"upper": strings.ToUpper,
	"trim":  strings.TrimSpace,
	"slug":  Slug,
	"indent": func(n int, s string) string {
		pad := strings.Repeat(" ", n)
		return pad + strings.ReplaceAll(s, "\n", "\n"+pad)
	},
	"default": func(def, v any) any {
		if v == nil || reflect.ValueOf(v).IsZero() {
			return def
		}
		return v
	},
}

// join joins a list. A plain string (e.g. a webhook placeholder) is returned
// unchanged so templates work in both modes.
func join(v any, sep string) string {
	switch x := v.(type) {
	case string:
		return x
	case []string:
		return strings.Join(x, sep)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = fmt.Sprint(e)
		}
		return strings.Join(parts, sep)
	default:
		return fmt.Sprint(v)
	}
}

// Slug turns a title into a short, branch-safe slug.
func Slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(transliterate(s)) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := b.String()
	if len(out) > 40 {
		out = out[:40]
	}
	return strings.Trim(out, "-")
}

var translit = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss")

func transliterate(s string) string { return translit.Replace(s) }
