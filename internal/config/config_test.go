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
	if cfg.Concurrency != 1 || cfg.PollInterval.Duration != time.Minute {
		t.Errorf("concurrency/poll defaults: %d %s", cfg.Concurrency, cfg.PollInterval)
	}
	if cfg.Dispatcher.Type != DispatcherWebhook || cfg.Dispatcher.Webhook.URLEnv != "T3AW_WEBHOOK_URL" {
		t.Errorf("dispatcher defaults: %+v", cfg.Dispatcher)
	}
	if cfg.Prompt != DefaultPrompt || cfg.ResumePrompt != DefaultResumePrompt {
		t.Error("expected default prompts")
	}
	if cfg.CLIProject() != dir {
		t.Errorf("cli project = %s, want %s", cfg.CLIProject(), dir)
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
	u, err := cfg.WebhookURL()
	if err != nil || u != "http://127.0.0.1:3773/api/hooks/a/b" {
		t.Errorf("webhook url = %q, %v", u, err)
	}
	t.Setenv("T3AW_WEBHOOK_URL", "http://env/api/hooks/x/y")
	if u, _ := cfg.WebhookURL(); u != "http://env/api/hooks/x/y" {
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
	cases := map[string]string{
		"github.owner":       "github: {project: 1}\nstatuses: {ready: A, in_progress: B, question: C}\n",
		"statuses.question":  "github: {owner: a, project: 1}\nstatuses: {ready: A, in_progress: B}\n",
		"cannot be shared":   "github: {owner: a, project: 1}\nstatuses: {ready: A, in_progress: A, question: C}\n",
		"lower_snake_case":   "github: {owner: a, project: 1}\nstatuses: {ready: A, in_progress: B, question: C, In-Review: D}\n",
		"dispatcher.type":    minimal + "dispatcher: {type: carrier-pigeon}\n",
		"provider and model": minimal + "dispatcher: {type: cli, cli: {provider: claudeAgent}}\n",
		"needs dispatcher":   minimal + "dispatcher: {type: cli, cli: {branch: x}}\n",
		"poll_interval":      minimal + "poll_interval: 1s\n",
		"owner/name":         minimal + "filters: {repositories: [backend]}\n",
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
	dir := t.TempDir()
	cfg, err := Load(write(t, dir, FileName, Example()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(cfg.Prompt) != strings.TrimSpace(DefaultPrompt) {
		t.Error("example prompt differs from the default prompt")
	}
	if strings.TrimSpace(cfg.ResumePrompt) != strings.TrimSpace(DefaultResumePrompt) {
		t.Error("example resume_prompt differs from the default resume prompt")
	}
	if cfg.Concurrency != 2 || cfg.Statuses[RoleFailed] != "Blocked" {
		t.Errorf("unexpected example values: %d %v", cfg.Concurrency, cfg.Statuses)
	}
}
