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
		if err := c.Do(ctx, itemsQuery, vars, &data); err != nil && !onlyContentErrors(err) {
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
