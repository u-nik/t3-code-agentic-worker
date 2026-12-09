package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/worker"
)

func newRunCmd(g *globals) *cobra.Command {
	var once, dryRun bool
	cmd := &cobra.Command{
		Use:     "run",
		Aliases: []string{"watch"},
		Short:   "Watch the project and start sessions for ready issues",
		Long: `Watch the GitHub project and start a T3 Code session for each issue in the
"ready" status, keeping at most "concurrency" sessions running.

For every issue it starts, t3aw first sets the status to "in_progress" and then
calls the dispatcher. A slot is freed when the issue leaves "in_progress"
(e.g. the agent moved it to "question" or "review"), when the issue is closed,
or (cli dispatcher) when the T3 Code thread has ended.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log, err := g.logger(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			e, err := g.setup(ctx, log)
			if err != nil {
				return err
			}
			w, err := g.newWorker(e, true, dryRun)
			if err != nil {
				return err
			}
			if once {
				res, err := w.Tick(ctx)
				if err != nil {
					return err
				}
				log.Info("poll finished", "running", res.Running, "ready", res.Ready,
					"started", len(res.Started), "released", len(res.Released), "failed", len(res.Failed))
				if len(res.Failed) > 0 {
					return fmt.Errorf("%d session(s) could not be started", len(res.Failed))
				}
				return nil
			}
			return w.Run(ctx)
		},
	}
	cmd.Flags().BoolVar(&once, "once", false, "run a single poll cycle and exit")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "log which issues would be started without changing anything")
	return cmd
}

func newValidateCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Check the configuration against GitHub and the dispatcher settings",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			log, err := g.logger(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			e, err := g.setup(cmd.Context(), log)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "config:      %s\n", e.cfg.Path)
			if e.cfg.LocalPath != "" {
				fmt.Fprintf(out, "local:       %s\n", e.cfg.LocalPath)
			}
			fmt.Fprintf(out, "project:     %s (%s)\n", e.project.Title, e.project.URL)
			if e.project.Closed {
				fmt.Fprintln(out, "warning:     the project is closed")
			}
			st, err := worker.Statuses(e.cfg, e.project)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "field:       %s (options: %s)\n", e.project.StatusField.Name, strings.Join(st.All, ", "))
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "statuses:")
			for _, role := range e.cfg.RoleNames() {
				fmt.Fprintf(tw, "  %s\t%s\n", role, st.Names[role])
			}
			_ = tw.Flush()
			if _, ok := st.Names[config.RoleFailed]; !ok {
				fmt.Fprintln(out, "note:        no \"failed\" status configured; ended sessions are only released")
			}
			sample := prompt.Sample(e.project, st, g.workerInfo())
			if _, err := prompt.Render("prompt", e.cfg.Prompt, sample); err != nil {
				return err
			}
			if _, err := prompt.Render("resume_prompt", e.cfg.ResumePrompt, sample); err != nil {
				return err
			}
			fmt.Fprintln(out, "prompt:      ok")
			disp, err := newDispatcher(e.cfg, g.userAgent())
			if err != nil {
				return err
			}
			switch d := disp.(type) {
			case *dispatch.Webhook:
				signed := "unsigned"
				if d.Secret != "" {
					signed = "signed via " + d.SignatureHeader
				}
				fmt.Fprintf(out, "dispatcher:  webhook %s (%s)\n", dispatch.Redact(d.URL), signed)
			case *dispatch.CLI:
				fmt.Fprintf(out, "dispatcher:  cli %s thread start … %s\n", d.Command, d.Project)
				if d.Model == "" {
					fmt.Fprintln(out, "note:        no dispatcher.cli.provider/model set: the T3 project needs a default model, otherwise starting a session fails")
				}
				if d.Worktree == "" {
					fmt.Fprintln(out, "note:        no dispatcher.cli.worktree set: sessions run directly in the project folder")
				}
			}
			fmt.Fprintf(out, "concurrency: %d, poll interval %s\n", e.cfg.Concurrency, e.cfg.PollInterval.String())
			fmt.Fprintln(out, "OK")
			return nil
		},
	}
}

func newStatusCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show running sessions and the queue of ready issues",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			log, err := g.logger(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			e, err := g.setup(cmd.Context(), log)
			if err != nil {
				return err
			}
			w, err := g.newWorker(e, false, false)
			if err != nil {
				return err
			}
			items, err := e.client.Items(cmd.Context(), e.project)
			if err != nil {
				return err
			}
			byID := map[string]github.Item{}
			counts := map[string]int{}
			for _, it := range items {
				byID[it.ID] = it
				if it.Issue != nil && !it.Archived {
					counts[it.Status]++
				}
			}
			fmt.Fprintf(out, "Project %s (%s)\n\n", e.project.Title, e.project.URL)
			for _, name := range e.project.StatusField.OptionNames() {
				fmt.Fprintf(out, "  %-20s %d\n", name, counts[name])
			}
			claims := w.State.Claims()
			fmt.Fprintf(out, "\nSessions started by t3aw: %d of %d\n", len(claims), e.cfg.Concurrency)
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			for _, c := range claims {
				status := "(not on board)"
				if it, ok := byID[c.ItemID]; ok {
					status = it.Status
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\tsince %s\n", c.IssueRef, status, c.SessionID, c.ClaimedAt.Local().Format("2006-01-02 15:04"))
			}
			_ = tw.Flush()
			ready := w.Candidates(items)
			fmt.Fprintf(out, "\nReady queue: %d\n", len(ready))
			for i, it := range ready {
				if i == 10 {
					fmt.Fprintf(out, "  … and %d more\n", len(ready)-10)
					break
				}
				fmt.Fprintf(out, "  %s  %s\n", it.Issue.Ref(), it.Issue.Title)
			}
			fmt.Fprintf(out, "\nState file: %s\n", w.State.Path())
			return nil
		},
	}
}

func newInitCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create an example agentic-worker.yaml",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			path := filepath.Join(dir, config.FileName)
			if _, err := os.Stat(path); err == nil && !force {
				return fmt.Errorf("%s already exists (use --force to overwrite)", path)
			}
			if err := os.WriteFile(path, []byte(config.Example()), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created %s\n\nNext steps:\n", path)
			fmt.Fprintln(cmd.OutOrStdout(), "  1. Set github.owner, github.project and the status names.")
			fmt.Fprintf(cmd.OutOrStdout(), "  2. Add %s to .gitignore and put machine-specific settings there.\n", config.LocalFileName)
			fmt.Fprintln(cmd.OutOrStdout(), "  3. Run `t3aw validate`, then `t3aw run`.")
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing file")
	return cmd
}

func newPromptCmd(g *globals) *cobra.Command {
	var issue int
	var repo string
	var t3Task, resume bool
	cmd := &cobra.Command{
		Use:   "prompt",
		Short: "Render the prompt for an issue, or the prompt for a T3 Code webhook task",
		Long: `Render the configured prompt.

  t3aw prompt --issue 12          the prompt a session for issue #12 would get
  t3aw prompt --issue 12 --resume the message its earlier session would get when
                                  #12 comes back to ready (cli dispatcher)
  t3aw prompt --t3-task           a prompt to paste into a T3 Code scheduled task
                                  with a webhook trigger

T3 Code marks every value inserted from a webhook request as untrusted data.
That is why the webhook dispatcher does not rely on {{body.prompt}}: with
--t3-task the instructions are rendered into the task prompt itself and only
issue fields become placeholders such as {{body.issue.number}}. Re-run it
whenever you change the prompt.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (issue == 0) == !t3Task {
				return errors.New("pass either --issue <number> or --t3-task")
			}
			if resume && issue == 0 {
				return errors.New("--resume needs --issue <number>")
			}
			log, err := g.logger(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			e, err := g.setup(cmd.Context(), log)
			if err != nil {
				return err
			}
			st, err := worker.Statuses(e.cfg, e.project)
			if err != nil {
				return err
			}
			if t3Task {
				text, err := prompt.Render("prompt", e.cfg.Prompt, prompt.Placeholders(e.project, st, g.workerInfo()))
				if err != nil {
					return err
				}
				_, err = io.WriteString(cmd.OutOrStdout(), text)
				return err
			}
			return renderIssuePrompt(cmd.Context(), cmd.OutOrStdout(), g, e, issue, repo, resume)
		},
	}
	cmd.Flags().IntVar(&issue, "issue", 0, "issue number on the project board")
	cmd.Flags().StringVar(&repo, "repo", "", "owner/name, when several repositories on the board have that issue number")
	cmd.Flags().BoolVar(&t3Task, "t3-task", false, "render the prompt for a T3 Code webhook task")
	cmd.Flags().BoolVar(&resume, "resume", false, "render the resume prompt instead (with --issue)")
	return cmd
}

func renderIssuePrompt(ctx context.Context, out io.Writer, g *globals, e *env, number int, repo string, resume bool) error {
	w, err := g.newWorker(e, false, false)
	if err != nil {
		return err
	}
	items, err := e.client.Items(ctx, e.project)
	if err != nil {
		return err
	}
	var matches []github.Item
	for _, it := range items {
		if it.Issue != nil && it.Issue.Number == number && (repo == "" || strings.EqualFold(it.Issue.Repository, repo)) {
			matches = append(matches, it)
		}
	}
	switch len(matches) {
	case 0:
		return fmt.Errorf("issue #%d is not on the project board", number)
	case 1:
	default:
		refs := make([]string, len(matches))
		for i, m := range matches {
			refs[i] = m.Issue.Ref()
		}
		return fmt.Errorf("issue #%d is ambiguous, pass --repo: %s", number, strings.Join(refs, ", "))
	}
	req, err := w.Request(ctx, matches[0])
	if err != nil {
		return err
	}
	text := req.Prompt
	if resume {
		text = req.ResumePrompt
	}
	_, err = io.WriteString(out, text)
	return err
}

func newVersionCmd(b BuildInfo) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "t3aw %s (commit %s, built %s)\n", b.Version, b.Commit, b.Date)
		},
	}
}
