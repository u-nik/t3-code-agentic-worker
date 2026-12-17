// Package jiratest provides a fake Atlassian CLI (acli) for tests. It mimics
// the behaviour t3aw relies on, including the quirks of the real CLI: errors
// in the user's language, and `transition` exiting successfully when the
// transition failed.
package jiratest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Issue is a work item of the fake Jira.
type Issue struct {
	ID       string
	Key      string
	Summary  string
	Status   string
	Labels   []string
	Assignee *User
	Reporter string
	// Description is any JSON value: an ADF document or a string.
	Description any
	// BlockedBy lists the keys of the work items this one "is blocked by".
	// The blockers see the link from their side ("blocks").
	BlockedBy []string
}

// User is an Atlassian account.
type User struct {
	Name string
	// Email is the account's email address; empty if Jira hides it.
	Email string
}

// Fake is an in-memory Jira behind a fake acli.
type Fake struct {
	mu   sync.Mutex
	Site string
	// Me is the account acli is logged in with. Without an email address,
	// `acli jira auth status` shows none.
	Me          User
	ProjectKey  string
	ProjectName string
	// Statuses are the status names Jira knows; Done are the ones in the
	// "done" category.
	Statuses []string
	Done     []string
	// Issues in rank order.
	Issues []*Issue
	// NoTransition lists work item keys whose transitions Jira refuses.
	NoTransition map[string]bool
	// LoggedOut makes `acli jira auth status` fail.
	LoggedOut bool
	// SearchDown makes searches for work items fail, as if Jira were down.
	SearchDown bool
	// Calls records every call as a single string.
	Calls []string
}

// New returns a fake with the project TEAM and a typical workflow.
func New(issues ...*Issue) *Fake {
	return &Fake{
		Site:        "acme.atlassian.net",
		Me:          User{Name: "Robot", Email: "robot@example.com"},
		ProjectKey:  "TEAM",
		ProjectName: "Team",
		Statuses:    []string{"To Do", "Ready", "In Progress", "Needs Info", "In Review", "Blocked", "Done"},
		Done:        []string{"Done"},
		Issues:      issues,
	}
}

// Status returns the status of a work item.
func (f *Fake) Status(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.Issues {
		if is.Key == key {
			return is.Status
		}
	}
	return ""
}

// SetSearchDown switches failing searches on or off.
func (f *Fake) SetSearchDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.SearchDown = down
}

// SetStatus changes the status of a work item, as a human or the agent would.
func (f *Fake) SetStatus(key, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.Issues {
		if is.Key == key {
			is.Status = status
		}
	}
}

// Transitions returns the "KEY=Status" transitions made through acli.
func (f *Fake) Transitions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.Calls {
		if strings.HasPrefix(c, "jira workitem transition ") {
			args := strings.Fields(c)
			out = append(out, flagValue(args, "--key")+"="+quotedStatus(c))
		}
	}
	return out
}

func quotedStatus(call string) string {
	i := strings.Index(call, "--status ")
	if i < 0 {
		return ""
	}
	rest := call[i+len("--status "):]
	if j := strings.Index(rest, " --yes"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// Run implements jira.RunFunc.
func (f *Fake) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, strings.Join(args, " "))
	cmd := strings.Join(args[:min(3, len(args))], " ")
	switch cmd {
	case "jira auth status":
		if f.LoggedOut {
			return nil, errors.New("exit status 1: not logged in")
		}
		email := ""
		if f.Me.Email != "" {
			email = "  Email: " + f.Me.Email + "\n"
		}
		return []byte("✓ Authenticated\n  Site: " + f.Site + "\n" + email + "  Authentication Type: oauth\n"), nil
	case "jira project view":
		if !strings.EqualFold(flagValue(args, "--key"), f.ProjectKey) {
			return nil, errors.New("exit status 1: Es konnte kein Projekt mit Schlüssel gefunden werden")
		}
		return json.Marshal(map[string]any{"id": "10000", "key": f.ProjectKey, "name": f.ProjectName})
	case "jira workitem search":
		return f.search(args)
	case "jira workitem view":
		return f.view(args)
	case "jira workitem transition":
		return f.transition(args)
	case "jira workitem edit":
		return f.edit(args)
	case "jira workitem assign":
		return f.assign(args)
	case "jira workitem comment":
		return []byte("✓ Comment added to " + flagValue(args, "--key") + "\n"), nil
	}
	return nil, fmt.Errorf("exit status 1: fake acli: unexpected command %q", strings.Join(args, " "))
}

var (
	statusIn = regexp.MustCompile(`(?i)status\s+in\s+\(([^)]*)\)`)
	statusEq = regexp.MustCompile(`(?i)status\s*=\s*("(?:[^"\\]|\\.)*")`)
	quoted   = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
)

func unquote(s string) string {
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(s)
}

func (f *Fake) search(args []string) ([]byte, error) {
	if f.SearchDown {
		return nil, errors.New("exit status 1: Jira is unavailable")
	}
	jql := flagValue(args, "--jql")
	var wanted []string
	for _, m := range statusIn.FindAllStringSubmatch(jql, -1) {
		for _, q := range quoted.FindAllStringSubmatch(m[1], -1) {
			wanted = append(wanted, unquote(q[1]))
		}
	}
	for _, m := range statusEq.FindAllStringSubmatch(jql, -1) {
		wanted = append(wanted, unquote(m[1][1:len(m[1])-1]))
	}
	for _, s := range wanted {
		if f.canonical(s) == "" {
			return nil, fmt.Errorf("exit status 1: failed to parse JQL query: der wert '%s' existiert nicht für das feld 'status'", strings.ToLower(s))
		}
	}
	var out []map[string]any
	for _, is := range f.Issues {
		if len(wanted) > 0 && !slices.ContainsFunc(wanted, func(s string) bool { return strings.EqualFold(s, is.Status) }) {
			continue
		}
		out = append(out, f.issueJSON(is, false))
	}
	if slices.Contains(args, "--count") {
		return []byte(fmt.Sprintf("✓ Number of work items in the search: %d\n", len(out))), nil
	}
	if out == nil {
		out = []map[string]any{}
	}
	return json.MarshalIndent(out, "", "  ")
}

func (f *Fake) view(args []string) ([]byte, error) {
	key := args[3]
	for _, is := range f.Issues {
		if is.Key == key {
			return json.Marshal(f.issueJSON(is, true))
		}
	}
	return nil, errors.New("exit status 1: Die Vorgänge existieren nicht oder sie haben keine Berechtigung sie zu sehen")
}

func (f *Fake) transition(args []string) ([]byte, error) {
	key, status := flagValue(args, "--key"), flagValue(args, "--status")
	result := func(ok bool, msg string) ([]byte, error) {
		st, n := "FAILURE", 0
		if ok {
			st, n = "SUCCESS", 1
		}
		return json.Marshal(map[string]any{
			"results":      []map[string]any{{"status": st, "message": msg, "id": key}},
			"totalCount":   1,
			"successCount": n,
		})
	}
	name := f.canonical(status)
	if name == "" || f.NoTransition[key] {
		return result(false, "No allowed transitions found for given status")
	}
	for _, is := range f.Issues {
		if is.Key == key {
			is.Status = name
			return result(true, "")
		}
	}
	return result(false, "Issue does not exist")
}

// Labels returns the labels of a work item.
func (f *Fake) Labels(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.Issues {
		if is.Key == key {
			return slices.Clone(is.Labels)
		}
	}
	return nil
}

// edit supports adding (--labels) and removing (--remove-labels) labels.
func (f *Fake) edit(args []string) ([]byte, error) {
	key := flagValue(args, "--key")
	for _, is := range f.Issues {
		if is.Key != key {
			continue
		}
		for _, l := range strings.Split(flagValue(args, "--labels"), ",") {
			if l != "" && !slices.Contains(is.Labels, l) {
				is.Labels = append(is.Labels, l)
			}
		}
		for _, l := range strings.Split(flagValue(args, "--remove-labels"), ",") {
			is.Labels = slices.DeleteFunc(is.Labels, func(x string) bool { return x == l })
		}
		return []byte("✓ Work item " + key + " updated\n"), nil
	}
	return nil, errors.New("exit status 1: Die Vorgänge existieren nicht oder sie haben keine Berechtigung sie zu sehen")
}

// Assignee returns the assignee of a work item, nil if it has none.
func (f *Fake) Assignee(key string) *User {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.Issues {
		if is.Key == key && is.Assignee != nil {
			u := *is.Assignee
			return &u
		}
	}
	return nil
}

// SetAssignee assigns a work item to a user, nil for nobody, as a human
// would.
func (f *Fake) SetAssignee(key string, u *User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, is := range f.Issues {
		if is.Key == key {
			is.Assignee = u
		}
	}
}

// assign supports --assignee @me and --remove-assignee.
func (f *Fake) assign(args []string) ([]byte, error) {
	key := flagValue(args, "--key")
	for _, is := range f.Issues {
		if is.Key != key {
			continue
		}
		switch {
		case slices.Contains(args, "--remove-assignee"):
			is.Assignee = nil
		case flagValue(args, "--assignee") == "@me":
			me := f.Me
			is.Assignee = &me
		default:
			return nil, fmt.Errorf("exit status 1: fake acli: unsupported assignee in %q", strings.Join(args, " "))
		}
		return []byte("✓ Work item " + key + " assigned\n"), nil
	}
	return nil, errors.New("exit status 1: Die Vorgänge existieren nicht oder sie haben keine Berechtigung sie zu sehen")
}

func (f *Fake) canonical(status string) string {
	for _, s := range f.Statuses {
		if strings.EqualFold(s, status) {
			return s
		}
	}
	return ""
}

func (f *Fake) statusJSON(is *Issue) map[string]any {
	category := "indeterminate"
	if slices.ContainsFunc(f.Done, func(s string) bool { return strings.EqualFold(s, is.Status) }) {
		category = "done"
	}
	return map[string]any{"name": strings.ToUpper(is.Status), "statusCategory": map[string]any{"key": category}}
}

// linksJSON returns the "Blocks" links of a work item the way Jira shows
// them on it: "is blocked by" with inwardIssue, "blocks" with outwardIssue.
func (f *Fake) linksJSON(is *Issue) []any {
	blocks := map[string]any{"name": "Blocks", "inward": "is blocked by", "outward": "blocks"}
	linked := func(o *Issue) map[string]any {
		return map[string]any{"id": o.ID, "key": o.Key, "fields": map[string]any{"summary": o.Summary, "status": f.statusJSON(o)}}
	}
	links := []any{}
	for _, o := range f.Issues {
		if slices.Contains(is.BlockedBy, o.Key) {
			links = append(links, map[string]any{"type": blocks, "inwardIssue": linked(o)})
		}
		if slices.Contains(o.BlockedBy, is.Key) {
			links = append(links, map[string]any{"type": blocks, "outwardIssue": linked(o)})
		}
	}
	return links
}

func (f *Fake) issueJSON(is *Issue, withDescription bool) map[string]any {
	labels := is.Labels
	if labels == nil {
		labels = []string{}
	}
	fields := map[string]any{
		"summary":   is.Summary,
		"status":    f.statusJSON(is),
		"labels":    labels,
		"issuetype": map[string]any{"name": "Story"},
		"priority":  map[string]any{"name": "Medium"},
	}
	if a := is.Assignee; a != nil {
		u := map[string]any{"accountId": "id-" + strings.ToLower(strings.ReplaceAll(a.Name, " ", "-")), "displayName": a.Name}
		if a.Email != "" {
			u["emailAddress"] = a.Email
		}
		fields["assignee"] = u
	}
	if is.Reporter != "" {
		fields["reporter"] = map[string]any{"displayName": is.Reporter}
	}
	if withDescription {
		fields["description"] = is.Description
		// acli refuses issuelinks in searches; only views have them.
		fields["issuelinks"] = f.linksJSON(is)
	}
	return map[string]any{"id": is.ID, "key": is.Key, "fields": fields}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}
