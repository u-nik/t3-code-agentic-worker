// Package cli implements the t3aw command line.
package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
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
	build      BuildInfo
}

// New returns the root command.
func New(build BuildInfo) *cobra.Command {
	g := &globals{build: build}
	root := &cobra.Command{
		Use:   "t3aw",
		Short: "T3 Code Agentic Worker: start T3 Code sessions for GitHub project issues",
		Long: `T3 Code Agentic Worker (t3aw) watches a GitHub Project (v2) and starts a
T3 Code session for every issue that reaches the configured "ready" status,
up to a configurable number of parallel sessions.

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

	root.AddCommand(
		newRunCmd(g),
		newValidateCmd(g),
		newStatusCmd(g),
		newInitCmd(),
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
	path := g.configPath
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		if path, err = config.Find(wd); err != nil {
			return nil, err
		}
	}
	return config.Load(path)
}

func (g *globals) userAgent() string { return "t3aw/" + g.build.Version }

// env bundles everything commands need after setup.
type env struct {
	cfg     *config.Config
	client  *github.Client
	project *github.Project
	log     *slog.Logger
}

func (g *globals) setup(ctx context.Context, log *slog.Logger) (*env, error) {
	cfg, err := g.loadConfig()
	if err != nil {
		return nil, err
	}
	token, err := github.ResolveToken(ctx, cfg.GitHub.Host, cfg.GitHub.TokenEnv)
	if err != nil {
		return nil, err
	}
	client := github.NewClient(github.GraphQLEndpoint(cfg.GitHub.Host, cfg.GitHub.APIURL), token, g.userAgent())
	project, err := client.Project(ctx, cfg.GitHub.Host, cfg.GitHub.Owner, cfg.GitHub.Project, cfg.GitHub.StatusField)
	if err != nil {
		return nil, err
	}
	return &env{cfg: cfg, client: client, project: project, log: log}, nil
}

func (g *globals) workerInfo() prompt.Worker {
	return prompt.Worker{Name: "t3aw", Version: g.build.Version}
}

func newDispatcher(cfg *config.Config, ua string) (dispatch.Dispatcher, error) {
	switch cfg.Dispatcher.Type {
	case config.DispatcherCLI:
		c := cfg.Dispatcher.CLI
		command, err := dispatch.ResolveCommand(c.Command)
		if err != nil {
			return nil, err
		}
		return dispatch.NewCLI(dispatch.CLI{
			Command:  command,
			BaseDir:  c.BaseDir,
			Project:  cfg.CLIProject(),
			Provider: c.Provider,
			Model:    c.Model,
			Options:  c.Options,
			Worktree: c.Worktree,
			Timeout:  c.Timeout.Duration,
		}), nil
	default:
		url, err := cfg.WebhookURL()
		if err != nil {
			return nil, err
		}
		w := cfg.Dispatcher.Webhook
		return dispatch.NewWebhook(url, cfg.WebhookSecret(), w.SignatureHeader, w.Headers, w.Timeout.Duration, ua)
	}
}

// newWorker builds a worker. With withDispatcher=false it can only read
// (status, prompt preview) and needs no webhook URL.
func (g *globals) newWorker(e *env, withDispatcher, dryRun bool) (*worker.Worker, error) {
	var disp dispatch.Dispatcher
	if withDispatcher {
		var err error
		if disp, err = newDispatcher(e.cfg, g.userAgent()); err != nil {
			return nil, err
		}
	}
	statePath := e.cfg.StateFile
	if statePath == "" {
		var err error
		if statePath, err = state.DefaultPath(e.cfg.GitHub.Host, e.cfg.GitHub.Owner, e.cfg.GitHub.Project); err != nil {
			return nil, err
		}
	}
	store, err := state.Open(statePath, e.project.URL)
	if err != nil {
		return nil, err
	}
	w := &worker.Worker{
		Config:     e.cfg,
		Project:    e.project,
		Board:      e.client,
		Dispatcher: disp,
		State:      store,
		Log:        e.log,
		Info:       g.workerInfo(),
		DryRun:     dryRun,
	}
	if err := w.Init(); err != nil {
		return nil, err
	}
	return w, nil
}
