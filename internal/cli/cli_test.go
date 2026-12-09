package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
)

// fakeGitHub serves the GraphQL queries t3aw sends.
type fakeGitHub struct {
	mu     sync.Mutex
	status map[string]string // item id -> status name
}

var options = []map[string]string{
	{"id": "o-ready", "name": "Ready"}, {"id": "o-prog", "name": "In Progress"},
	{"id": "o-q", "name": "Needs Info"}, {"id": "o-rev", "name": "In Review"}, {"id": "o-fail", "name": "Blocked"},
}

func optionName(id string) string {
	for _, o := range options {
		if o["id"] == id {
			return o["name"]
		}
	}
	return ""
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var q struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.Unmarshal(raw, &q)
	var data any
	switch {
	case strings.Contains(q.Query, "repositoryOwner"):
		data = map[string]any{"repositoryOwner": map[string]any{"__typename": "Organization", "projectV2": map[string]any{
			"id": "PVT", "title": "Board", "url": "https://github.com/orgs/acme/projects/1", "number": 1, "closed": false,
			"field": map[string]any{"__typename": "ProjectV2SingleSelectField", "id": "FIELD", "name": "Status", "options": options},
		}}}
	case strings.Contains(q.Query, "updateProjectV2ItemFieldValue"):
		f.status[q.Variables["item"].(string)] = optionName(q.Variables["option"].(string))
		data = map[string]any{"updateProjectV2ItemFieldValue": map[string]any{"projectV2Item": map[string]any{"id": q.Variables["item"]}}}
	case strings.Contains(q.Query, "items("):
		var nodes []any
		for i, id := range []string{"i1", "i2", "i3"} {
			nodes = append(nodes, map[string]any{
				"id": id, "isArchived": false,
				"fieldValueByName": map[string]any{"name": f.status[id]},
				"content": map[string]any{
					"__typename": "Issue", "id": "I_" + id, "number": i + 1, "title": "Issue " + id,
					"url": "https://github.com/acme/app/issues/" + id, "state": "OPEN",
					"repository": map[string]any{"nameWithOwner": "acme/app", "name": "app", "owner": map[string]any{"login": "acme"}},
					"labels":     map[string]any{"nodes": []any{}}, "assignees": map[string]any{"nodes": []any{}},
				},
			})
		}
		data = map[string]any{"node": map[string]any{"items": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": nodes}}}
	case strings.Contains(q.Query, "body"):
		data = map[string]any{"node": map[string]any{"body": "Please do the thing."}}
	default:
		http.Error(w, "unexpected query", http.StatusBadRequest)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func setup(t *testing.T) (dir string, gh *fakeGitHub, hooks *[]map[string]any) {
	t.Helper()
	gh = &fakeGitHub{status: map[string]string{"i1": "Ready", "i2": "Ready", "i3": "Ready"}}
	ghSrv := httptest.NewServer(gh)
	t.Cleanup(ghSrv.Close)

	var mu sync.Mutex
	hooks = &[]map[string]any{}
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*hooks = append(*hooks, body)
		w.Header().Set("X-T3-Hook-Outcome", "accepted")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"deliveryId":"d"}`))
	}))
	t.Cleanup(hookSrv.Close)

	dir = t.TempDir()
	cfg := strings.Replace(config.Example(), "  owner: my-org\n", "  owner: acme\n  api_url: "+ghSrv.URL+"\n", 1)
	if !strings.Contains(cfg, ghSrv.URL) {
		t.Fatal("could not patch the example config")
	}
	cfg = strings.Replace(cfg, "concurrency: 2", "concurrency: 2\nstate_file: "+filepath.Join(dir, "state.json"), 1)
	if err := os.WriteFile(filepath.Join(dir, config.FileName), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_TOKEN", "test-token")
	t.Setenv("T3AW_WEBHOOK_URL", hookSrv.URL+"/api/hooks/h/token")
	t.Setenv("T3AW_WEBHOOK_SECRET", "")
	return dir, gh, hooks
}

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := New(BuildInfo{Version: "1.0.0-test", Commit: "c", Date: "d"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestRunOnceWebhook(t *testing.T) {
	dir, gh, hooks := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)

	out, err := run(t, "run", "--once", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(*hooks) != 2 {
		t.Fatalf("expected 2 webhook calls, got %d\n%s", len(*hooks), out)
	}
	if gh.status["i1"] != "In Progress" || gh.status["i2"] != "In Progress" || gh.status["i3"] != "Ready" {
		t.Errorf("statuses = %v", gh.status)
	}
	first := (*hooks)[0]
	if issue := first["issue"].(map[string]any); issue["number"].(float64) != 1 || issue["body"] != "Please do the thing." {
		t.Errorf("issue payload = %v", issue)
	}
	if p := first["prompt"].(string); !strings.Contains(p, "acme/app#1") || !strings.Contains(p, "`o-q`") {
		t.Errorf("prompt = %s", p)
	}

	// Agent finished #1: next run starts #3.
	gh.status["i1"] = "In Review"
	if out, err := run(t, "run", "--once", "-c", cfgPath); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(*hooks) != 3 || gh.status["i3"] != "In Progress" {
		t.Fatalf("expected #3 to start, hooks=%d statuses=%v", len(*hooks), gh.status)
	}

	out, err = run(t, "status", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"Sessions started by t3aw: 2 of 2", "acme/app#2", "acme/app#3", "Ready queue: 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
}

func TestValidateAndPrompt(t *testing.T) {
	dir, _, _ := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)

	out, err := run(t, "validate", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "OK") || !strings.Contains(out, "/api/hooks/h/***") || strings.Contains(out, "token") {
		t.Errorf("validate output:\n%s", out)
	}

	out, err = run(t, "prompt", "--t3-task", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "{{body.issue.number}}") || !strings.Contains(out, "--id {{body.issue.item_id}}") || !strings.Contains(out, `"Needs Info"`) {
		t.Errorf("t3 task prompt:\n%s", out)
	}

	out, err = run(t, "prompt", "--issue", "2", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "acme/app#2 – Issue i2") {
		t.Errorf("issue prompt:\n%s", out)
	}
	out, err = run(t, "prompt", "--issue", "2", "--resume", "-c", cfgPath)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "acme/app#2 is back in \"Ready\"") {
		t.Errorf("resume prompt:\n%s", out)
	}
	if _, err := run(t, "prompt", "--t3-task", "--resume", "-c", cfgPath); err == nil {
		t.Error("--resume without --issue must fail")
	}
	if _, err := run(t, "prompt", "-c", cfgPath); err == nil {
		t.Error("prompt without flags must fail")
	}
	if _, err := run(t, "prompt", "--issue", "99", "-c", cfgPath); err == nil {
		t.Error("unknown issue must fail")
	}
}

func TestValidateReportsUnknownStatus(t *testing.T) {
	dir, _, _ := setup(t)
	cfgPath := filepath.Join(dir, config.FileName)
	raw, _ := os.ReadFile(cfgPath)
	_ = os.WriteFile(cfgPath, bytes.Replace(raw, []byte("question: Needs Info"), []byte("question: Waiting"), 1), 0o644)
	_, err := run(t, "validate", "-c", cfgPath)
	if err == nil || !strings.Contains(err.Error(), `"Waiting"`) || !strings.Contains(err.Error(), `available options`) {
		t.Fatalf("got %v", err)
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	if out, err := run(t, "init", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := run(t, "init", dir); err == nil {
		t.Error("second init must refuse to overwrite")
	}
	if _, err := run(t, "init", "--force", dir); err != nil {
		t.Error(err)
	}
	if _, err := config.Load(filepath.Join(dir, config.FileName)); err != nil {
		t.Errorf("generated config invalid: %v", err)
	}
}
