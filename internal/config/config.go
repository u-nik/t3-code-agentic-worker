// Package config loads and validates the project-level agentic-worker.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	// FileName is the name of the project configuration file.
	FileName = "agentic-worker.yaml"
	// LocalFileName is an optional, uncommitted per-machine override file
	// that is merged on top of FileName.
	LocalFileName = "agentic-worker.local.yaml"

	// DispatcherWebhook starts sessions through a T3 Code webhook trigger.
	DispatcherWebhook = "webhook"
	// DispatcherCLI starts sessions through `t3 thread start`.
	DispatcherCLI = "cli"

	// Status roles the worker itself relies on.
	RoleReady      = "ready"
	RoleInProgress = "in_progress"
	RoleQuestion   = "question"
	// RoleFailed is optional. When set, the worker moves an issue there if a
	// tracked session ends without the agent changing the status.
	RoleFailed = "failed"
)

// RequiredRoles must be present in the statuses map.
var RequiredRoles = []string{RoleReady, RoleInProgress, RoleQuestion}

var roleName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// Config is the content of agentic-worker.yaml.
type Config struct {
	Version      int               `yaml:"version"`
	GitHub       GitHub            `yaml:"github"`
	Statuses     map[string]string `yaml:"statuses"`
	Filters      Filters           `yaml:"filters"`
	Concurrency  int               `yaml:"concurrency"`
	PollInterval Duration          `yaml:"poll_interval"`
	StaleAfter   Duration          `yaml:"stale_after"`
	StateFile    string            `yaml:"state_file"`
	Dispatcher   Dispatcher        `yaml:"dispatcher"`
	Prompt       string            `yaml:"prompt"`
	ResumePrompt string            `yaml:"resume_prompt"`

	// Path is the absolute path of the loaded agentic-worker.yaml.
	Path string `yaml:"-"`
	// LocalPath is the absolute path of the merged local override, if any.
	LocalPath string `yaml:"-"`
}

// GitHub selects the GitHub Project (v2) to watch.
type GitHub struct {
	Host        string `yaml:"host"`
	APIURL      string `yaml:"api_url"`
	Owner       string `yaml:"owner"`
	Project     int    `yaml:"project"`
	StatusField string `yaml:"status_field"`
	TokenEnv    string `yaml:"token_env"`
}

// Filters narrow down which issues in the ready status are picked up.
type Filters struct {
	Repositories  []string `yaml:"repositories"`
	Labels        []string `yaml:"labels"`
	ExcludeLabels []string `yaml:"exclude_labels"`
}

// Dispatcher selects how a T3 Code session is started.
type Dispatcher struct {
	Type    string  `yaml:"type"`
	Webhook Webhook `yaml:"webhook"`
	CLI     CLI     `yaml:"cli"`
}

// Webhook configures the T3 Code webhook trigger.
type Webhook struct {
	URL             string            `yaml:"url"`
	URLEnv          string            `yaml:"url_env"`
	SecretEnv       string            `yaml:"secret_env"`
	SignatureHeader string            `yaml:"signature_header"`
	Headers         map[string]string `yaml:"headers"`
	Timeout         Duration          `yaml:"timeout"`
}

// CLI configures `t3 thread start`.
type CLI struct {
	Command  string            `yaml:"command"`
	BaseDir  string            `yaml:"base_dir"`
	Project  string            `yaml:"project"`
	Provider string            `yaml:"provider"`
	Model    string            `yaml:"model"`
	Options  map[string]string `yaml:"options"`
	Worktree string            `yaml:"worktree"`
	Branch   string            `yaml:"branch"`
	Title    string            `yaml:"title"`
	Timeout  Duration          `yaml:"timeout"`
}

// Duration accepts Go duration strings ("90s", "5m") or plain seconds.
type Duration struct{ time.Duration }

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return err
	}
	s = strings.TrimSpace(s)
	if s == "" {
		d.Duration = 0
		return nil
	}
	if isDigits(s) {
		var secs int64
		if _, err := fmt.Sscan(s, &secs); err != nil {
			return err
		}
		d.Duration = time.Duration(secs) * time.Second
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q (use e.g. 60s, 5m, 2h)", node.Line, s)
	}
	d.Duration = v
	return nil
}

// MarshalYAML implements yaml.Marshaler.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// Find walks up from dir until it finds FileName.
func Find(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		candidate := filepath.Join(abs, FileName)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", fmt.Errorf("no %s found in %s or any parent directory (run `t3aw init` to create one)", FileName, dir)
		}
		abs = parent
	}
}

// Load reads the config at path, merges an optional agentic-worker.local.yaml
// from the same directory, applies defaults and validates the result.
func Load(path string) (*Config, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	cfg := &Config{}
	if err := decodeFile(abs, cfg); err != nil {
		return nil, err
	}
	cfg.Path = abs
	local := filepath.Join(filepath.Dir(abs), LocalFileName)
	if _, err := os.Stat(local); err == nil {
		if err := decodeFile(local, cfg); err != nil {
			return nil, err
		}
		cfg.LocalPath = local
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", abs, err)
	}
	return cfg, nil
}

func decodeFile(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		if errors.Is(err, io.EOF) { // empty file
			return nil
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Dir returns the directory holding the config file.
func (c *Config) Dir() string { return filepath.Dir(c.Path) }

// ApplyDefaults fills in unset values.
func (c *Config) ApplyDefaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	if c.GitHub.Host == "" {
		c.GitHub.Host = "github.com"
	}
	if c.GitHub.StatusField == "" {
		c.GitHub.StatusField = "Status"
	}
	if c.Concurrency == 0 {
		c.Concurrency = 1
	}
	if c.PollInterval.Duration == 0 {
		c.PollInterval.Duration = 60 * time.Second
	}
	if c.Dispatcher.Type == "" {
		c.Dispatcher.Type = DispatcherWebhook
	}
	w := &c.Dispatcher.Webhook
	if w.URLEnv == "" {
		w.URLEnv = "T3AW_WEBHOOK_URL"
	}
	if w.SecretEnv == "" {
		w.SecretEnv = "T3AW_WEBHOOK_SECRET"
	}
	if w.SignatureHeader == "" {
		w.SignatureHeader = "X-T3AW-Signature-256"
	}
	if w.Timeout.Duration == 0 {
		w.Timeout.Duration = 15 * time.Second
	}
	cli := &c.Dispatcher.CLI
	if cli.Command == "" {
		cli.Command = "t3"
	}
	if cli.Title == "" {
		cli.Title = "#{{.issue.number}} {{.issue.title}}"
	}
	if cli.Timeout.Duration == 0 {
		cli.Timeout.Duration = 60 * time.Second
	}
	if strings.TrimSpace(c.Prompt) == "" {
		c.Prompt = DefaultPrompt
	}
	if strings.TrimSpace(c.ResumePrompt) == "" {
		c.ResumePrompt = DefaultResumePrompt
	}
}

// Validate reports configuration errors.
func (c *Config) Validate() error {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	if c.Version != 1 {
		add("version: unsupported version %d (expected 1)", c.Version)
	}
	if c.GitHub.Owner == "" {
		add("github.owner: required (organization or user that owns the project)")
	}
	if c.GitHub.Project <= 0 {
		add("github.project: required (the project number from its URL)")
	}
	if len(c.Statuses) == 0 {
		add("statuses: required (map of role -> status option name)")
	}
	for _, role := range RequiredRoles {
		if strings.TrimSpace(c.Statuses[role]) == "" {
			add("statuses.%s: required", role)
		}
	}
	seen := map[string]string{}
	for _, role := range c.RoleNames() {
		name := c.Statuses[role]
		if !roleName.MatchString(role) {
			add("statuses.%s: role names must be lower_snake_case", role)
		}
		if strings.TrimSpace(name) == "" {
			add("statuses.%s: empty status name", role)
			continue
		}
		if other, ok := seen[name]; ok && (role == RoleReady || role == RoleInProgress || other == RoleReady || other == RoleInProgress) {
			add("statuses.%s and statuses.%s: %q cannot be shared with ready or in_progress", other, role, name)
		}
		seen[name] = role
	}
	if c.Concurrency < 1 {
		add("concurrency: must be at least 1")
	}
	if c.PollInterval.Duration < 10*time.Second {
		add("poll_interval: must be at least 10s")
	}
	if c.StaleAfter.Duration < 0 {
		add("stale_after: must not be negative")
	}
	for _, r := range c.Filters.Repositories {
		if !strings.Contains(r, "/") {
			add("filters.repositories: %q must be owner/name", r)
		}
	}
	switch c.Dispatcher.Type {
	case DispatcherWebhook:
	case DispatcherCLI:
		cli := c.Dispatcher.CLI
		if (cli.Provider == "") != (cli.Model == "") {
			add("dispatcher.cli: provider and model must be set together")
		}
		if len(cli.Options) > 0 && cli.Model == "" {
			add("dispatcher.cli.options: needs provider and model")
		}
		if cli.Branch != "" && cli.Worktree == "" {
			add("dispatcher.cli.branch: needs dispatcher.cli.worktree (the base ref)")
		}
	default:
		add("dispatcher.type: must be %q or %q", DispatcherWebhook, DispatcherCLI)
	}
	if len(errs) > 0 {
		return errors.New("invalid configuration:\n  - " + strings.Join(errs, "\n  - "))
	}
	return nil
}

// RoleNames returns the configured status roles, sorted.
func (c *Config) RoleNames() []string {
	roles := make([]string, 0, len(c.Statuses))
	for r := range c.Statuses {
		roles = append(roles, r)
	}
	sort.Strings(roles)
	return roles
}

// WebhookURL resolves the webhook URL from the environment or the config.
func (c *Config) WebhookURL() (string, error) {
	w := c.Dispatcher.Webhook
	if v := strings.TrimSpace(os.Getenv(w.URLEnv)); v != "" {
		return v, nil
	}
	if w.URL != "" {
		return os.ExpandEnv(w.URL), nil
	}
	return "", fmt.Errorf("no webhook URL: set $%s or dispatcher.webhook.url (preferably in %s, the URL contains a secret token)", w.URLEnv, LocalFileName)
}

// WebhookSecret returns the optional HMAC signing secret.
func (c *Config) WebhookSecret() string {
	return os.Getenv(c.Dispatcher.Webhook.SecretEnv)
}

// CLIProject returns the T3 project argument for `t3 thread start`.
func (c *Config) CLIProject() string {
	if c.Dispatcher.CLI.Project != "" {
		p := c.Dispatcher.CLI.Project
		if !filepath.IsAbs(p) && (strings.HasPrefix(p, ".") || strings.ContainsRune(p, os.PathSeparator)) {
			return filepath.Join(c.Dir(), p)
		}
		return p
	}
	return c.Dir()
}
