// Package cli implements the t3aw command line.
package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
	"github.com/u-nik/t3-code-agentic-worker/internal/jira"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
	"github.com/u-nik/t3-code-agentic-worker/internal/worker"
)

// BuildInfo is set by main from ldflags.
type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}

type globals struct {
	configPath string
	logLevel   string
	logFormat  string
	trackers   []string
	build      BuildInfo
}

// New returns the root command.
func New(build BuildInfo) *cobra.Command {
	g := &globals{build: build}
	root := &cobra.Command{
		Use:   "t3aw",
		Short: "T3 Code Agentic Worker: start T3 Code sessions for GitHub and Jira issues",
		Long: `T3 Code Agentic Worker (t3aw) watches a GitHub Project (v2), a Jira project
or both, and starts a T3 Code session for every work item that reaches the
configured "ready" status, up to a configurable number of parallel sessions
that all trackers share.

Configuration lives in agentic-worker.yaml in your project. Run "t3aw init"
to create one.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       build.Version,
	}
	root.SetVersionTemplate(fmt.Sprintf("t3aw %s (commit %s, built %s)\n", build.Version, build.Commit, build.Date))
	root.PersistentFlags().StringVarP(&g.configPath, "config", "c", "", "path to agentic-worker.yaml (default: search from the current directory upwards)")
	root.PersistentFlags().StringVar(&g.logLevel, "log-level", "info", "log level: debug, info, warn, error")
	root.PersistentFlags().StringVar(&g.logFormat, "log-format", "text", "log format: text or json")
	root.PersistentFlags().StringSliceVar(&g.trackers, "tracker", nil, "use only these configured trackers or workflows: "+strings.Join(config.TrackerNames, ", ")+" or <tracker>/<workflow> (repeatable; default: all enabled)")

	root.AddCommand(
		newRunCmd(g),
		newValidateCmd(g),
		newStatusCmd(g),
		newInitCmd(g),
		newPromptCmd(g),
		newVersionCmd(build),
	)
	return root
}

func (g *globals) logger(w io.Writer) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(g.logLevel)); err != nil {
		return nil, fmt.Errorf("invalid --log-level %q", g.logLevel)
	}
	opts := &slog.HandlerOptions{Level: level}
	switch strings.ToLower(g.logFormat) {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	default:
		return nil, fmt.Errorf("invalid --log-format %q", g.logFormat)
	}
}

func (g *globals) loadConfig() (*config.Config, error) {
	path, err := g.findConfig()
	if err != nil {
		return nil, err
	}
	return config.Load(path)
}

// findConfig returns --config, or the agentic-worker.yaml found from the
// current directory upwards.
func (g *globals) findConfig() (string, error) {
	if g.configPath != "" {
		return g.configPath, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return config.Find(wd)
}

func (g *globals) userAgent() string { return "t3aw/" + g.build.Version }

// env bundles everything commands need after setup.
type env struct {
	cfg     *config.Config
	sources []*worker.Source
	log     *slog.Logger
}

// jiraRun replaces the acli runner in tests.
var jiraRun jira.RunFunc

// claimDelay is the worker's ClaimDelay; tests set it to 0.
var claimDelay = worker.DefaultClaimDelay

// selectTrackers returns the settings of the trackers to use: those named
// with --tracker, otherwise every enabled one.
func (g *globals) selectTrackers(cfg *config.Config) ([]config.TrackerSettings, error) {
	if len(g.trackers) == 0 {
		var out []config.TrackerSettings
		for _, t := range cfg.Trackers() {
			if t.Enabled {
				out = append(out, t)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("every tracker in %s is disabled (enabled: false); enable one or pass --tracker", cfg.Path)
		}
		return out, nil
	}
	var out []config.TrackerSettings
	for _, t := range cfg.Trackers() {
		for _, name := range g.trackers {
			if strings.EqualFold(strings.TrimSpace(name), t.Name) {
				out = append(out, t)
				break
			}
		}
	}
	for _, name := range g.trackers {
		if _, ok := cfg.Tracker(strings.ToLower(strings.TrimSpace(name))); !ok {
			return nil, fmt.Errorf("--tracker %s: not configured in %s (configured: %s)", name, cfg.Path, strings.Join(configured(cfg), ", "))
		}
	}
	// Validate allows a disabled workflow the main workflow's webhook; one
	// selected here runs.
	for i, a := range out {
		for _, b := range out[:i] {
			if a.Tracker == b.Tracker && config.SameWebhook(a, b) {
				return nil, fmt.Errorf("--tracker %s: posts to the webhook of %s; set its own url_env or url in %s first", a.Name, b.Name, cfg.Path)
			}
		}
	}
	return out, nil
}

func configured(cfg *config.Config) []string {
	var names []string
	for _, t := range cfg.Trackers() {
		names = append(names, t.Name)
	}
	return names
}

func (g *globals) setup(ctx context.Context, log *slog.Logger) (*env, error) {
	cfg, err := g.loadConfig()
	if err != nil {
		return nil, err
	}
	selected, err := g.selectTrackers(cfg)
	if err != nil {
		return nil, err
	}
	e := &env{cfg: cfg, log: log}
	var names []string
	for _, ts := range selected {
		names = append(names, ts.Name)
	}
	for _, ts := range selected {
		// ponytail: every workflow opens and polls its tracker on its own, so a
		// review workflow doubles the tracker calls; share one Items call per
		// tracker and poll if API limits bite.
		t, err := openTracker(ctx, cfg, ts, cfg.StatusNames(ts.Tracker, names...), g.userAgent())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ts.Name, err)
		}
		e.sources = append(e.sources, &worker.Source{Tracker: t, Settings: ts})
	}
	return e, nil
}

// openTracker creates the plugin of a configured tracker. others are the
// status names of the tracker's workflows that are polled too (Jira).
func openTracker(ctx context.Context, cfg *config.Config, ts config.TrackerSettings, others []string, ua string) (tracker.Tracker, error) {
	switch ts.Tracker {
	case config.TrackerGitHub:
		gh := cfg.GitHub
		return github.Open(ctx, github.Options{
			Host: gh.Host, APIURL: gh.APIURL, Owner: gh.Owner, Number: gh.Project,
			StatusField: gh.StatusField, TokenEnv: gh.TokenEnv, UserAgent: ua, Statuses: ts.Statuses,
		})
	case config.TrackerJira:
		j := cfg.Jira
		return jira.Open(ctx, jira.Options{
			Project: j.Project, JQL: j.JQL, OrderBy: j.OrderBy, Site: j.Site,
			Command: j.Command, Timeout: j.Timeout.Duration, Statuses: ts.Statuses, Others: others, Run: jiraRun,
		})
	}
	return nil, fmt.Errorf("unknown tracker %q", ts.Tracker)
}

func (g *globals) workerInfo() prompt.Worker {
	return prompt.Worker{Name: "t3aw", Version: g.build.Version}
}

func newDispatcher(cfg *config.Config, d config.Dispatcher, ua string) (dispatch.Dispatcher, error) {
	switch d.Type {
	case config.DispatcherCLI:
		c := d.CLI
		command, err := dispatch.ResolveCommand(c.Command)
		if err != nil {
			return nil, err
		}
		return dispatch.NewCLI(dispatch.CLI{
			Command:  command,
			BaseDir:  c.BaseDir,
			Project:  cfg.CLIProject(d),
			Provider: c.Provider,
			Model:    c.Model,
			Options:  c.Options,
			Worktree: c.Worktree,
			Timeout:  c.Timeout.Duration,
		}), nil
	default:
		url, err := d.WebhookURL()
		if err != nil {
			return nil, err
		}
		w := d.Webhook
		return dispatch.NewWebhook(url, d.WebhookSecret(), w.SignatureHeader, w.Headers, w.Timeout.Duration, ua)
	}
}

// statePath returns the state file. The default is one file per
// configuration; the state of a GitHub project from before t3aw supported
// several trackers is taken over.
func (g *globals) statePath(cfg *config.Config, log *slog.Logger) (string, error) {
	if cfg.StateFile != "" {
		return cfg.StateFile, nil
	}
	path, err := state.DefaultPath(cfg.Path)
	if err != nil {
		return "", err
	}
	if gh := cfg.GitHub; gh != nil {
		legacy, err := state.LegacyGitHubPath(gh.Host, gh.Owner, gh.Project)
		if err != nil {
			return "", err
		}
		copied, err := state.Migrate(legacy, path)
		if err != nil {
			return "", fmt.Errorf("taking over the state file %s: %w", legacy, err)
		}
		if copied {
			log.Info("took over the state of the GitHub project", "from", legacy, "to", path)
		}
	}
	return path, nil
}

func (g *globals) addDispatchers(e *env) error {
	for _, src := range e.sources {
		disp, err := newDispatcher(e.cfg, src.Settings.Dispatcher, g.userAgent())
		if err != nil {
			return fmt.Errorf("%s: %w", src.Name(), err)
		}
		src.Dispatcher = disp
	}
	return nil
}

// configReloader returns a worker.Reload function: before every poll it
// compares the configuration files with what was loaded and, when they
// changed, loads them again and builds new sources with their dispatchers.
// loaded is the content read before e was set up. A change that fails to
// load is retried on every poll, since the cause may be a passing tracker
// outage, but reported only once. The state file and worker id stay the
// ones from startup.
func (g *globals) configReloader(e *env, loaded string) func(context.Context) (*config.Config, []*worker.Source, error) {
	g.configPath = e.cfg.Path
	stateFile, workerID := e.cfg.StateFile, e.cfg.WorkerID
	last, failed := loaded, ""
	return func(ctx context.Context) (*config.Config, []*worker.Source, error) {
		cur := configContent(g.configPath)
		if cur == last {
			return nil, nil, nil
		}
		ne, err := g.setup(ctx, e.log)
		if err == nil {
			err = g.addDispatchers(ne)
		}
		if err != nil {
			if cur == failed {
				e.log.Debug("changed configuration still cannot be loaded", "err", err)
				return nil, nil, nil
			}
			failed = cur
			return nil, nil, err
		}
		last, failed = cur, ""
		if ne.cfg.StateFile != stateFile || ne.cfg.WorkerID != workerID {
			e.log.Warn("state_file and worker_id changes take effect after a restart", "state_file", stateFile, "worker_id", workerID)
		}
		return ne.cfg, ne.sources, nil
	}
}

// configContent returns the content of the configuration file and its local
// override; a missing file counts as empty.
func configContent(path string) string {
	main, _ := os.ReadFile(path)
	local, _ := os.ReadFile(filepath.Join(filepath.Dir(path), config.LocalFileName))
	return string(main) + "\x00" + string(local)
}

// newWorker builds a worker. With withDispatcher=false it can only read
// (status, prompt preview) and needs no webhook URL.
func (g *globals) newWorker(e *env, withDispatcher, dryRun bool) (*worker.Worker, error) {
	if withDispatcher {
		if err := g.addDispatchers(e); err != nil {
			return nil, err
		}
	}
	statePath, err := g.statePath(e.cfg, e.log)
	if err != nil {
		return nil, err
	}
	store, err := state.Open(statePath, e.cfg.Path)
	if err != nil {
		return nil, err
	}
	id := e.cfg.WorkerID
	if id == "" {
		if id, err = config.DefaultWorkerID(); err != nil {
			return nil, err
		}
	}
	w := &worker.Worker{
		Config:     e.cfg,
		Sources:    e.sources,
		State:      store,
		Log:        e.log,
		Info:       g.workerInfo(),
		DryRun:     dryRun,
		ID:         id,
		ClaimDelay: claimDelay,
	}
	if err := w.Init(); err != nil {
		return nil, err
	}
	return w, nil
}
