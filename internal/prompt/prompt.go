// Package prompt renders the prompt, title and branch templates. The data
// comes from the tracker plugins; this package only assembles the parts all
// trackers share.
package prompt

import (
	"fmt"
	"reflect"
	"strings"
	"text/template"
	"unicode"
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

// Statuses maps status roles to status names and, where the tracker has
// them, status ids.
type Statuses struct {
	Names map[string]string // role -> status name
	IDs   map[string]string // role -> status (option) id
	All   []string          // all status names, in workflow order
}

// New assembles the template data of one work item: issue and project come
// from the tracker, the rest is the same for every tracker.
func New(tracker string, project, issue map[string]any, st Statuses, w Worker) Data {
	status := map[string]any{}
	for k, v := range st.Names {
		status[k] = v
	}
	statusID := map[string]any{}
	for k, v := range st.IDs {
		statusID[k] = v
	}
	return Data{
		"tracker":   tracker,
		"issue":     issue,
		"project":   project,
		"status":    status,
		"status_id": statusID,
		"statuses":  NonNil(st.All),
		"worker":    map[string]any{"name": w.Name, "version": w.Version},
	}
}

// PlaceholderIssue returns issue data where every field is a T3 Code webhook
// placeholder such as {{body.issue.number}}. Rendering the prompt with it
// yields a prompt for a T3 Code scheduled task with a webhook trigger: the
// instructions stay trusted, T3 Code fills in issue data.
func PlaceholderIssue(fields []string) map[string]any {
	issue := map[string]any{}
	for _, k := range fields {
		issue[k] = "{{body.issue." + k + "}}"
	}
	return issue
}

// NonNil returns s, or an empty slice instead of nil so that templates and
// JSON get [] instead of null.
func NonNil(s []string) []string {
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
