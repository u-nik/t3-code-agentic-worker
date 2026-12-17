package github

import (
	"context"
	"fmt"
	"strings"
)

// Project is a GitHub Project (v2) with its status field.
type Project struct {
	ID          string
	Host        string
	Owner       string
	Number      int
	Title       string
	URL         string
	Closed      bool
	StatusField Field
}

// Field is a single-select project field.
type Field struct {
	ID      string
	Name    string
	Options []Option
}

// Option is a single-select option.
type Option struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// OptionID returns the id of the option with the given name.
func (f Field) OptionID(name string) (string, bool) {
	for _, o := range f.Options {
		if o.Name == name {
			return o.ID, true
		}
	}
	return "", false
}

// OptionNames lists all option names in field order.
func (f Field) OptionNames() []string {
	names := make([]string, len(f.Options))
	for i, o := range f.Options {
		names[i] = o.Name
	}
	return names
}

// Item is a project item whose content is an issue.
type Item struct {
	ID       string
	Status   string
	Archived bool
	Issue    *Issue // nil for draft issues and pull requests
}

// Issue is the issue behind a project item.
type Issue struct {
	NodeID     string
	Number     int
	Title      string
	URL        string
	State      string
	Repository string // owner/name
	RepoOwner  string
	RepoName   string
	Author     string
	Labels     []string
	Assignees  []string
}

// HasLabel reports whether the issue has the label (case-insensitive).
func (i *Issue) HasLabel(name string) bool {
	for _, l := range i.Labels {
		if strings.EqualFold(l, name) {
			return true
		}
	}
	return false
}

// Ref returns owner/name#number.
func (i *Issue) Ref() string { return fmt.Sprintf("%s#%d", i.Repository, i.Number) }

const projectQuery = `
query($owner: String!, $number: Int!, $field: String!) {
  repositoryOwner(login: $owner) {
    __typename
    ... on Organization { projectV2(number: $number) { ...P } }
    ... on User { projectV2(number: $number) { ...P } }
  }
}
fragment P on ProjectV2 {
  id title url number closed
  field(name: $field) {
    __typename
    ... on ProjectV2SingleSelectField { id name options { id name } }
  }
}`

type projectNode struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Number int    `json:"number"`
	Closed bool   `json:"closed"`
	Field  *struct {
		Typename string   `json:"__typename"`
		ID       string   `json:"id"`
		Name     string   `json:"name"`
		Options  []Option `json:"options"`
	} `json:"field"`
}

// Project loads a project and its single-select status field.
func (c *Client) Project(ctx context.Context, host, owner string, number int, statusField string) (*Project, error) {
	var data struct {
		RepositoryOwner *struct {
			Typename  string       `json:"__typename"`
			ProjectV2 *projectNode `json:"projectV2"`
		} `json:"repositoryOwner"`
	}
	err := c.Do(ctx, projectQuery, map[string]any{"owner": owner, "number": number, "field": statusField}, &data)
	if err != nil {
		if IsNotFound(err) {
			return nil, fmt.Errorf("project %d of %s not found or not accessible (does the token have the `project` scope?): %w", number, owner, err)
		}
		return nil, err
	}
	if data.RepositoryOwner == nil {
		return nil, fmt.Errorf("github owner %q not found", owner)
	}
	p := data.RepositoryOwner.ProjectV2
	if p == nil {
		return nil, fmt.Errorf("project %d of %s not found or not accessible (does the token have the `project` scope?)", number, owner)
	}
	if p.Field == nil || p.Field.Typename != "ProjectV2SingleSelectField" {
		return nil, fmt.Errorf("project %q has no single-select field named %q", p.Title, statusField)
	}
	return &Project{
		ID:     p.ID,
		Host:   host,
		Owner:  owner,
		Number: p.Number,
		Title:  p.Title,
		URL:    p.URL,
		Closed: p.Closed,
		StatusField: Field{
			ID:      p.Field.ID,
			Name:    p.Field.Name,
			Options: p.Field.Options,
		},
	}, nil
}

const itemsQuery = `
query($id: ID!, $cursor: String, $field: String!) {
  node(id: $id) {
    ... on ProjectV2 {
      items(first: 100, after: $cursor, orderBy: {field: POSITION, direction: ASC}) {
        pageInfo { hasNextPage endCursor }
        nodes {
          id
          isArchived
          fieldValueByName(name: $field) {
            __typename
            ... on ProjectV2ItemFieldSingleSelectValue { name }
          }
          content {
            __typename
            ... on Issue {
              id number title url state
              author { login }
              repository { nameWithOwner name owner { login } }
              labels(first: 50) { nodes { name } }
              assignees(first: 20) { nodes { login } }
            }
          }
        }
      }
    }
  }
}`

type itemNode struct {
	ID         string `json:"id"`
	IsArchived bool   `json:"isArchived"`
	Field      *struct {
		Name string `json:"name"`
	} `json:"fieldValueByName"`
	Content *struct {
		Typename string `json:"__typename"`
		ID       string `json:"id"`
		Number   int    `json:"number"`
		Title    string `json:"title"`
		URL      string `json:"url"`
		State    string `json:"state"`
		Author   *struct {
			Login string `json:"login"`
		} `json:"author"`
		Repository struct {
			NameWithOwner string `json:"nameWithOwner"`
			Name          string `json:"name"`
			Owner         struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repository"`
		Labels struct {
			Nodes []struct {
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"labels"`
		Assignees struct {
			Nodes []struct {
				Login string `json:"login"`
			} `json:"nodes"`
		} `json:"assignees"`
	} `json:"content"`
}

// Items returns all project items in board order.
func (c *Client) Items(ctx context.Context, p *Project) ([]Item, error) {
	var items []Item
	var cursor *string
	for page := 0; page < 100; page++ {
		var data struct {
			Node *struct {
				Items struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []itemNode `json:"nodes"`
				} `json:"items"`
			} `json:"node"`
		}
		vars := map[string]any{"id": p.ID, "field": p.StatusField.Name, "cursor": cursor}
		if err := c.Do(ctx, itemsQuery, vars, &data); err != nil && !onlyErrorsUnder(err, "content") {
			return nil, err
		}
		if data.Node == nil {
			return nil, fmt.Errorf("project %s not found", p.ID)
		}
		for _, n := range data.Node.Items.Nodes {
			items = append(items, toItem(n))
		}
		if !data.Node.Items.PageInfo.HasNextPage {
			return items, nil
		}
		end := data.Node.Items.PageInfo.EndCursor
		cursor = &end
	}
	return items, nil
}

func toItem(n itemNode) Item {
	it := Item{ID: n.ID, Archived: n.IsArchived}
	if n.Field != nil {
		it.Status = n.Field.Name
	}
	if n.Content == nil || n.Content.Typename != "Issue" {
		return it
	}
	c := n.Content
	is := &Issue{
		NodeID:     c.ID,
		Number:     c.Number,
		Title:      c.Title,
		URL:        c.URL,
		State:      c.State,
		Repository: c.Repository.NameWithOwner,
		RepoOwner:  c.Repository.Owner.Login,
		RepoName:   c.Repository.Name,
	}
	if c.Author != nil {
		is.Author = c.Author.Login
	}
	for _, l := range c.Labels.Nodes {
		is.Labels = append(is.Labels, l.Name)
	}
	for _, a := range c.Assignees.Nodes {
		is.Assignees = append(is.Assignees, a.Login)
	}
	it.Issue = is
	return it
}

const issueBodyQuery = `query($id: ID!) { node(id: $id) { ... on Issue { body } } }`

// IssueBody loads the markdown body of an issue.
func (c *Client) IssueBody(ctx context.Context, issueNodeID string) (string, error) {
	var data struct {
		Node *struct {
			Body string `json:"body"`
		} `json:"node"`
	}
	if err := c.Do(ctx, issueBodyQuery, map[string]any{"id": issueNodeID}, &data); err != nil {
		return "", err
	}
	if data.Node == nil {
		return "", fmt.Errorf("issue %s not found", issueNodeID)
	}
	return data.Node.Body, nil
}

// maxBlockers is how many of an issue's blockers are listed by name.
const maxBlockers = 50

const blockersQuery = `
query($id: ID!, $first: Int!) {
  node(id: $id) {
    ... on Issue {
      issueDependenciesSummary { blockedBy totalBlockedBy }
      blockedBy(first: $first) { nodes { number state repository { nameWithOwner } } }
    }
  }
}`

// Blockers returns the open issues an issue is blocked by, as
// owner/name#number. Blockers the token cannot see count too. A GitHub host
// without issue dependencies has no blockers.
func (c *Client) Blockers(ctx context.Context, issueNodeID string) ([]string, error) {
	if c.noDependencies.Load() {
		return nil, nil
	}
	var data struct {
		Node *struct {
			Summary *struct {
				BlockedBy      int `json:"blockedBy"`      // open ones
				TotalBlockedBy int `json:"totalBlockedBy"` // open and closed
			} `json:"issueDependenciesSummary"`
			BlockedBy struct {
				Nodes []*struct {
					Number     int    `json:"number"`
					State      string `json:"state"`
					Repository struct {
						NameWithOwner string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"nodes"`
			} `json:"blockedBy"`
		} `json:"node"`
	}
	err := c.Do(ctx, blockersQuery, map[string]any{"id": issueNodeID, "first": maxBlockers}, &data)
	if isUndefinedField(err) {
		c.noDependencies.Store(true)
		return nil, nil
	}
	if err != nil && !onlyErrorsUnder(err, "blockedBy") {
		return nil, err
	}
	if data.Node == nil {
		return nil, fmt.Errorf("issue %s not found", issueNodeID)
	}
	var open []string
	listed := 0
	for _, n := range data.Node.BlockedBy.Nodes {
		if n == nil {
			continue
		}
		listed++
		if strings.EqualFold(n.State, "OPEN") {
			open = append(open, fmt.Sprintf("%s#%d", n.Repository.NameWithOwner, n.Number))
		}
	}
	// Blockers in repositories the token cannot read are not listed, but
	// the summary counts them; their state is unknown, so they block.
	if s := data.Node.Summary; s != nil {
		if hidden := min(s.TotalBlockedBy-listed, s.BlockedBy-len(open)); hidden > 0 {
			open = append(open, fmt.Sprintf("%d more not visible to the token", hidden))
		}
	}
	return open, nil
}

const setStatusMutation = `
mutation($project: ID!, $item: ID!, $field: ID!, $option: String!) {
  updateProjectV2ItemFieldValue(input: {projectId: $project, itemId: $item, fieldId: $field, value: {singleSelectOptionId: $option}}) {
    projectV2Item { id }
  }
}`

// SetStatus sets the status field of an item to the given option.
func (c *Client) SetStatus(ctx context.Context, p *Project, itemID, optionID string) error {
	vars := map[string]any{"project": p.ID, "item": itemID, "field": p.StatusField.ID, "option": optionID}
	return c.Do(ctx, setStatusMutation, vars, nil)
}

const issueLabelsQuery = `query($id: ID!) { node(id: $id) { ... on Issue { labels(first: 100) { nodes { name } } } } }`

// IssueLabels loads the labels of an issue.
func (c *Client) IssueLabels(ctx context.Context, issueNodeID string) ([]string, error) {
	var data struct {
		Node *struct {
			Labels struct {
				Nodes []struct {
					Name string `json:"name"`
				} `json:"nodes"`
			} `json:"labels"`
		} `json:"node"`
	}
	if err := c.Do(ctx, issueLabelsQuery, map[string]any{"id": issueNodeID}, &data); err != nil {
		return nil, err
	}
	if data.Node == nil {
		return nil, fmt.Errorf("issue %s not found", issueNodeID)
	}
	labels := []string{}
	for _, l := range data.Node.Labels.Nodes {
		labels = append(labels, l.Name)
	}
	return labels, nil
}

const labelQuery = `
query($owner: String!, $name: String!, $label: String!) {
  repository(owner: $owner, name: $name) { id label(name: $label) { id } }
}`

// labelID returns the id of a repository's label ("" if it does not exist)
// and the id of the repository.
func (c *Client) labelID(ctx context.Context, is *Issue, name string) (label, repo string, err error) {
	var data struct {
		Repository *struct {
			ID    string `json:"id"`
			Label *struct {
				ID string `json:"id"`
			} `json:"label"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": is.RepoOwner, "name": is.RepoName, "label": name}
	if err := c.Do(ctx, labelQuery, vars, &data); err != nil {
		return "", "", err
	}
	if data.Repository == nil {
		return "", "", fmt.Errorf("repository %s not found", is.Repository)
	}
	if data.Repository.Label != nil {
		label = data.Repository.Label.ID
	}
	return label, data.Repository.ID, nil
}

const createLabelMutation = `
mutation($repo: ID!, $name: String!, $color: String!, $description: String!) {
  createLabel(input: {repositoryId: $repo, name: $name, color: $color, description: $description}) { label { id } }
}`

const addLabelsMutation = `
mutation($id: ID!, $labels: [ID!]!) {
  addLabelsToLabelable(input: {labelableId: $id, labelIds: $labels}) { clientMutationId }
}`

const removeLabelsMutation = `
mutation($id: ID!, $labels: [ID!]!) {
  removeLabelsFromLabelable(input: {labelableId: $id, labelIds: $labels}) { clientMutationId }
}`

// AddLabel adds a label to an issue and creates it in the issue's
// repository if it does not exist yet.
func (c *Client) AddLabel(ctx context.Context, is *Issue, name string) error {
	id, repo, err := c.labelID(ctx, is, name)
	if err != nil {
		return err
	}
	if id == "" {
		var data struct {
			CreateLabel struct {
				Label struct {
					ID string `json:"id"`
				} `json:"label"`
			} `json:"createLabel"`
		}
		vars := map[string]any{"repo": repo, "name": name, "color": "ededed", "description": "Work item pinned to a t3aw worker"}
		if err := c.Do(ctx, createLabelMutation, vars, &data); err != nil {
			// Another worker may have created it meanwhile.
			if id, _, _ = c.labelID(ctx, is, name); id == "" {
				return fmt.Errorf("creating label %q in %s: %w", name, is.Repository, err)
			}
		} else {
			id = data.CreateLabel.Label.ID
		}
	}
	return c.Do(ctx, addLabelsMutation, map[string]any{"id": is.NodeID, "labels": []string{id}}, nil)
}

// RemoveLabel removes a label from an issue.
func (c *Client) RemoveLabel(ctx context.Context, is *Issue, name string) error {
	id, _, err := c.labelID(ctx, is, name)
	if err != nil || id == "" {
		return err
	}
	return c.Do(ctx, removeLabelsMutation, map[string]any{"id": is.NodeID, "labels": []string{id}}, nil)
}

// Viewer is the user of the token.
type Viewer struct {
	ID    string // node id
	Login string
}

const viewerQuery = `query { viewer { id login } }`

// Viewer loads the user of the token.
func (c *Client) Viewer(ctx context.Context) (Viewer, error) {
	var data struct {
		Viewer *struct {
			ID    string `json:"id"`
			Login string `json:"login"`
		} `json:"viewer"`
	}
	if err := c.Do(ctx, viewerQuery, nil, &data); err != nil {
		return Viewer{}, err
	}
	if data.Viewer == nil || data.Viewer.ID == "" || data.Viewer.Login == "" {
		return Viewer{}, fmt.Errorf("github graphql: no user for the token")
	}
	return Viewer{ID: data.Viewer.ID, Login: data.Viewer.Login}, nil
}

// An issue has at most 10 assignees; the query asks for more to tell it
// apart from the items query in tests.
const issueAssigneesQuery = `query($id: ID!) { node(id: $id) { ... on Issue { assignees(first: 100) { nodes { login } } } } }`

// IssueAssignees loads the logins of an issue's assignees.
func (c *Client) IssueAssignees(ctx context.Context, issueNodeID string) ([]string, error) {
	var data struct {
		Node *struct {
			Assignees struct {
				Nodes []struct {
					Login string `json:"login"`
				} `json:"nodes"`
			} `json:"assignees"`
		} `json:"node"`
	}
	if err := c.Do(ctx, issueAssigneesQuery, map[string]any{"id": issueNodeID}, &data); err != nil {
		return nil, err
	}
	if data.Node == nil {
		return nil, fmt.Errorf("issue %s not found", issueNodeID)
	}
	logins := []string{}
	for _, a := range data.Node.Assignees.Nodes {
		logins = append(logins, a.Login)
	}
	return logins, nil
}

const addAssigneesMutation = `
mutation($id: ID!, $users: [ID!]!) {
  addAssigneesToAssignable(input: {assignableId: $id, assigneeIds: $users}) { clientMutationId }
}`

// AddAssignee adds a user (node id) to the assignees of an issue.
func (c *Client) AddAssignee(ctx context.Context, issueNodeID, userID string) error {
	return c.Do(ctx, addAssigneesMutation, map[string]any{"id": issueNodeID, "users": []string{userID}}, nil)
}

const addCommentMutation = `
mutation($id: ID!, $body: String!) {
  addComment(input: {subjectId: $id, body: $body}) { clientMutationId }
}`

// AddComment adds a comment to an issue.
func (c *Client) AddComment(ctx context.Context, issueNodeID, body string) error {
	return c.Do(ctx, addCommentMutation, map[string]any{"id": issueNodeID, "body": body}, nil)
}
