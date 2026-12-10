// Package tracker defines the interface between the worker and a project
// management tool. Every tool (GitHub Projects, Jira, …) is a plugin that
// implements Tracker; the worker only talks to this interface, so polling,
// slot counting and starting sessions work the same for every tool.
package tracker

import (
	"context"
	"strings"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
)

// Tracker is a project management tool the worker takes work items from.
type Tracker interface {
	// Name is the tracker's key in the configuration and in the state file,
	// e.g. "github" or "jira".
	Name() string
	// Project describes the watched project for logs and command output.
	Project() Project
	// Statuses returns the configured status roles, resolved against the
	// statuses the tool knows.
	Statuses() prompt.Statuses
	// Items returns the work items the worker may act on, in priority
	// (board) order. It contains at least every item in a configured status.
	// An item the worker tracks that is missing counts as removed.
	Items(ctx context.Context) ([]Item, error)
	// Body loads the description of an item.
	Body(ctx context.Context, it Item) (string, error)
	// SetStatus moves an item to the status of a configured role.
	SetStatus(ctx context.Context, it Item, role string) error
	// Labels loads the current labels of an item directly, not from a search
	// index, so that a label added a moment ago is in it.
	Labels(ctx context.Context, it Item) ([]string, error)
	// AddLabel adds a label to an item, creating the label if the tool
	// needs that.
	AddLabel(ctx context.Context, it Item, name string) error
	// RemoveLabel removes a label from an item. A missing label is no error.
	RemoveLabel(ctx context.Context, it Item, name string) error
	// BlockedBy returns the work items that block an item and are not done
	// yet, as references (e.g. acme/app#12, TEAM-12). It asks the tool
	// directly, so that a blocker finished a moment ago no longer counts.
	// The worker does not start a blocked item.
	BlockedBy(ctx context.Context, it Item) ([]string, error)

	// ProjectData is the template data of the project ({{.project.…}}).
	ProjectData() map[string]any
	// IssueData is the template data of an item ({{.issue.…}}).
	IssueData(it Item, body string) map[string]any
	// IssueFields lists the keys of IssueData, in documentation order. The
	// T3 Code webhook task prompt gets a placeholder for each of them.
	IssueFields() []string
	// Sample returns a made-up item and body to validate templates with.
	Sample() (Item, string)
}

// Project describes the project a tracker watches.
type Project struct {
	Title string
	URL   string
	// Closed is true when the project is closed (a warning, not an error).
	Closed bool
	// Info holds extra lines for `t3aw validate`, e.g. "field: Status".
	Info []string
}

// Item is one work item: an issue on a GitHub project, a Jira work item, …
type Item struct {
	// ID is stable and unique across all trackers. It is the key of the item
	// in the state file.
	ID string
	// Ref is a short human-readable reference, e.g. acme/app#12 or TEAM-12.
	Ref string
	// Number is the issue number (GitHub) or the number in the key (Jira).
	Number int
	Title  string
	URL    string
	// Status is the name of the item's current status.
	Status string
	// Closed is true when the work is done: a closed issue, a Jira work item
	// in a status of the "done" category.
	Closed bool
	// Removed is true when the item is archived or no longer on the board.
	Removed bool
	// Repository is owner/name of the code repository, if the tool knows it.
	Repository string
	Labels     []string
	// Raw is tracker-specific data for the plugin itself.
	Raw any
}

// Open reports whether work on the item can still continue.
func (i Item) Open() bool { return !i.Closed && !i.Removed }

// HasLabel reports whether the item has the label (case-insensitive).
func (i Item) HasLabel(name string) bool {
	for _, l := range i.Labels {
		if strings.EqualFold(l, name) {
			return true
		}
	}
	return false
}
