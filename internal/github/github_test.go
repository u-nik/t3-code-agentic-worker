package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGraphQLEndpoint(t *testing.T) {
	cases := map[string]string{
		"":                        "https://api.github.com/graphql",
		"github.com":              "https://api.github.com/graphql",
		"acme.ghe.com":            "https://api.acme.ghe.com/graphql",
		"https://git.example.com": "https://git.example.com/api/graphql",
	}
	for host, want := range cases {
		if got := GraphQLEndpoint(host, ""); got != want {
			t.Errorf("%q: %s", host, got)
		}
	}
	if GraphQLEndpoint("github.com", "http://x/graphql") != "http://x/graphql" {
		t.Error("override ignored")
	}
}

type gql struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func server(t *testing.T, handle func(q gql) string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var q gql
		_ = json.Unmarshal(raw, &q)
		_, _ = w.Write([]byte(handle(q)))
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "tok", "test")
}

func TestProject(t *testing.T) {
	c := server(t, func(q gql) string {
		if q.Variables["owner"] != "acme" || q.Variables["field"] != "Status" {
			t.Errorf("vars = %v", q.Variables)
		}
		return `{"data":{"repositoryOwner":{"__typename":"User","projectV2":{"id":"PVT","title":"Board","url":"u","number":2,"closed":false,
			"field":{"__typename":"ProjectV2SingleSelectField","id":"F","name":"Status","options":[{"id":"1","name":"Ready"},{"id":"2","name":"Done"}]}}}}}`
	})
	p, err := c.Project(context.Background(), "github.com", "acme", 2, "Status")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "PVT" || p.StatusField.ID != "F" || len(p.StatusField.Options) != 2 {
		t.Fatalf("project = %+v", p)
	}
	if id, ok := p.StatusField.OptionID("Done"); !ok || id != "2" {
		t.Error("OptionID failed")
	}
}

func TestProjectErrors(t *testing.T) {
	c := server(t, func(gql) string {
		return `{"data":{"repositoryOwner":{"__typename":"Organization","projectV2":null}},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a ProjectV2 with the number 9."}]}`
	})
	_, err := c.Project(context.Background(), "github.com", "acme", 9, "Status")
	if err == nil || !strings.Contains(err.Error(), "project` scope") {
		t.Fatalf("got %v", err)
	}
	c = server(t, func(gql) string {
		return `{"data":{"repositoryOwner":{"__typename":"Organization","projectV2":{"id":"P","title":"B","field":{"__typename":"ProjectV2Field","id":"F","name":"Status"}}}}}`
	})
	if _, err := c.Project(context.Background(), "github.com", "acme", 1, "Status"); err == nil || !strings.Contains(err.Error(), "single-select") {
		t.Fatalf("got %v", err)
	}
	bad := NewClient(c.endpoint, "wrong", "test")
	if _, err := bad.Project(context.Background(), "github.com", "acme", 1, "Status"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("got %v", err)
	}
}

func TestItemsPaginationAndPartialErrors(t *testing.T) {
	page := 0
	c := server(t, func(q gql) string {
		page++
		if page == 1 {
			if q.Variables["cursor"] != nil {
				t.Errorf("first page must have no cursor")
			}
			return `{"data":{"node":{"items":{"pageInfo":{"hasNextPage":true,"endCursor":"c1"},"nodes":[
				{"id":"i1","isArchived":false,"fieldValueByName":{"__typename":"ProjectV2ItemFieldSingleSelectValue","name":"Ready"},
				 "content":{"__typename":"Issue","id":"I1","number":1,"title":"One","url":"u1","state":"OPEN","author":{"login":"bob"},
				   "repository":{"nameWithOwner":"acme/app","name":"app","owner":{"login":"acme"}},
				   "labels":{"nodes":[{"name":"bug"}]},"assignees":{"nodes":[{"login":"amy"}]}}},
				{"id":"i2","isArchived":false,"fieldValueByName":null,"content":{"__typename":"PullRequest"}}]}}}}`
		}
		if q.Variables["cursor"] != "c1" {
			t.Errorf("cursor = %v", q.Variables["cursor"])
		}
		return `{"data":{"node":{"items":{"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[
			{"id":"i3","isArchived":false,"fieldValueByName":{"name":"Done"},"content":null}]}}},
			"errors":[{"type":"FORBIDDEN","message":"Resource not accessible","path":["node","items","nodes",0,"content"]}]}`
	})
	items, err := c.Items(context.Background(), &Project{ID: "PVT", StatusField: Field{Name: "Status"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	is := items[0].Issue
	if items[0].Status != "Ready" || is == nil || is.Ref() != "acme/app#1" || !is.HasLabel("BUG") || is.Author != "bob" || is.Assignees[0] != "amy" {
		t.Errorf("item 0 = %+v %+v", items[0], is)
	}
	if items[1].Issue != nil || items[2].Issue != nil || items[2].Status != "Done" {
		t.Errorf("non-issue items wrong: %+v %+v", items[1], items[2])
	}
}

func TestItemsFatalError(t *testing.T) {
	c := server(t, func(gql) string {
		return `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`
	})
	if _, err := c.Items(context.Background(), &Project{ID: "PVT"}); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("got %v", err)
	}
}

func TestSetStatusAndBody(t *testing.T) {
	c := server(t, func(q gql) string {
		if strings.Contains(q.Query, "updateProjectV2ItemFieldValue") {
			if q.Variables["project"] != "PVT" || q.Variables["item"] != "i1" || q.Variables["field"] != "F" || q.Variables["option"] != "o" {
				t.Errorf("vars = %v", q.Variables)
			}
			return `{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"i1"}}}}`
		}
		return `{"data":{"node":{"body":"hello"}}}`
	})
	p := &Project{ID: "PVT", StatusField: Field{ID: "F"}}
	if err := c.SetStatus(context.Background(), p, "i1", "o"); err != nil {
		t.Fatal(err)
	}
	body, err := c.IssueBody(context.Background(), "I1")
	if err != nil || body != "hello" {
		t.Fatalf("body = %q, %v", body, err)
	}
}

func TestViewerAndAssignees(t *testing.T) {
	c := server(t, func(q gql) string {
		switch {
		case strings.Contains(q.Query, "viewer"):
			return `{"data":{"viewer":{"id":"U_1","login":"robot"}}}`
		case strings.Contains(q.Query, "addAssigneesToAssignable"):
			if q.Variables["id"] != "I1" || len(q.Variables["users"].([]any)) != 1 || q.Variables["users"].([]any)[0] != "U_1" {
				t.Errorf("vars = %v", q.Variables)
			}
			return `{"data":{"addAssigneesToAssignable":{"clientMutationId":null}}}`
		}
		if q.Variables["id"] != "I1" {
			t.Errorf("vars = %v", q.Variables)
		}
		return `{"data":{"node":{"assignees":{"nodes":[{"login":"amy"},{"login":"robot"}]}}}}`
	})
	v, err := c.Viewer(context.Background())
	if err != nil || v != (Viewer{ID: "U_1", Login: "robot"}) {
		t.Fatalf("viewer = %+v, %v", v, err)
	}
	logins, err := c.IssueAssignees(context.Background(), "I1")
	if err != nil || strings.Join(logins, ",") != "amy,robot" {
		t.Fatalf("assignees = %v, %v", logins, err)
	}
	if err := c.AddAssignee(context.Background(), "I1", "U_1"); err != nil {
		t.Fatal(err)
	}

	// An installation token of a GitHub App has no user.
	c = server(t, func(gql) string {
		return `{"data":{"viewer":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`
	})
	if _, err := c.Viewer(context.Background()); err == nil || !strings.Contains(err.Error(), "not accessible") {
		t.Fatalf("got %v", err)
	}
}

func TestBlockers(t *testing.T) {
	cases := []struct {
		name, response string
		want           []string
	}{
		{"open and closed blockers", `{"data":{"node":{"issueDependenciesSummary":{"blockedBy":1,"totalBlockedBy":2},
			"blockedBy":{"nodes":[{"number":44,"state":"OPEN","repository":{"nameWithOwner":"acme/app"}},
				{"number":7,"state":"CLOSED","repository":{"nameWithOwner":"acme/lib"}}]}}}}`,
			[]string{"acme/app#44"}},
		{"all blockers closed", `{"data":{"node":{"issueDependenciesSummary":{"blockedBy":0,"totalBlockedBy":1},
			"blockedBy":{"nodes":[{"number":7,"state":"CLOSED","repository":{"nameWithOwner":"acme/lib"}}]}}}}`,
			nil},
		{"no blockers", `{"data":{"node":{"issueDependenciesSummary":{"blockedBy":0,"totalBlockedBy":0},"blockedBy":{"nodes":[]}}}}`,
			nil},
		// A blocker in a repository the token cannot read is not listed;
		// only the summary counts it.
		{"blocker not visible", `{"data":{"node":{"issueDependenciesSummary":{"blockedBy":2,"totalBlockedBy":2},
			"blockedBy":{"nodes":[{"number":44,"state":"OPEN","repository":{"nameWithOwner":"acme/app"}},null]}}},
			"errors":[{"type":"FORBIDDEN","message":"Resource not accessible","path":["node","blockedBy","nodes",1]}]}`,
			[]string{"acme/app#44", "1 more not visible to the token"}},
	}
	for _, tc := range cases {
		c := server(t, func(q gql) string {
			if q.Variables["id"] != "I45" || !strings.Contains(q.Query, "blockedBy(first: $first)") {
				t.Errorf("%s: query %s %v", tc.name, q.Query, q.Variables)
			}
			return tc.response
		})
		got, err := c.Blockers(context.Background(), "I45")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBlockersErrors(t *testing.T) {
	c := server(t, func(gql) string {
		return `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`
	})
	if _, err := c.Blockers(context.Background(), "I1"); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("got %v", err)
	}

	// GitHub Enterprise Server without issue dependencies: no blockers, and
	// the query is not sent again.
	calls := 0
	c = server(t, func(gql) string {
		calls++
		return `{"errors":[{"path":["query","node","... on Issue","blockedBy"],"extensions":{"code":"undefinedField","typeName":"Issue","fieldName":"blockedBy"},
			"message":"Field 'blockedBy' doesn't exist on type 'Issue'"}]}`
	})
	for range 2 {
		if got, err := c.Blockers(context.Background(), "I1"); err != nil || got != nil {
			t.Fatalf("got %v, %v", got, err)
		}
	}
	if calls != 1 {
		t.Errorf("calls = %d", calls)
	}
}

func TestRefreshesRefusedToken(t *testing.T) {
	calls := 0
	c := server(t, func(gql) string { calls++; return `{"data":{"viewer":{"id":"U","login":"me"}}}` })
	c.token = "expired"
	c.refresh = func(context.Context) (string, error) { return "tok", nil }
	if v, err := c.Viewer(context.Background()); err != nil || v.Login != "me" || calls != 1 {
		t.Fatalf("got %+v %v, calls = %d", v, err, calls)
	}

	refreshes := 0
	c.token = "revoked"
	c.refresh = func(context.Context) (string, error) { refreshes++; return "revoked", nil }
	if _, err := c.Viewer(context.Background()); err == nil || !strings.Contains(err.Error(), "401") || refreshes != 1 {
		t.Fatalf("got %v, refreshes = %d", err, refreshes)
	}
}

func TestRefusedTokenKeepsUser(t *testing.T) {
	users := map[string]string{"alice1": "alice"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := users[strings.TrimPrefix(r.Header.Get("Authorization"), "bearer ")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "viewer") {
			_, _ = w.Write([]byte(`{"data":{"viewer":{"id":"U_` + user + `","login":"` + user + `"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"repositoryOwner":{"__typename":"User","projectV2":{"id":"P","title":"B","number":1,
			"field":{"__typename":"ProjectV2SingleSelectField","id":"F","name":"Status","options":[{"id":"1","name":"Ready"}]}}}}}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MY_TOKEN", "alice1")
	ctx := context.Background()
	tr, err := Open(ctx, Options{APIURL: srv.URL, Owner: "acme", Number: 1, StatusField: "Status", TokenEnv: "MY_TOKEN",
		Statuses: map[string]string{"ready": "Ready"}, User: true})
	if err != nil {
		t.Fatal(err)
	}

	users = map[string]string{"alice2": "alice", "bob1": "bob"}
	t.Setenv("MY_TOKEN", "bob1")
	if _, err := tr.board.Viewer(ctx); err == nil || !strings.Contains(err.Error(), "belongs to bob, not to alice") {
		t.Fatalf("another user's token: got %v", err)
	}
	t.Setenv("MY_TOKEN", "alice2")
	if v, err := tr.board.Viewer(ctx); err != nil || v.Login != "alice" {
		t.Fatalf("new token of the same user: got %+v %v", v, err)
	}
}

func TestResolveTokenFromEnv(t *testing.T) {
	t.Setenv("MY_TOKEN", "abc")
	tok, err := ResolveToken(context.Background(), "github.com", "MY_TOKEN")
	if err != nil || tok != "abc" {
		t.Fatalf("got %q %v", tok, err)
	}
}

func TestAddLabelCreatesMissingLabel(t *testing.T) {
	var calls []string
	created := false
	c := server(t, func(q gql) string {
		switch {
		case strings.Contains(q.Query, "repository(owner"):
			calls = append(calls, "label")
			if q.Variables["owner"] != "acme" || q.Variables["name"] != "app" || q.Variables["label"] != "t3aw:w1" {
				t.Errorf("vars = %v", q.Variables)
			}
			if created {
				return `{"data":{"repository":{"id":"R","label":{"id":"L"}}}}`
			}
			return `{"data":{"repository":{"id":"R","label":null}}}`
		case strings.Contains(q.Query, "createLabel"):
			calls = append(calls, "create")
			created = true
			return `{"data":{"createLabel":{"label":{"id":"L"}}}}`
		case strings.Contains(q.Query, "addLabelsToLabelable"):
			calls = append(calls, "add:"+q.Variables["id"].(string)+":"+q.Variables["labels"].([]any)[0].(string))
			return `{"data":{"addLabelsToLabelable":{"clientMutationId":null}}}`
		case strings.Contains(q.Query, "removeLabelsFromLabelable"):
			calls = append(calls, "remove:"+q.Variables["labels"].([]any)[0].(string))
			return `{"data":{"removeLabelsFromLabelable":{"clientMutationId":null}}}`
		}
		t.Errorf("unexpected query %s", q.Query)
		return `{}`
	})
	is := &Issue{NodeID: "I1", Repository: "acme/app", RepoOwner: "acme", RepoName: "app"}
	ctx := context.Background()
	if err := c.AddLabel(ctx, is, "t3aw:w1"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveLabel(ctx, is, "t3aw:w1"); err != nil {
		t.Fatal(err)
	}
	want := "label create add:I1:L label remove:L"
	if got := strings.Join(calls, " "); got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
}
