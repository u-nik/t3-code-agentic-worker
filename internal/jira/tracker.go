// Package jira is the Jira plugin: it watches a Jira project through the
// Atlassian CLI (acli) and implements tracker.Tracker.
package jira

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

// Name is the key of the Jira tracker in the configuration.
const Name = "jira"

// idPrefix keeps Jira item ids apart from other trackers' ids in the state.
const idPrefix = "jira:"

// Options select the Jira project the tracker watches.
type Options struct {
	// Project is the project key, e.g. TEAM.
	Project string
	// JQL optionally narrows down the work items, e.g. "labels = agent".
	JQL string
	// OrderBy is the priority order, e.g. "Rank ASC" (board order).
	OrderBy string
	// Site is the Jira site (acme.atlassian.net). Empty: the site acli is
	// logged in to.
	Site    string
	Command string
	Timeout time.Duration
	// Statuses maps status roles to Jira status names.
	Statuses map[string]string
	// Others are the status names of the project's other enabled workflows.
	// They are polled too, so that a work item in one of them stays on the
	// board and keeps its earlier session.
	Others []string
	// User finds out the account acli is logged in with (Tracker.Me), to
	// assign work items to it and to recognize the ones assigned to it.
	User bool
	// Run replaces the command runner (tests).
	Run RunFunc
}

// Tracker is the Jira plugin. It implements tracker.Tracker.
type Tracker struct {
	acli      *ACLI
	project   ProjectInfo
	site      string
	jql       string
	orderBy   string
	statuses  prompt.Statuses
	canonical map[string]string // lower-case status name -> configured name
	me        tracker.User
}

var _ tracker.Tracker = (*Tracker)(nil)

// roleOrder is the order statuses are listed in (`t3aw status`).
var roleOrder = []string{"ready", "in_progress", "question", "review", "failed"}

// Open checks acli, loads the project and checks the status names and the
// query against Jira.
func Open(ctx context.Context, o Options) (*Tracker, error) {
	command := o.Command
	if command == "" {
		command = "acli"
	}
	if o.Run == nil {
		p, err := exec.LookPath(command)
		if err != nil {
			return nil, fmt.Errorf("%q not found: install the Atlassian CLI (https://developer.atlassian.com/cloud/acli/) or set jira.command to its full path", command)
		}
		command = p
	}
	if o.Timeout <= 0 {
		o.Timeout = 60 * time.Second
	}
	a := &ACLI{Command: command, Timeout: o.Timeout, Run: o.Run}
	t := &Tracker{acli: a, site: NormalizeSite(o.Site), jql: strings.TrimSpace(o.JQL), orderBy: strings.TrimSpace(o.OrderBy)}
	if t.site == "" || o.User {
		acc, err := a.Account(ctx)
		if err != nil {
			if t.site == "" {
				err = fmt.Errorf("%w, or set jira.site", err)
			}
			return nil, err
		}
		if t.site == "" {
			if acc.Site == "" {
				return nil, errors.New("acli jira auth status: no site in the output; set jira.site")
			}
			t.site = acc.Site
		}
		if o.User {
			// auth status shows no account id; assignees are matched by the
			// email address of the login.
			if acc.Email == "" {
				return nil, errors.New("acli jira auth status: no email address in the output; t3aw needs it to recognize the work items assigned to you (or set assignee.assign and assignee.skip_others to false)")
			}
			t.me = tracker.User{ID: strings.ToLower(acc.Email), Name: acc.Email}
		}
	}
	p, err := a.Project(ctx, strings.ToUpper(strings.TrimSpace(o.Project)))
	if err != nil {
		return nil, fmt.Errorf("loading Jira project %s: %w", o.Project, err)
	}
	t.project = p
	if err := t.resolveStatuses(ctx, o.Statuses, o.Others); err != nil {
		return nil, err
	}
	return t, nil
}

// resolveStatuses checks every configured status name and the query in one
// search; only if that fails, it looks for the culprit.
func (t *Tracker) resolveStatuses(ctx context.Context, roles map[string]string, others []string) error {
	st := prompt.Statuses{Names: map[string]string{}, IDs: map[string]string{}}
	t.canonical = map[string]string{}
	watch := func(name string) {
		if _, ok := t.canonical[strings.ToLower(name)]; !ok {
			t.canonical[strings.ToLower(name)] = name
			st.All = append(st.All, name)
		}
	}
	for _, role := range orderedRoles(roles) {
		st.Names[role] = roles[role]
		watch(roles[role])
	}
	for _, name := range others {
		watch(name)
	}
	t.statuses = st
	err := t.acli.Check(ctx, t.scope())
	if err == nil {
		return nil
	}
	var missing []string
	for _, role := range orderedRoles(roles) {
		if t.acli.Check(ctx, "status = "+Quote(roles[role])) != nil {
			missing = append(missing, fmt.Sprintf("statuses.%s: %q", role, roles[role]))
		}
	}
	for _, name := range others {
		if t.acli.Check(ctx, "status = "+Quote(name)) != nil {
			missing = append(missing, fmt.Sprintf("%q (of another workflow; fix it or set its enabled: false)", name))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("statuses not found in Jira (%s):\n  - %s", t.site, strings.Join(missing, "\n  - "))
	}
	if t.jql != "" {
		return fmt.Errorf("the Jira query for project %s failed (check jira.jql): %w", t.project.Key, err)
	}
	return fmt.Errorf("the Jira query for project %s failed: %w", t.project.Key, err)
}

// orderedRoles returns the roles in workflow order, unknown roles sorted at
// the end.
func orderedRoles(roles map[string]string) []string {
	out := make([]string, 0, len(roles))
	for _, r := range roleOrder {
		if _, ok := roles[r]; ok {
			out = append(out, r)
		}
	}
	var rest []string
	for r := range roles {
		if !contains(roleOrder, r) {
			rest = append(rest, r)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// scope is the JQL for all work items the worker looks at: the project's
// work items in a configured status, narrowed down by jira.jql.
func (t *Tracker) scope() string {
	names := make([]string, len(t.statuses.All))
	for i, n := range t.statuses.All {
		names[i] = Quote(n)
	}
	q := fmt.Sprintf("project = %s AND status in (%s)", Quote(t.project.Key), strings.Join(names, ", "))
	if t.jql != "" {
		q += " AND (" + t.jql + ")"
	}
	return q
}

// Query returns the JQL the tracker polls with.
func (t *Tracker) Query() string {
	if t.orderBy == "" {
		return t.scope()
	}
	return t.scope() + " ORDER BY " + t.orderBy
}

// Quote returns s as a JQL string literal.
func Quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// Name implements tracker.Tracker.
func (t *Tracker) Name() string { return Name }

// Project implements tracker.Tracker.
func (t *Tracker) Project() tracker.Project {
	return tracker.Project{
		Title: fmt.Sprintf("%s (%s)", t.project.Name, t.project.Key),
		URL:   t.projectURL(),
		Info:  []string{"site: " + t.site, "query: " + t.Query()},
	}
}

func (t *Tracker) projectURL() string { return "https://" + t.site + "/browse/" + t.project.Key }

// Statuses implements tracker.Tracker.
func (t *Tracker) Statuses() prompt.Statuses { return t.statuses }

// Items implements tracker.Tracker: the work items in a configured status,
// in the configured order.
func (t *Tracker) Items(ctx context.Context) ([]tracker.Item, error) {
	issues, err := t.acli.Search(ctx, t.Query())
	if err != nil {
		return nil, err
	}
	items := make([]tracker.Item, 0, len(issues))
	for i := range issues {
		items = append(items, t.item(&issues[i]))
	}
	return items, nil
}

func (t *Tracker) item(is *Issue) tracker.Item {
	status := is.Status()
	// Jira matches status names case-insensitively; use the configured
	// spelling so that the worker can compare names.
	if c, ok := t.canonical[strings.ToLower(status)]; ok {
		status = c
	}
	id := is.ID
	if id == "" {
		id = is.Key
	}
	return tracker.Item{
		ID:        idPrefix + id,
		Ref:       is.Key,
		Number:    keyNumber(is.Key),
		Title:     is.Fields.Summary,
		URL:       "https://" + t.site + "/browse/" + is.Key,
		Status:    status,
		Closed:    is.Done(),
		Labels:    is.Fields.Labels,
		Assignees: is.Fields.Assignee.users(),
		Raw:       is,
	}
}

// keyNumber returns 12 for TEAM-12.
func keyNumber(key string) int {
	i := strings.LastIndexByte(key, '-')
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(key[i+1:])
	return n
}

// Body implements tracker.Tracker.
func (t *Tracker) Body(ctx context.Context, it tracker.Item) (string, error) {
	return t.acli.Description(ctx, it.Ref)
}

// SetStatus implements tracker.Tracker.
func (t *Tracker) SetStatus(ctx context.Context, it tracker.Item, role string) error {
	name, ok := t.statuses.Names[role]
	if !ok {
		return fmt.Errorf("no status configured for role %s", role)
	}
	if strings.EqualFold(it.Status, name) {
		return nil
	}
	return t.acli.Transition(ctx, it.Ref, name)
}

// Comment implements tracker.Tracker.
func (t *Tracker) Comment(ctx context.Context, it tracker.Item, body string) error {
	return t.acli.Comment(ctx, it.Ref, body)
}

// Labels implements tracker.Tracker.
func (t *Tracker) Labels(ctx context.Context, it tracker.Item) ([]string, error) {
	return t.acli.Labels(ctx, it.Ref)
}

// AddLabel implements tracker.Tracker.
func (t *Tracker) AddLabel(ctx context.Context, it tracker.Item, name string) error {
	return t.acli.EditLabel(ctx, it.Ref, "--labels", name)
}

// RemoveLabel implements tracker.Tracker.
func (t *Tracker) RemoveLabel(ctx context.Context, it tracker.Item, name string) error {
	return t.acli.EditLabel(ctx, it.Ref, "--remove-labels", name)
}

// BlockedBy implements tracker.Tracker: the work items linked with "is
// blocked by" that are not in a status of the "done" category.
func (t *Tracker) BlockedBy(ctx context.Context, it tracker.Item) ([]string, error) {
	return t.acli.Blockers(ctx, it.Ref)
}

// Me implements tracker.Tracker: the account acli is logged in with,
// identified by its email address.
func (t *Tracker) Me() tracker.User { return t.me }

// Assignees implements tracker.Tracker.
func (t *Tracker) Assignees(ctx context.Context, it tracker.Item) ([]tracker.User, error) {
	u, err := t.acli.Assignee(ctx, it.Ref)
	if err != nil {
		return nil, err
	}
	return u.users(), nil
}

// Assign implements tracker.Tracker: the work item's assignee becomes the
// account acli is logged in with.
func (t *Tracker) Assign(ctx context.Context, it tracker.Item) error {
	return t.acli.AssignMe(ctx, it.Ref)
}

// ProjectData implements tracker.Tracker.
func (t *Tracker) ProjectData() map[string]any {
	return map[string]any{
		"key":  t.project.Key,
		"name": t.project.Name,
		"id":   t.project.ID,
		"site": t.site,
		"url":  t.projectURL(),
		"jql":  t.Query(),
	}
}

// IssueData implements tracker.Tracker.
func (t *Tracker) IssueData(it tracker.Item, body string) map[string]any {
	is, _ := it.Raw.(*Issue)
	if is == nil {
		is = &Issue{Key: it.Ref}
	}
	var assignees []string
	if a := is.Fields.Assignee.name(); a != "" {
		assignees = []string{a}
	}
	return map[string]any{
		"key":       is.Key,
		"number":    keyNumber(is.Key),
		"title":     is.Fields.Summary,
		"body":      body,
		"url":       it.URL,
		"slug":      prompt.Slug(is.Fields.Summary),
		"ref":       is.Key,
		"type":      is.Fields.IssueType.name(),
		"priority":  is.Fields.Priority.name(),
		"labels":    prompt.NonNil(is.Fields.Labels),
		"assignees": prompt.NonNil(assignees),
		"author":    is.Fields.Reporter.name(),
		"id":        is.ID,
	}
}

// Sample implements tracker.Tracker.
func (t *Tracker) Sample() (tracker.Item, string) {
	is := &Issue{ID: "10042", Key: t.project.Key + "-42"}
	is.Fields.Summary = "Sample work item"
	is.Fields.Labels = []string{"agent"}
	is.Fields.Assignee = &user{DisplayName: "Ada Lovelace"}
	is.Fields.Reporter = &user{DisplayName: "Grace Hopper"}
	is.Fields.IssueType = &named{Name: "Story"}
	is.Fields.Priority = &named{Name: "Medium"}
	it := t.item(is)
	it.Status = t.statuses.Names["ready"]
	return it, "Sample description"
}
