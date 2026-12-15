package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimal = `
github:
  owner: acme
  project: 3
statuses:
  ready: Ready
  in_progress: In Progress
  question: Needs Info
`

func TestLoadDefaults(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, FileName, minimal))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHub.Host != "github.com" || cfg.GitHub.StatusField != "Status" {
		t.Errorf("github defaults: %+v", cfg.GitHub)
	}
	if cfg.Jira != nil || len(cfg.Trackers()) != 1 {
		t.Errorf("only github is configured: %+v", cfg.Trackers())
	}
	if cfg.Concurrency != 1 || cfg.PollInterval.Duration != time.Minute {
		t.Errorf("concurrency/poll defaults: %d %s", cfg.Concurrency, cfg.PollInterval)
	}
	if cfg.Dispatcher.Type != DispatcherWebhook || cfg.Dispatcher.Webhook.URLEnv != "T3AW_WEBHOOK_URL" {
		t.Errorf("dispatcher defaults: %+v", cfg.Dispatcher)
	}
	gh, ok := cfg.Tracker(TrackerGitHub)
	if !ok || !gh.Enabled || gh.Prompt != DefaultPrompts[TrackerGitHub] || gh.ResumePrompt != DefaultResumePrompts[TrackerGitHub] {
		t.Error("expected default prompts")
	}
	if gh.Dispatcher.CLI.Title != "#{{.issue.number}} {{.issue.title}}" || gh.Statuses[RoleReady] != "Ready" {
		t.Errorf("github settings: %+v", gh)
	}
	if cfg.CLIProject(gh.Dispatcher) != dir {
		t.Errorf("cli project = %s, want %s", cfg.CLIProject(gh.Dispatcher), dir)
	}
}

func TestLocalOverride(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, FileName, minimal+"concurrency: 2\nstatuses_extra: x\n")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "statuses_extra") {
		t.Fatalf("unknown fields must fail, got %v", err)
	}
	path = write(t, dir, FileName, minimal+"concurrency: 2\n")
	write(t, dir, LocalFileName, "concurrency: 5\ndispatcher:\n  webhook:\n    url: http://127.0.0.1:3773/api/hooks/a/b\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Concurrency != 5 {
		t.Errorf("local override not applied: %d", cfg.Concurrency)
	}
	if cfg.Statuses[RoleReady] != "Ready" {
		t.Error("base statuses lost")
	}
	t.Setenv("T3AW_WEBHOOK_URL", "")
	u, err := cfg.Dispatcher.WebhookURL()
	if err != nil || u != "http://127.0.0.1:3773/api/hooks/a/b" {
		t.Errorf("webhook url = %q, %v", u, err)
	}
	t.Setenv("T3AW_WEBHOOK_URL", "http://env/api/hooks/x/y")
	if u, _ := cfg.Dispatcher.WebhookURL(); u != "http://env/api/hooks/x/y" {
		t.Errorf("env must win, got %q", u)
	}
}

func TestEmptyLocalFile(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, FileName, minimal)
	write(t, dir, LocalFileName, "")
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestDurations(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, FileName, minimal+"poll_interval: 90\nstale_after: 2h\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PollInterval.Duration != 90*time.Second || cfg.StaleAfter.Duration != 2*time.Hour {
		t.Errorf("got %s / %s", cfg.PollInterval, cfg.StaleAfter)
	}
	if _, err := Load(write(t, dir, FileName, minimal+"poll_interval: soon\n")); err == nil {
		t.Error("invalid duration must fail")
	}
}

func TestValidate(t *testing.T) {
	// The webhook cases must not depend on the caller's environment.
	t.Setenv("T3AW_WEBHOOK_URL", "")
	t.Setenv("T3AW_TEST_UNSET", "")
	cases := map[string]string{
		"github.owner":                         "github: {project: 1}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"statuses.question":                    "github: {owner: a, project: 1}\nstatuses: {ready: A, in_progress: B}\n",
		"cannot be shared":                     "github: {owner: a, project: 1}\nstatuses: {ready: A, in_progress: A, question: C}\n",
		"lower_snake_case":                     "github: {owner: a, project: 1}\nstatuses: {ready: A, in_progress: B, question: C, In-Review: D}\n",
		"dispatcher.type":                      minimal + "dispatcher: {type: carrier-pigeon}\n",
		"provider and model":                   minimal + "dispatcher: {type: cli, cli: {provider: claudeAgent}}\n",
		"needs dispatcher":                     minimal + "dispatcher: {type: cli, cli: {branch: x}}\n",
		"poll_interval":                        minimal + "poll_interval: 1s\n",
		"owner/name":                           minimal + "filters: {repositories: [backend]}\n",
		"github or jira: required":             "statuses: {ready: A, in_progress: B, question: C}\n",
		"jira.project: required":               "jira: {jql: x}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"is not a project key":                 "jira: {project: team-1}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"must not contain ORDER BY":            "jira: {project: TEAM, jql: 'labels = a order by rank'}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"jira.statuses.question: required":     minimal + "jira: {project: TEAM, statuses: {ready: A, in_progress: B}}\n",
		"statuses.in_progress and jira.statu":  minimal + "jira: {project: TEAM, statuses: {ready: Ready, in_progress: READY, question: C}}\n",
		"jira.filters.repositories: not sup":   minimal + "jira: {project: TEAM, filters: {repositories: [a/b]}}\n",
		"jira.concurrency: must not be neg":    minimal + "jira: {project: TEAM, concurrency: -1}\n",
		"jira.dispatcher.cli: provider":        minimal + "jira: {project: TEAM, dispatcher: {type: cli, cli: {model: x}}}\n",
		"field nope not found":                 minimal + "jira: {project: TEAM, dispatcher: {nope: 1}}\n",
		"statuses: required":                   "jira: {project: TEAM}\n",
		"worker_id: \"My Mac\"":                minimal + "worker_id: My Mac\n",
		"review.prompt: required":              "github: {owner: a, project: 1, workflows: {review: {dispatcher: {type: cli}}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"its own T3 Code task":                 "github: {owner: a, project: 1, workflows: {review: {prompt: x}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"workflow names must be lower_snake":   "github: {owner: a, project: 1, workflows: {Review: {prompt: x, dispatcher: {type: cli}}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"workflows cannot be nested":           "github: {owner: a, project: 1, workflows: {r: {prompt: x, dispatcher: {type: cli}, workflows: {s: {}}}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"field nope not found in type config.": "github: {owner: a, project: 1, workflows: {r: {nope: 1}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"workflows.r.statuses.question: req":   "github: {owner: a, project: 1, workflows: {r: {prompt: x, dispatcher: {type: cli}, statuses: {ready: R, in_progress: P}}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"workflow \"r\" is defined twice":      "github: {owner: a, project: 1, workflows: {r: {prompt: x}, r: {prompt: y}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		// An unset url_env falls back to the main workflow's url.
		"r.dispatcher.webhook: set url_env": "dispatcher: {webhook: {url: 'https://t3/a'}}\ngithub: {owner: a, project: 1, workflows: {r: {prompt: x, dispatcher: {webhook: {url_env: T3AW_TEST_UNSET}}}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		// Two workflows share a URL while the main workflow uses the CLI.
		"github/r posts there":   "dispatcher: {type: cli, cli: {provider: p, model: m}}\ngithub: {owner: a, project: 1, workflows: {r: {prompt: x, dispatcher: {type: webhook, webhook: {url: 'https://t3/r'}}}, s: {prompt: y, dispatcher: {type: webhook, webhook: {url: 'https://t3/r'}}}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"recursive YAML aliases": "github: {owner: a, project: 1, workflows: {review: &w {prompt: *w}}}\nstatuses: {ready: A, in_progress: B, question: C}\n",
	}
	for want, content := range cases {
		dir := t.TempDir()
		_, err := Load(write(t, dir, FileName, content))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestFind(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, FileName, minimal)
	sub := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Find(sub)
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(dir, FileName) {
		t.Errorf("Find = %s", got)
	}
}

func TestExampleIsValid(t *testing.T) {
	for _, trackers := range [][]string{nil, {TrackerJira}, {TrackerJira, TrackerGitHub}} {
		dir := t.TempDir()
		cfg, err := Load(write(t, dir, FileName, Example(trackers...)))
		if err != nil {
			t.Fatalf("%v: %v", trackers, err)
		}
		if len(trackers) == 0 {
			trackers = []string{TrackerGitHub}
		}
		if len(cfg.Trackers()) != len(trackers) {
			t.Errorf("%v: trackers = %+v", trackers, cfg.Trackers())
		}
		for _, name := range trackers {
			ts, ok := cfg.Tracker(name)
			if !ok {
				t.Fatalf("%v: %s missing", trackers, name)
			}
			if strings.TrimSpace(ts.Prompt) != strings.TrimSpace(DefaultPrompts[name]) {
				t.Errorf("%v: %s example prompt differs from the default prompt", trackers, name)
			}
			if strings.TrimSpace(ts.ResumePrompt) != strings.TrimSpace(DefaultResumePrompts[name]) {
				t.Errorf("%v: %s example resume_prompt differs from the default", trackers, name)
			}
			if ts.Dispatcher.CLI.Title != DefaultTitles[name] {
				t.Errorf("%v: %s title = %q", trackers, name, ts.Dispatcher.CLI.Title)
			}
		}
		if len(trackers) > 1 && cfg.Prompt != "" {
			t.Errorf("%v: with several trackers the prompts belong to the tracker sections", trackers)
		}
		if cfg.Concurrency != 2 || cfg.Statuses[RoleFailed] != "Blocked" {
			t.Errorf("unexpected example values: %d %v", cfg.Concurrency, cfg.Statuses)
		}
	}
}

func TestTrackerOverrides(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, FileName, `
github: {owner: acme, project: 3, concurrency: 1}
jira:
  project: team
  enabled: false
  statuses: {ready: Selected, in_progress: In Progress, question: Waiting}
  prompt: "Jira {{.issue.key}}"
  dispatcher:
    webhook: {url_env: JIRA_HOOK}
    cli: {branch: "f/{{.issue.key}}", worktree: main}
statuses: {ready: Ready, in_progress: In Progress, question: Needs Info}
filters: {repositories: [acme/app], labels: [agent]}
prompt: "shared {{.issue.title}}"
dispatcher:
  type: cli
  webhook: {headers: {X-A: "1"}}
  cli: {title: "T {{.issue.title}}", options: {effort: high}, provider: p, model: m}
`)
	write(t, dir, LocalFileName, "jira:\n  enabled: true\n  dispatcher:\n    cli: {options: {fast: \"true\"}}\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	gh, _ := cfg.Tracker(TrackerGitHub)
	j, ok := cfg.Tracker(TrackerJira)
	if !ok || !j.Enabled {
		t.Fatalf("jira must be enabled by the local file: %+v", j)
	}
	if cfg.Jira.Project != "TEAM" || cfg.Jira.OrderBy != "Rank ASC" || cfg.Jira.Command != "acli" {
		t.Errorf("jira defaults: %+v", cfg.Jira)
	}
	if gh.Concurrency != 1 || j.Concurrency != 0 {
		t.Errorf("concurrency: %d %d", gh.Concurrency, j.Concurrency)
	}
	if gh.Statuses["ready"] != "Ready" || j.Statuses["ready"] != "Selected" {
		t.Errorf("statuses: %v / %v", gh.Statuses, j.Statuses)
	}
	if len(gh.Filters.Repositories) != 1 || len(j.Filters.Repositories) != 0 || j.Filters.Labels[0] != "agent" {
		t.Errorf("filters: %+v / %+v", gh.Filters, j.Filters)
	}
	if gh.Prompt != "shared {{.issue.title}}" || j.Prompt != "Jira {{.issue.key}}" || j.ResumePrompt != DefaultResumePrompts[TrackerJira] {
		t.Errorf("prompts: %q / %q", gh.Prompt, j.Prompt)
	}
	d := j.Dispatcher
	if d.Type != DispatcherCLI || d.Webhook.URLEnv != "JIRA_HOOK" || d.CLI.Branch != "f/{{.issue.key}}" || d.CLI.Title != "T {{.issue.title}}" {
		t.Errorf("jira dispatcher: %+v", d)
	}
	if d.CLI.Options["effort"] != "high" || d.CLI.Options["fast"] != "true" || d.Webhook.Headers["X-A"] != "1" {
		t.Errorf("maps must merge: %v %v", d.CLI.Options, d.Webhook.Headers)
	}
	if _, ok := cfg.Dispatcher.CLI.Options["fast"]; ok || gh.Dispatcher.CLI.Branch != "" || gh.Dispatcher.Webhook.URLEnv != "T3AW_WEBHOOK_URL" {
		t.Errorf("an override must not leak into the shared settings: %+v", gh.Dispatcher)
	}
}

func TestWorkflows(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, FileName, `
statuses: {ready: Ready, in_progress: In Progress, question: Needs Info, review: In Review}
filters: &f {labels: [agent]}
github:
  owner: acme
  project: 3
  concurrency: 2
  workflows:
    review:
      statuses: {ready: In Review, in_progress: Reviewing, question: Needs Info, approved: Approved}
      filters: *f
      prompt: "Review {{.issue.title}}"
      dispatcher:
        type: cli
        cli: {provider: p, model: m}
    staged:
      # Disabled until it has a T3 Code task of its own.
      enabled: false
      prompt: "Later"
`)
	// A workflow in the local file is merged into the committed one.
	write(t, dir, LocalFileName, "github:\n  workflows:\n    review:\n      enabled: false\n      dispatcher:\n        cli: {options: {effort: high}}\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.Trackers()); n != 3 {
		t.Fatalf("trackers = %d", n)
	}
	main, _ := cfg.Tracker(TrackerGitHub)
	r, ok := cfg.Tracker("github/review")
	if !ok || r.Tracker != TrackerGitHub || r.Workflow != "review" || r.Enabled {
		t.Fatalf("review = %+v", r)
	}
	if r.Prompt != "Review {{.issue.title}}" || r.ResumePrompt != DefaultResumePrompts[TrackerGitHub] || r.Statuses[RoleReady] != "In Review" {
		t.Errorf("review settings: %+v", r)
	}
	if r.Concurrency != 2 || r.Filters.Labels[0] != "agent" || r.Dispatcher.CLI.Title != "review: "+DefaultTitles[TrackerGitHub] {
		t.Errorf("review must inherit the tracker's settings: %+v", r)
	}
	if d := r.Dispatcher; d.Type != DispatcherCLI || d.CLI.Model != "m" || d.CLI.Options["effort"] != "high" {
		t.Errorf("review dispatcher: %+v", d)
	}
	if main.Dispatcher.Type != DispatcherWebhook || main.Prompt != DefaultPrompts[TrackerGitHub] || !main.Enabled {
		t.Errorf("the workflow must not leak into the main one: %+v", main)
	}
	// The review is disabled: its statuses are polled only when it is selected.
	want := []string{"In Progress", "Needs Info", "Ready", "In Review"}
	if got := cfg.StatusNames(TrackerGitHub); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("status names = %v", got)
	}
	want = append(want, "Approved", "Reviewing")
	if got := cfg.StatusNames(TrackerGitHub, "github/review"); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("status names with the review selected = %v", got)
	}
}

func TestWorkflowTitles(t *testing.T) {
	// A workflow whose thread title another workflow of the tracker already
	// uses gets its name in front.
	path := write(t, t.TempDir(), FileName, `
statuses: {ready: Ready, in_progress: In Progress, question: Needs Info}
dispatcher: {type: cli, cli: {provider: p, model: m}}
github:
  owner: acme
  project: 3
  workflows:
    a: {prompt: x}
    b: {prompt: x, dispatcher: {cli: {title: "Check {{.issue.ref}}"}}}
    c: {prompt: x, dispatcher: {cli: {title: "Check {{.issue.ref}}"}}}
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"github":   DefaultTitles[TrackerGitHub],
		"github/a": "a: " + DefaultTitles[TrackerGitHub],
		"github/b": "Check {{.issue.ref}}",
		"github/c": "c: Check {{.issue.ref}}",
	} {
		if ts, _ := cfg.Tracker(name); ts.Dispatcher.CLI.Title != want {
			t.Errorf("%s: title %q, want %q", name, ts.Dispatcher.CLI.Title, want)
		}
	}

	// The prefix must not make the title match another one.
	path = write(t, t.TempDir(), FileName, `
statuses: {ready: Ready, in_progress: In Progress, question: Needs Info}
dispatcher: {type: cli, cli: {provider: p, model: m, title: "review: Shared"}}
github:
  owner: acme
  project: 3
  workflows:
    a: {prompt: x, dispatcher: {cli: {title: Shared}}}
    review: {prompt: x, dispatcher: {cli: {title: Shared}}}
`)
	if cfg, err = Load(path); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"github":        "review: Shared",
		"github/a":      "Shared",
		"github/review": "review: review: Shared",
	} {
		if ts, _ := cfg.Tracker(name); ts.Dispatcher.CLI.Title != want {
			t.Errorf("%s: title %q, want %q", name, ts.Dispatcher.CLI.Title, want)
		}
	}
}

func TestHostWorkerID(t *testing.T) {
	cases := map[string]string{
		"Niklass-MacBook-Pro.local": "niklass-macbook-pro",
		"build box":                 "build-box",
		"ci_runner-01":              "ci_runner-01",
		"-äbc-":                     "bc",
		".local":                    "",
		strings.Repeat("a", 45):     strings.Repeat("a", 40),
	}
	for host, want := range cases {
		got := HostWorkerID(host)
		if got != want {
			t.Errorf("%q: got %q, want %q", host, got, want)
		}
		if got != "" && !workerID.MatchString(got) {
			t.Errorf("%q: %q is no valid worker_id", host, got)
		}
	}
}
