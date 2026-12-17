package jira

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

// RunFunc runs a command and returns its standard output. A failing command
// returns an error that contains its error output.
type RunFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

// ACLI calls the Atlassian CLI (acli).
type ACLI struct {
	Command string
	Timeout time.Duration
	Run     RunFunc
}

// searchFields are the work item fields t3aw reads when it polls.
var searchFields = []string{"key", "summary", "status", "labels", "assignee", "reporter", "issuetype", "priority"}

// Issue is a Jira work item as acli returns it.
type Issue struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Fields struct {
		Summary string `json:"summary"`
		Status  *struct {
			Name           string `json:"name"`
			StatusCategory *struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"status"`
		Labels    []string `json:"labels"`
		Assignee  *user    `json:"assignee"`
		Reporter  *user    `json:"reporter"`
		IssueType *named   `json:"issuetype"`
		Priority  *named   `json:"priority"`
		// Description is Atlassian Document Format (or plain text).
		Description json.RawMessage `json:"description"`
		IssueLinks  []issueLink     `json:"issuelinks"`
	} `json:"fields"`
}

// issueLink links the work item that has it to another one. With
// inwardIssue set, it reads "<this> <type.inward> <inwardIssue>", e.g.
// "TEAM-2 is blocked by TEAM-1"; outwardIssue is the other direction.
type issueLink struct {
	Type struct {
		Name   string `json:"name"`
		Inward string `json:"inward"`
	} `json:"type"`
	InwardIssue *Issue `json:"inwardIssue"`
}

// blockedBy reports whether the link says that the work item is blocked by
// the inward one (Jira's link type "Blocks").
func (l issueLink) blockedBy() bool {
	return l.InwardIssue != nil &&
		(strings.EqualFold(l.Type.Name, "Blocks") || strings.EqualFold(l.Type.Inward, "is blocked by"))
}

type user struct {
	DisplayName string `json:"displayName"`
	// EmailAddress is empty when the user's privacy settings hide it.
	EmailAddress string `json:"emailAddress"`
}

// users returns the user as the only element, or none for nil.
func (u *user) users() []tracker.User {
	if u == nil {
		return nil
	}
	return []tracker.User{{ID: strings.ToLower(u.EmailAddress), Name: u.DisplayName}}
}

type named struct {
	Name string `json:"name"`
}

// Status returns the name of the work item's status.
func (i *Issue) Status() string {
	if i.Fields.Status == nil {
		return ""
	}
	return i.Fields.Status.Name
}

// Done reports whether the status belongs to the "done" category.
func (i *Issue) Done() bool {
	s := i.Fields.Status
	return s != nil && s.StatusCategory != nil && strings.EqualFold(s.StatusCategory.Key, "done")
}

func (u *user) name() string {
	if u == nil {
		return ""
	}
	return u.DisplayName
}

func (n *named) name() string {
	if n == nil {
		return ""
	}
	return n.Name
}

// ProjectInfo is a Jira project.
type ProjectInfo struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

func (a *ACLI) acli(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, a.Timeout)
	defer cancel()
	run := a.Run
	if run == nil {
		run = runCommand
	}
	out, err := run(ctx, a.Command, args...)
	if err != nil {
		return nil, fmt.Errorf("acli %s: %w", strings.Join(args[:min(3, len(args))], " "), err)
	}
	return out, nil
}

var (
	siteLine  = regexp.MustCompile(`(?m)^\s*Site:\s*(\S+)`)
	emailLine = regexp.MustCompile(`(?m)^\s*Email:\s*(\S+@\S+)`)
)

// Account is what acli is logged in to. A value missing from the output of
// `acli jira auth status` is empty.
type Account struct {
	Site  string
	Email string
}

// Account returns the Jira site acli is logged in to and the email address
// of its account.
func (a *ACLI) Account(ctx context.Context) (Account, error) {
	out, err := a.acli(ctx, "jira", "auth", "status")
	if err != nil {
		return Account{}, fmt.Errorf("%w\nhint: log in with `acli jira auth login`", err)
	}
	var acc Account
	if m := siteLine.FindSubmatch(out); m != nil {
		acc.Site = NormalizeSite(string(m[1]))
	}
	if m := emailLine.FindSubmatch(out); m != nil {
		acc.Email = string(m[1])
	}
	return acc, nil
}

// NormalizeSite turns "https://acme.atlassian.net/" into "acme.atlassian.net".
func NormalizeSite(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	return strings.TrimRight(s, "/")
}

// Project loads a project by key.
func (a *ACLI) Project(ctx context.Context, key string) (ProjectInfo, error) {
	out, err := a.acli(ctx, "jira", "project", "view", "--key", key, "--json")
	if err != nil {
		return ProjectInfo{}, err
	}
	var p ProjectInfo
	if err := json.Unmarshal(jsonPart(out), &p); err != nil || p.Key == "" {
		return ProjectInfo{}, fmt.Errorf("acli jira project view: unexpected output: %s", truncate(string(out), 300))
	}
	return p, nil
}

// Check runs a JQL query and only reports whether Jira accepts it.
func (a *ACLI) Check(ctx context.Context, jql string) error {
	_, err := a.acli(ctx, "jira", "workitem", "search", "--jql", jql, "--count")
	return err
}

// Search returns all work items that match a JQL query, in its order.
func (a *ACLI) Search(ctx context.Context, jql string) ([]Issue, error) {
	out, err := a.acli(ctx, "jira", "workitem", "search", "--jql", jql,
		"--fields", strings.Join(searchFields, ","), "--paginate", "--json")
	if err != nil {
		return nil, err
	}
	var issues []Issue
	if err := json.Unmarshal(jsonPart(out), &issues); err != nil {
		return nil, fmt.Errorf("acli jira workitem search: unexpected output: %s", truncate(string(out), 300))
	}
	return issues, nil
}

// Description loads the description of a work item as text.
func (a *ACLI) Description(ctx context.Context, key string) (string, error) {
	out, err := a.acli(ctx, "jira", "workitem", "view", key, "--fields", "description", "--json")
	if err != nil {
		return "", err
	}
	var is Issue
	if err := json.Unmarshal(jsonPart(out), &is); err != nil {
		return "", fmt.Errorf("acli jira workitem view: unexpected output: %s", truncate(string(out), 300))
	}
	return ADFText(is.Fields.Description), nil
}

// Labels loads the labels of a work item.
func (a *ACLI) Labels(ctx context.Context, key string) ([]string, error) {
	out, err := a.acli(ctx, "jira", "workitem", "view", key, "--fields", "labels", "--json")
	if err != nil {
		return nil, err
	}
	var is Issue
	if err := json.Unmarshal(jsonPart(out), &is); err != nil || is.Key == "" {
		return nil, fmt.Errorf("acli jira workitem view: unexpected output: %s", truncate(string(out), 300))
	}
	if is.Fields.Labels == nil {
		return []string{}, nil
	}
	return is.Fields.Labels, nil
}

// Blockers returns the keys of the work items a work item "is blocked by"
// that are not done. A search cannot return links (acli refuses the field),
// so this views the work item.
func (a *ACLI) Blockers(ctx context.Context, key string) ([]string, error) {
	out, err := a.acli(ctx, "jira", "workitem", "view", key, "--fields", "issuelinks", "--json")
	if err != nil {
		return nil, err
	}
	var is Issue
	if err := json.Unmarshal(jsonPart(out), &is); err != nil || is.Key == "" {
		return nil, fmt.Errorf("acli jira workitem view: unexpected output: %s", truncate(string(out), 300))
	}
	var keys []string
	for _, l := range is.Fields.IssueLinks {
		if l.blockedBy() && !l.InwardIssue.Done() {
			keys = append(keys, l.InwardIssue.Key)
		}
	}
	return keys, nil
}

// Assignee loads the assignee of a work item; nil if it has none.
func (a *ACLI) Assignee(ctx context.Context, key string) (*user, error) {
	out, err := a.acli(ctx, "jira", "workitem", "view", key, "--fields", "assignee", "--json")
	if err != nil {
		return nil, err
	}
	var is Issue
	if err := json.Unmarshal(jsonPart(out), &is); err != nil || is.Key == "" {
		return nil, fmt.Errorf("acli jira workitem view: unexpected output: %s", truncate(string(out), 300))
	}
	return is.Fields.Assignee, nil
}

// AssignMe assigns a work item to the account acli is logged in with. Only
// acli's exit status counts; read the assignee back to be sure.
func (a *ACLI) AssignMe(ctx context.Context, key string) error {
	_, err := a.acli(ctx, "jira", "workitem", "assign", "--key", key, "--assignee", "@me", "--yes")
	return err
}

// EditLabel adds (flag "--labels") or removes (flag "--remove-labels") a
// label. Only acli's exit status counts; read the labels back to be sure.
func (a *ACLI) EditLabel(ctx context.Context, key, flag, label string) error {
	_, err := a.acli(ctx, "jira", "workitem", "edit", "--key", key, flag, label, "--yes")
	return err
}

// Comment adds a plain-text comment to a work item. Only acli's exit status
// counts.
func (a *ACLI) Comment(ctx context.Context, key, body string) error {
	_, err := a.acli(ctx, "jira", "workitem", "comment", "create", "--key", key, "--body", body)
	return err
}

// Transition moves a work item to a status. acli exits with 0 even when the
// transition fails, so the JSON result decides.
func (a *ACLI) Transition(ctx context.Context, key, status string) error {
	out, err := a.acli(ctx, "jira", "workitem", "transition", "--key", key, "--status", status, "--yes", "--json")
	if err != nil {
		return err
	}
	var res struct {
		Results []struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"results"`
		SuccessCount int `json:"successCount"`
	}
	if err := json.Unmarshal(jsonPart(out), &res); err != nil {
		return fmt.Errorf("acli jira workitem transition: unexpected output: %s", truncate(string(out), 300))
	}
	if res.SuccessCount > 0 {
		return nil
	}
	msg := "no result"
	for _, r := range res.Results {
		if r.Message != "" {
			msg = r.Message
			break
		}
	}
	return fmt.Errorf("could not move %s to %q: %s", key, status, msg)
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("timed out: %w", ctx.Err())
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		msg = strings.TrimSpace(strings.TrimPrefix(msg, "✗"))
		msg = strings.TrimSpace(strings.TrimPrefix(msg, "Error:"))
		return nil, fmt.Errorf("%w: %s", err, truncate(msg, 500))
	}
	return stdout.Bytes(), nil
}

// jsonPart returns the JSON document in out, skipping anything printed
// before it.
func jsonPart(out []byte) []byte {
	s := bytes.TrimSpace(out)
	if i := bytes.IndexAny(s, "{["); i > 0 {
		return s[i:]
	}
	return s
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
