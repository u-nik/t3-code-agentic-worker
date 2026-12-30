package github

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

// Name is the key of the GitHub tracker in the configuration.
const Name = "github"

// Options select the project the GitHub tracker watches.
type Options struct {
	Host        string
	APIURL      string
	Owner       string
	Number      int
	StatusField string
	TokenEnv    string
	UserAgent   string
	// Statuses maps status roles to option names of the status field.
	Statuses map[string]string
	// User loads the user of the token (Tracker.Me), to assign work items
	// to it and to recognize the ones assigned to it.
	User bool
}

// Board is the part of the GraphQL client the tracker uses.
type Board interface {
	Items(ctx context.Context, p *Project) ([]Item, error)
	IssueBody(ctx context.Context, issueNodeID string) (string, error)
	SetStatus(ctx context.Context, p *Project, itemID, optionID string) error
	IssueLabels(ctx context.Context, issueNodeID string) ([]string, error)
	AddLabel(ctx context.Context, is *Issue, name string) error
	RemoveLabel(ctx context.Context, is *Issue, name string) error
	Blockers(ctx context.Context, issueNodeID string) ([]string, error)
	Viewer(ctx context.Context) (Viewer, error)
	IssueAssignees(ctx context.Context, issueNodeID string) ([]string, error)
	AddAssignee(ctx context.Context, issueNodeID, userID string) error
	AddComment(ctx context.Context, issueNodeID, body string) error
}

// Tracker is the GitHub Projects (v2) plugin. It implements tracker.Tracker.
type Tracker struct {
	board    Board
	project  *Project
	statuses prompt.Statuses
	viewer   Viewer // zero until LoadUser
}

var _ tracker.Tracker = (*Tracker)(nil)

// Open resolves the token, loads the project and checks the status names.
func Open(ctx context.Context, o Options) (*Tracker, error) {
	token, err := ResolveToken(ctx, o.Host, o.TokenEnv)
	if err != nil {
		return nil, err
	}
	endpoint := GraphQLEndpoint(o.Host, o.APIURL)
	client := NewClient(endpoint, token, o.UserAgent)
	var t *Tracker
	client.refresh = func(ctx context.Context) (string, error) {
		token, err := ResolveToken(ctx, o.Host, o.TokenEnv)
		if err != nil || token == client.token || t == nil || t.viewer.ID == "" {
			return token, err
		}
		// Work items are compared with and assigned to the user loaded at
		// the start, so a token of another user (`gh auth switch`) is no
		// replacement.
		v, err := NewClient(endpoint, token, o.UserAgent).Viewer(ctx)
		if err != nil {
			return "", err
		}
		if v.ID != t.viewer.ID {
			return "", fmt.Errorf("the GitHub token now belongs to %s, not to %s: restart t3aw to go on as %s, or log in as %s again", v.Login, t.viewer.Login, v.Login, t.viewer.Login)
		}
		return token, nil
	}
	p, err := client.Project(ctx, o.Host, o.Owner, o.Number, o.StatusField)
	if err != nil {
		return nil, err
	}
	t, err = NewTracker(client, p, o.Statuses)
	if err != nil {
		return nil, err
	}
	if o.User {
		if err := t.LoadUser(ctx); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// LoadUser loads the user of the token, which Me returns.
func (t *Tracker) LoadUser(ctx context.Context) error {
	v, err := t.board.Viewer(ctx)
	if err != nil {
		return fmt.Errorf("loading the token's user (t3aw assigns work items to it; set assignee.assign and assignee.skip_others to false to do without): %w", err)
	}
	t.viewer = v
	return nil
}

// NewTracker creates a tracker for a loaded project.
func NewTracker(b Board, p *Project, roles map[string]string) (*Tracker, error) {
	st, err := ResolveStatuses(roles, p)
	if err != nil {
		return nil, err
	}
	return &Tracker{board: b, project: p, statuses: st}, nil
}

// ResolveStatuses resolves status roles against the options of the
// project's status field. It fails if a configured status does not exist.
func ResolveStatuses(roles map[string]string, p *Project) (prompt.Statuses, error) {
	st := prompt.Statuses{Names: map[string]string{}, IDs: map[string]string{}, All: p.StatusField.OptionNames()}
	names := make([]string, 0, len(roles))
	for r := range roles {
		names = append(names, r)
	}
	sort.Strings(names)
	var missing []string
	for _, role := range names {
		name := roles[role]
		id, ok := p.StatusField.OptionID(name)
		if !ok {
			missing = append(missing, fmt.Sprintf("statuses.%s: %q", role, name))
			continue
		}
		st.Names[role] = name
		st.IDs[role] = id
	}
	if len(missing) > 0 {
		return st, fmt.Errorf("status options not found in field %q of project %q:\n  - %s\navailable options: %s",
			p.StatusField.Name, p.Title, strings.Join(missing, "\n  - "), quoteAll(st.All))
	}
	return st, nil
}

func quoteAll(s []string) string {
	q := make([]string, len(s))
	for i, x := range s {
		q[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(q, ", ")
}

// Name implements tracker.Tracker.
func (t *Tracker) Name() string { return Name }

// GitHubProject returns the loaded project.
func (t *Tracker) GitHubProject() *Project { return t.project }

// Project implements tracker.Tracker.
func (t *Tracker) Project() tracker.Project {
	f := t.project.StatusField
	return tracker.Project{
		Title:  t.project.Title,
		URL:    t.project.URL,
		Closed: t.project.Closed,
		Info:   []string{fmt.Sprintf("field: %s (options: %s)", f.Name, strings.Join(f.OptionNames(), ", "))},
	}
}

// Statuses implements tracker.Tracker.
func (t *Tracker) Statuses() prompt.Statuses { return t.statuses }

// Items implements tracker.Tracker: all issues on the board, in board order.
// Draft issues and pull requests are left out.
func (t *Tracker) Items(ctx context.Context) ([]tracker.Item, error) {
	items, err := t.board.Items(ctx, t.project)
	if err != nil {
		return nil, err
	}
	out := make([]tracker.Item, 0, len(items))
	for _, it := range items {
		if it.Issue == nil {
			continue
		}
		out = append(out, toTrackerItem(it))
	}
	return out, nil
}

func toTrackerItem(it Item) tracker.Item {
	is := it.Issue
	return tracker.Item{
		ID:         it.ID,
		Ref:        is.Ref(),
		Number:     is.Number,
		Title:      is.Title,
		URL:        is.URL,
		Status:     it.Status,
		Closed:     !strings.EqualFold(is.State, "OPEN"),
		Removed:    it.Archived,
		Repository: is.Repository,
		Labels:     is.Labels,
		Assignees:  users(is.Assignees),
		Raw:        is,
	}
}

func users(logins []string) []tracker.User {
	var out []tracker.User
	for _, l := range logins {
		out = append(out, tracker.User{ID: l, Name: l})
	}
	return out
}

func issueOf(it tracker.Item) (*Issue, error) {
	is, ok := it.Raw.(*Issue)
	if !ok || is == nil {
		return nil, fmt.Errorf("%s is not a GitHub issue", it.Ref)
	}
	return is, nil
}

// Body implements tracker.Tracker.
func (t *Tracker) Body(ctx context.Context, it tracker.Item) (string, error) {
	is, err := issueOf(it)
	if err != nil {
		return "", err
	}
	return t.board.IssueBody(ctx, is.NodeID)
}

// SetStatus implements tracker.Tracker.
func (t *Tracker) SetStatus(ctx context.Context, it tracker.Item, role string) error {
	id, ok := t.statuses.IDs[role]
	if !ok {
		return errors.New("no status configured for role " + role)
	}
	return t.board.SetStatus(ctx, t.project, it.ID, id)
}

// Comment implements tracker.Tracker.
func (t *Tracker) Comment(ctx context.Context, it tracker.Item, body string) error {
	is, err := issueOf(it)
	if err != nil {
		return err
	}
	return t.board.AddComment(ctx, is.NodeID, body)
}

// Labels implements tracker.Tracker.
func (t *Tracker) Labels(ctx context.Context, it tracker.Item) ([]string, error) {
	is, err := issueOf(it)
	if err != nil {
		return nil, err
	}
	return t.board.IssueLabels(ctx, is.NodeID)
}

// AddLabel implements tracker.Tracker.
func (t *Tracker) AddLabel(ctx context.Context, it tracker.Item, name string) error {
	is, err := issueOf(it)
	if err != nil {
		return err
	}
	return t.board.AddLabel(ctx, is, name)
}

// RemoveLabel implements tracker.Tracker.
func (t *Tracker) RemoveLabel(ctx context.Context, it tracker.Item, name string) error {
	is, err := issueOf(it)
	if err != nil {
		return err
	}
	return t.board.RemoveLabel(ctx, is, name)
}

// BlockedBy implements tracker.Tracker: the open issues the issue is
// "blocked by" (issue dependencies).
func (t *Tracker) BlockedBy(ctx context.Context, it tracker.Item) ([]string, error) {
	is, err := issueOf(it)
	if err != nil {
		return nil, err
	}
	return t.board.Blockers(ctx, is.NodeID)
}

// Me implements tracker.Tracker: the user of the token.
func (t *Tracker) Me() tracker.User {
	if t.viewer.Login == "" {
		return tracker.User{}
	}
	return tracker.User{ID: t.viewer.Login, Name: t.viewer.Login}
}

// Assignees implements tracker.Tracker.
func (t *Tracker) Assignees(ctx context.Context, it tracker.Item) ([]tracker.User, error) {
	is, err := issueOf(it)
	if err != nil {
		return nil, err
	}
	logins, err := t.board.IssueAssignees(ctx, is.NodeID)
	if err != nil {
		return nil, err
	}
	return users(logins), nil
}

// Assign implements tracker.Tracker: it adds the token's user to the
// issue's assignees.
func (t *Tracker) Assign(ctx context.Context, it tracker.Item) error {
	if t.viewer.ID == "" {
		return errors.New("the token's user is not loaded")
	}
	is, err := issueOf(it)
	if err != nil {
		return err
	}
	return t.board.AddAssignee(ctx, is.NodeID, t.viewer.ID)
}

// ProjectData implements tracker.Tracker.
func (t *Tracker) ProjectData() map[string]any {
	p := t.project
	return map[string]any{
		"id":              p.ID,
		"host":            p.Host,
		"owner":           p.Owner,
		"number":          p.Number,
		"title":           p.Title,
		"url":             p.URL,
		"status_field":    p.StatusField.Name,
		"status_field_id": p.StatusField.ID,
	}
}

// IssueData implements tracker.Tracker.
func (t *Tracker) IssueData(it tracker.Item, body string) map[string]any {
	is, _ := it.Raw.(*Issue)
	if is == nil {
		is = &Issue{}
	}
	return map[string]any{
		"number":     is.Number,
		"title":      is.Title,
		"body":       body,
		"url":        is.URL,
		"slug":       prompt.Slug(is.Title),
		"ref":        is.Ref(),
		"repository": is.Repository,
		"repo_owner": is.RepoOwner,
		"repo_name":  is.RepoName,
		"labels":     prompt.NonNil(is.Labels),
		"assignees":  prompt.NonNil(is.Assignees),
		"author":     is.Author,
		"item_id":    it.ID,
		"node_id":    is.NodeID,
	}
}

// Sample implements tracker.Tracker.
func (t *Tracker) Sample() (tracker.Item, string) {
	return toTrackerItem(Item{
		ID:     "PVTI_sample",
		Status: t.statuses.Names["ready"],
		Issue: &Issue{
			NodeID: "I_sample", Number: 42, Title: "Sample issue", URL: "https://github.com/acme/app/issues/42", State: "OPEN",
			Repository: "acme/app", RepoOwner: "acme", RepoName: "app", Author: "octocat",
			Labels: []string{"enhancement"}, Assignees: []string{"octocat"},
		},
	}), "Sample body"
}
