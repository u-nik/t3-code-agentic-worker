// Package config loads and validates the project-level agentic-worker.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

	// TrackerGitHub watches a GitHub Project (v2).
	TrackerGitHub = "github"
	// TrackerJira watches a Jira project through the Atlassian CLI (acli).
	TrackerJira = "jira"

	// DispatcherCLI starts sessions through `t3 thread start`, the only
	// dispatcher.
	DispatcherCLI = "cli"

	// Status roles the worker itself relies on.
	RoleReady      = "ready"
	RoleInProgress = "in_progress"
	RoleQuestion   = "question"
	// RoleFailed is optional. When set, the worker moves an issue there if a
	// tracked session ends without the agent changing the status.
	RoleFailed = "failed"

	// SettleClosed settles the T3 threads of a work item once it is closed
	// or no longer on the board.
	SettleClosed = "closed"
	// SettleSession settles the T3 thread after every session, unless the
	// item waits for an answer or failed.
	SettleSession = "session"
)

// RequiredRoles must be present in the statuses map.
var RequiredRoles = []string{RoleReady, RoleInProgress, RoleQuestion}

// TrackerNames lists the supported project management tools, in the order
// the worker polls them.
var TrackerNames = []string{TrackerGitHub, TrackerJira}

// DefaultTitles are the session titles of the trackers when
// dispatcher.cli.title is not set.
var DefaultTitles = map[string]string{
	TrackerGitHub: "#{{.issue.number}} {{.issue.title}}",
	TrackerJira:   "{{.issue.key}} {{.issue.title}}",
}

var roleName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// workerID keeps the pin label (t3aw:<id>) valid on GitHub (at most 50
// characters) and in Jira (no spaces).
var workerID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)

// DefaultWorkerID returns the worker id derived from the host name (see
// HostWorkerID).
func DefaultWorkerID() (string, error) {
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("worker_id: cannot use the host name (%w); set worker_id in %s", err, LocalFileName)
	}
	id := HostWorkerID(host)
	if id == "" {
		return "", fmt.Errorf("worker_id: the host name %q gives no id; set worker_id in %s", host, LocalFileName)
	}
	return id, nil
}

// HostWorkerID turns a host name into a worker id: its part before the first
// dot, lower case, with every character other than a-z, 0-9, "_" and "-"
// replaced by "-". It returns "" if nothing is left.
func HostWorkerID(host string) string {
	host, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(host)), ".")
	id := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, host)
	id = strings.Trim(id, "-_")
	if len(id) > 40 {
		id = strings.TrimRight(id[:40], "-_")
	}
	return id
}

// Config is the content of agentic-worker.yaml.
type Config struct {
	Version int `yaml:"version"`
	// GitHub and Jira are the trackers (project management tools) to take
	// work items from. At least one must be configured; both can run side by
	// side and share the concurrency.
	GitHub *GitHub `yaml:"github"`
	Jira   *Jira   `yaml:"jira"`
	// Statuses, Filters, Prompt, ResumePrompt and Dispatcher are shared by
	// all trackers; a tracker section can override each of them.
	Statuses map[string]string `yaml:"statuses"`
	Filters  Filters           `yaml:"filters"`
	// Assignee is shared by all trackers too; a tracker or workflow section
	// can override each of its values.
	Assignee Assignee `yaml:"assignee"`
	// Settle is when t3aw settles the T3 threads of a work item: SettleClosed
	// (default) or SettleSession. Shared by all trackers too.
	Settle string `yaml:"settle"`
	// Concurrency caps the sessions of all workflows together. Default: 1
	// without concurrency groups, no overall cap with them.
	Concurrency int `yaml:"concurrency"`
	// ConcurrencyGroups cap the sessions of the workflows they list
	// together. A workflow in no group has no cap but its own concurrency
	// and the overall one.
	ConcurrencyGroups ConcurrencyGroups `yaml:"concurrency_groups"`
	PollInterval      Duration          `yaml:"poll_interval"`
	StaleAfter        Duration          `yaml:"stale_after"`
	StateFile         string            `yaml:"state_file"`
	// WorkerID names this worker in the label that pins a work item to it
	// (t3aw:<id>). Default: the host name (see DefaultWorkerID).
	WorkerID     string     `yaml:"worker_id"`
	Dispatcher   Dispatcher `yaml:"dispatcher"`
	Prompt       string     `yaml:"prompt"`
	ResumePrompt string     `yaml:"resume_prompt"`

	// Path is the absolute path of the loaded agentic-worker.yaml.
	Path string `yaml:"-"`
	// LocalPath is the absolute path of the merged local override, if any.
	LocalPath string `yaml:"-"`

	trackers []TrackerSettings
}

// Overrides are the settings a tracker section can set for itself. Unset
// values fall back to the top-level settings.
type Overrides struct {
	// Enabled is false to keep a configured tracker switched off.
	Enabled *bool `yaml:"enabled"`
	// Concurrency limits the sessions of this tracker (0: only the shared
	// limit applies).
	Concurrency int `yaml:"concurrency"`
	// Statuses replaces the shared statuses for this tracker.
	Statuses map[string]string `yaml:"statuses"`
	// Filters replaces the shared filters for this tracker.
	Filters *Filters `yaml:"filters"`
	// Assignee overrides the values of the shared assignee settings it sets.
	Assignee Assignee `yaml:"assignee"`
	// Settle overrides the shared settle setting.
	Settle       string `yaml:"settle"`
	Prompt       string `yaml:"prompt"`
	ResumePrompt string `yaml:"resume_prompt"`
	// Dispatcher is merged on top of the shared dispatcher settings.
	Dispatcher Overlay `yaml:"dispatcher"`
	// Workflows are further workflows of a tracker, by name, e.g. a review
	// of the agent's pull requests. Each one takes the items in its own ready
	// status and falls back to the tracker's settings, except for prompt.
	Workflows Workflows `yaml:"workflows"`
}

// Workflows are the further workflows of a tracker. A workflow in
// agentic-worker.local.yaml is merged into the one of the same name.
type Workflows map[string]*Overrides

// UnmarshalYAML implements yaml.Unmarshaler.
func (w *Workflows) UnmarshalYAML(n *yaml.Node) error {
	if *w == nil {
		*w = Workflows{}
	}
	return decodeNamed(n, *w, "workflow")
}

// ConcurrencyGroup is a cap on the sessions of some workflows together.
type ConcurrencyGroup struct {
	Concurrency int `yaml:"concurrency"`
	// Workflows are named like in logs and --tracker: "github",
	// "github/review".
	Workflows []string `yaml:"workflows"`
}

// ConcurrencyGroups are the concurrency groups by name. A group in
// agentic-worker.local.yaml is merged into the one of the same name, e.g.
// to set its concurrency for one machine.
type ConcurrencyGroups map[string]*ConcurrencyGroup

// UnmarshalYAML implements yaml.Unmarshaler.
func (g *ConcurrencyGroups) UnmarshalYAML(n *yaml.Node) error {
	if *g == nil {
		*g = ConcurrencyGroups{}
	}
	return decodeNamed(n, *g, "concurrency group")
}

// Of returns the names of the groups that list a workflow, sorted.
func (g ConcurrencyGroups) Of(workflow string) []string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(g)) {
		if slices.Contains(g[name].Workflows, workflow) {
			names = append(names, name)
		}
	}
	return names
}

// decodeNamed decodes a map of name -> settings onto m, merging an entry
// into the one of the same name that an earlier file set.
func decodeNamed[T any](n *yaml.Node, m map[string]*T, what string) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: %ss must be a map of name -> settings", n.Line, what)
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name := n.Content[i].Value
		if seen[name] {
			return fmt.Errorf("line %d: %s %q is defined twice", n.Content[i].Line, what, name)
		}
		seen[name] = true
		v := m[name]
		if v == nil {
			v = new(T)
			m[name] = v
		}
		if err := decodeStrict(n.Content[i+1], v); err != nil {
			return err
		}
	}
	return nil
}

// GitHub selects the GitHub Project (v2) to watch.
type GitHub struct {
	Host        string `yaml:"host"`
	APIURL      string `yaml:"api_url"`
	Owner       string `yaml:"owner"`
	Project     int    `yaml:"project"`
	StatusField string `yaml:"status_field"`
	TokenEnv    string `yaml:"token_env"`
	Overrides   `yaml:",inline"`
}

// Jira selects the Jira project to watch through the Atlassian CLI.
type Jira struct {
	// Project is the project key, e.g. TEAM.
	Project string `yaml:"project"`
	// JQL narrows down the work items, e.g. "labels = agent".
	JQL string `yaml:"jql"`
	// OrderBy is the priority order (JQL ORDER BY clause without the keywords).
	OrderBy string `yaml:"order_by"`
	// Site is the Jira site; default: the site acli is logged in to.
	Site      string   `yaml:"site"`
	Command   string   `yaml:"command"`
	Timeout   Duration `yaml:"timeout"`
	Overrides `yaml:",inline"`
}

// TrackerSettings are the effective settings of one workflow of a tracker:
// its own overrides merged over the shared settings and the built-in
// defaults. A further workflow is merged over its tracker's settings.
type TrackerSettings struct {
	// Name is the tracker's name for its main workflow, e.g. "github", and
	// tracker/workflow for a further one, e.g. "github/review".
	Name     string
	Tracker  string
	Workflow string // "" for the main workflow
	// Enabled is false if the tracker or the workflow is switched off.
	Enabled     bool
	Concurrency int
	Statuses    map[string]string
	Filters     Filters
	// Assign and SkipOthers are the effective assignee settings (see
	// Assignee).
	Assign     bool
	SkipOthers bool
	// Settle is SettleClosed or SettleSession.
	Settle       string
	Prompt       string
	ResumePrompt string
	// Dispatcher has the tracker's title default applied.
	Dispatcher Dispatcher
}

// Overlay collects YAML values that are applied on top of the shared
// dispatcher settings. The values of agentic-worker.local.yaml come last.
type Overlay struct{ nodes []*yaml.Node }

// UnmarshalYAML implements yaml.Unmarshaler.
func (o *Overlay) UnmarshalYAML(n *yaml.Node) error {
	o.nodes = append(o.nodes, n)
	return nil
}

// apply decodes the collected values onto d, rejecting unknown keys.
func (o Overlay) apply(d *Dispatcher) error {
	for _, n := range o.nodes {
		if err := decodeStrict(n, d); err != nil {
			return err
		}
	}
	return nil
}

// decodeStrict decodes n onto v, rejecting unknown keys (n.Decode would
// accept them).
func decodeStrict(n *yaml.Node, v any) error {
	budget := 10000
	n, err := unalias(n, &budget)
	if err != nil {
		return err
	}
	raw, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// unalias returns a copy of n with its aliases replaced by the nodes they
// refer to, whose anchors may lie outside n. It copies at most budget nodes,
// which also ends recursive aliases.
func unalias(n *yaml.Node, budget *int) (*yaml.Node, error) {
	if *budget--; *budget < 0 {
		return nil, fmt.Errorf("line %d: too many or recursive YAML aliases", n.Line)
	}
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, k := range n.Content {
		var err error
		if c.Content[i], err = unalias(k, budget); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// Filters narrow down which issues in the ready status are picked up.
type Filters struct {
	Repositories  []string `yaml:"repositories"`
	Labels        []string `yaml:"labels"`
	ExcludeLabels []string `yaml:"exclude_labels"`
}

// Assignee sets how t3aw uses the assignees of work items. The tracker's
// user is the user of the GitHub token or the account acli is logged in
// with. An unset value falls back to the tracker's, then the shared one,
// then the default.
type Assignee struct {
	// Assign makes the tracker's user an assignee of a work item when its
	// session starts. Default: true.
	Assign *bool `yaml:"assign"`
	// SkipOthers leaves a work item alone that is assigned to other users
	// only. Default: true.
	SkipOthers *bool `yaml:"skip_others"`
}

// over applies the values a sets.
func (a Assignee) over(ts *TrackerSettings) {
	if a.Assign != nil {
		ts.Assign = *a.Assign
	}
	if a.SkipOthers != nil {
		ts.SkipOthers = *a.SkipOthers
	}
}

// UsesAssignee reports whether the workflow needs the tracker's user.
func (t TrackerSettings) UsesAssignee() bool { return t.Assign || t.SkipOthers }

// Dispatcher configures how a T3 Code session is started. Type is "" or
// "cli"; both start sessions with the t3 CLI, but only "cli" is an explicit
// choice (see TypeSet).
type Dispatcher struct {
	Type string `yaml:"type"`
	CLI  CLI    `yaml:"cli"`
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
	if gh := c.GitHub; gh != nil {
		if gh.Host == "" {
			gh.Host = "github.com"
		}
		if gh.StatusField == "" {
			gh.StatusField = "Status"
		}
	}
	if j := c.Jira; j != nil {
		j.Project = strings.ToUpper(strings.TrimSpace(j.Project))
		if j.Command == "" {
			j.Command = "acli"
		}
		if j.OrderBy == "" {
			j.OrderBy = "Rank ASC"
		}
		if j.Timeout.Duration == 0 {
			j.Timeout.Duration = 60 * time.Second
		}
	}
	if c.Concurrency == 0 && len(c.ConcurrencyGroups) == 0 {
		c.Concurrency = 1
	}
	if c.PollInterval.Duration == 0 {
		c.PollInterval.Duration = 60 * time.Second
	}
	c.Dispatcher.applyDefaults()
}

func (d *Dispatcher) applyDefaults() {
	cli := &d.CLI
	if cli.Command == "" {
		cli.Command = "t3"
	}
	if cli.Timeout.Duration == 0 {
		cli.Timeout.Duration = 60 * time.Second
	}
}

// clone returns a copy that shares no maps with d.
func (d Dispatcher) clone() Dispatcher {
	d.CLI.Options = maps.Clone(d.CLI.Options)
	return d
}

var jiraKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)

// Validate reports configuration errors and resolves the settings of every
// configured tracker (see Trackers).
func (c *Config) Validate() error {
	var errs []string
	seen := map[string]bool{}
	add := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if !seen[msg] { // shared settings are checked once per tracker
			seen[msg] = true
			errs = append(errs, msg)
		}
	}

	if c.Version != 1 {
		add("version: unsupported version %d (expected 1)", c.Version)
	}
	if c.GitHub == nil && c.Jira == nil {
		add("github or jira: required (the project to take work items from)")
	}
	if gh := c.GitHub; gh != nil {
		if gh.Owner == "" {
			add("github.owner: required (organization or user that owns the project)")
		}
		if gh.Project <= 0 {
			add("github.project: required (the project number from its URL)")
		}
	}
	if j := c.Jira; j != nil {
		if j.Project == "" {
			add("jira.project: required (the project key, e.g. TEAM)")
		} else if !jiraKey.MatchString(j.Project) {
			add("jira.project: %q is not a project key (e.g. TEAM)", j.Project)
		}
		if strings.Contains(strings.ToLower(j.JQL), "order by") {
			add("jira.jql: must not contain ORDER BY (use jira.order_by)")
		}
		if j.Timeout.Duration < 0 {
			add("jira.timeout: must not be negative")
		}
	}
	if c.Concurrency < 0 || c.Concurrency == 0 && len(c.ConcurrencyGroups) == 0 {
		add("concurrency: must be at least 1")
	}
	if c.PollInterval.Duration < 10*time.Second {
		add("poll_interval: must be at least 10s")
	}
	if c.StaleAfter.Duration < 0 {
		add("stale_after: must not be negative")
	}
	if c.WorkerID != "" && !workerID.MatchString(c.WorkerID) {
		add("worker_id: %q must be 1-40 characters a-z, 0-9, \".\", \"_\" or \"-\", starting with a letter or digit", c.WorkerID)
	}
	validateSettle("settle", c.Settle, add)

	c.trackers = nil
	for _, name := range TrackerNames {
		o := c.overrides(name)
		if o == nil {
			continue
		}
		ts, err := c.resolve(name, o)
		if err != nil {
			add("%s.dispatcher: %v", name, err)
		}
		c.validateTracker(name, o, ts, add)
		c.trackers = append(c.trackers, ts)
		for _, wf := range slices.Sorted(maps.Keys(o.Workflows)) {
			key := name + ".workflows." + wf
			wo := o.Workflows[wf]
			ws, err := wo.over(ts)
			ws.Name, ws.Workflow = name+"/"+wf, wf
			if err != nil {
				add("%s.dispatcher: %v", key, err)
			}
			if !roleName.MatchString(wf) {
				add("%s: workflow names must be lower_snake_case", key)
			}
			if len(wo.Workflows) > 0 {
				add("%s.workflows: workflows cannot be nested", key)
			}
			if strings.TrimSpace(wo.Prompt) == "" {
				add("%s.prompt: required (the built-in prompt is the main workflow's)", key)
			}
			// Its name in front of the thread title keeps the CLI from
			// continuing another workflow's thread when the item's branch
			// exists, whatever other workflows come and go. Only a main title
			// that starts with it can match, hence the loop.
			ws.Dispatcher.CLI.Title = wf + ": " + ws.Dispatcher.CLI.Title
			for ws.Dispatcher.CLI.Title == ts.Dispatcher.CLI.Title {
				ws.Dispatcher.CLI.Title = wf + ": " + ws.Dispatcher.CLI.Title
			}
			c.validateTracker(key, wo, ws, add)
			c.trackers = append(c.trackers, ws)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.ConcurrencyGroups)) {
		key := "concurrency_groups." + name
		g := c.ConcurrencyGroups[name] // never nil: see decodeNamed
		if g.Concurrency < 1 {
			add("%s.concurrency: must be at least 1", key)
		}
		if len(g.Workflows) == 0 {
			add("%s.workflows: required (the workflows that share the limit, e.g. github, github/review)", key)
		}
		for _, wf := range g.Workflows {
			if _, ok := c.Tracker(wf); !ok {
				add("%s.workflows: %q is not a configured workflow (e.g. github, github/review)", key, wf)
			}
		}
	}
	if len(errs) > 0 {
		return errors.New("invalid configuration:\n  - " + strings.Join(errs, "\n  - "))
	}
	return nil
}

// overrides returns the section of a configured tracker, or nil.
func (c *Config) overrides(name string) *Overrides {
	switch name {
	case TrackerGitHub:
		if c.GitHub != nil {
			return &c.GitHub.Overrides
		}
	case TrackerJira:
		if c.Jira != nil {
			return &c.Jira.Overrides
		}
	}
	return nil
}

// resolve merges a tracker's overrides over the shared settings.
func (c *Config) resolve(name string, o *Overrides) (TrackerSettings, error) {
	shared := TrackerSettings{
		Name:         name,
		Tracker:      name,
		Enabled:      true,
		Statuses:     c.Statuses,
		Filters:      c.Filters,
		Assign:       true,
		SkipOthers:   true,
		Settle:       firstNonBlank(c.Settle, SettleClosed),
		Prompt:       firstNonBlank(c.Prompt, DefaultPrompts[name]),
		ResumePrompt: firstNonBlank(c.ResumePrompt, DefaultResumePrompts[name]),
		Dispatcher:   c.Dispatcher,
	}
	c.Assignee.over(&shared)
	if name != TrackerGitHub {
		// Repositories are GitHub's; other trackers keep the label filters.
		shared.Filters.Repositories = nil
	}
	ts, err := o.over(shared)
	if ts.Dispatcher.CLI.Title == "" {
		ts.Dispatcher.CLI.Title = DefaultTitles[name]
	}
	return ts, err
}

// over merges the overrides over base: the shared settings for a tracker,
// the tracker's settings for a further workflow.
func (o *Overrides) over(base TrackerSettings) (TrackerSettings, error) {
	ts := base
	ts.Enabled = base.Enabled && (o.Enabled == nil || *o.Enabled)
	if o.Concurrency != 0 {
		ts.Concurrency = o.Concurrency
	}
	if len(o.Statuses) > 0 {
		ts.Statuses = o.Statuses
	}
	if o.Filters != nil {
		ts.Filters = *o.Filters
	}
	o.Assignee.over(&ts)
	ts.Settle = firstNonBlank(o.Settle, base.Settle)
	ts.Prompt = firstNonBlank(o.Prompt, base.Prompt)
	ts.ResumePrompt = firstNonBlank(o.ResumePrompt, base.ResumePrompt)
	ts.Dispatcher = base.Dispatcher.clone()
	err := o.Dispatcher.apply(&ts.Dispatcher)
	return ts, err
}

// validateTracker checks the settings of a tracker or workflow; key is its
// section, e.g. "jira" or "github.workflows.review".
func (c *Config) validateTracker(key string, o *Overrides, ts TrackerSettings, add func(string, ...any)) {
	// Name the key the user has to fix: the tracker's own or the shared one.
	statusKey := "statuses"
	if len(o.Statuses) > 0 {
		statusKey = key + ".statuses"
	}
	if len(ts.Statuses) == 0 {
		add("statuses: required (map of role -> status name), shared or as %s.statuses", key)
	}
	for _, role := range RequiredRoles {
		if len(ts.Statuses) > 0 && strings.TrimSpace(ts.Statuses[role]) == "" {
			add("%s.%s: required", statusKey, role)
		}
	}
	seenName := map[string]string{}
	for _, role := range sortedKeys(ts.Statuses) {
		status := ts.Statuses[role]
		if !roleName.MatchString(role) {
			add("%s.%s: role names must be lower_snake_case", statusKey, role)
		}
		if strings.TrimSpace(status) == "" {
			add("%s.%s: empty status name", statusKey, role)
			continue
		}
		norm := status
		if ts.Tracker == TrackerJira {
			norm = strings.ToLower(status) // Jira status names are case-insensitive
		}
		if other, ok := seenName[norm]; ok && (role == RoleReady || role == RoleInProgress || other == RoleReady || other == RoleInProgress) {
			add("%s.%s and %s.%s: %q cannot be shared with ready or in_progress", statusKey, other, statusKey, role, status)
		}
		seenName[norm] = role
	}
	if o.Concurrency < 0 {
		add("%s.concurrency: must not be negative", key)
	}
	validateSettle(key+".settle", o.Settle, add)
	filterKey := "filters"
	if o.Filters != nil {
		filterKey = key + ".filters"
	}
	for _, r := range ts.Filters.Repositories {
		if ts.Tracker != TrackerGitHub {
			add("%s.repositories: not supported for %s", filterKey, ts.Tracker)
			break
		}
		if !strings.Contains(r, "/") {
			add("%s.repositories: %q must be owner/name", filterKey, r)
		}
	}
	dispKey := "dispatcher"
	if len(o.Dispatcher.nodes) > 0 {
		dispKey = key + ".dispatcher"
	}
	ts.Dispatcher.validate(dispKey, add)
}

func validateSettle(key, v string, add func(string, ...any)) {
	if v != "" && v != SettleClosed && v != SettleSession {
		add("%s: must be %q or %q", key, SettleClosed, SettleSession)
	}
}

func (d *Dispatcher) validate(key string, add func(string, ...any)) {
	switch d.Type {
	case "", DispatcherCLI:
	case "webhook":
		add("%s.type: the webhook dispatcher was removed; use %q (or remove type)", key, DispatcherCLI)
	default:
		add("%s.type: must be %q", key, DispatcherCLI)
	}
	cli := d.CLI
	if (cli.Provider == "") != (cli.Model == "") {
		add("%s.cli: provider and model must be set together", key)
	}
	if len(cli.Options) > 0 && cli.Model == "" {
		add("%s.cli.options: needs provider and model", key)
	}
	if cli.Branch != "" && cli.Worktree == "" {
		add("%s.cli.branch: needs %s.cli.worktree (the base ref)", key, key)
	}
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Trackers returns the effective settings of every workflow of every
// configured tracker, in poll order: a tracker's main workflow, then its
// further workflows by name. It is filled by Validate (and Load).
func (c *Config) Trackers() []TrackerSettings { return c.trackers }

// StatusNames returns the status names of the enabled workflows of a
// tracker and of the selected ones (by name), enabled or not.
func (c *Config) StatusNames(tracker string, selected ...string) []string {
	var names []string
	for _, t := range c.trackers {
		if t.Tracker == tracker && (t.Enabled || slices.Contains(selected, t.Name)) {
			for _, role := range t.RoleNames() {
				if !slices.Contains(names, t.Statuses[role]) {
					names = append(names, t.Statuses[role])
				}
			}
		}
	}
	return names
}

// Tracker returns the effective settings of a configured tracker's main
// workflow ("github") or of a further workflow ("github/review").
func (c *Config) Tracker(name string) (TrackerSettings, bool) {
	for _, t := range c.trackers {
		if t.Name == name {
			return t, true
		}
	}
	return TrackerSettings{}, false
}

// RoleNames returns the configured status roles, sorted.
func (t TrackerSettings) RoleNames() []string { return sortedKeys(t.Statuses) }

// TypeSet reports whether the configuration chose the dispatcher explicitly.
func (d Dispatcher) TypeSet() bool { return d.Type != "" }

// CLIProject returns the T3 project argument for `t3 thread start`.
func (c *Config) CLIProject(d Dispatcher) string {
	if d.CLI.Project != "" {
		p := d.CLI.Project
		if !filepath.IsAbs(p) && (strings.HasPrefix(p, ".") || strings.ContainsRune(p, os.PathSeparator)) {
			return filepath.Join(c.Dir(), p)
		}
		return p
	}
	return c.Dir()
}
