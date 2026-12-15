package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
	"github.com/u-nik/t3-code-agentic-worker/internal/worker"
)

func newRunCmd(g *globals) *cobra.Command {
	var once, dryRun bool
	cmd := &cobra.Command{
		Use:     "run",
		Aliases: []string{"watch"},
		Short:   "Watch the trackers and start sessions for ready work items",
		Long: `Watch the configured trackers (GitHub, Jira) and start a T3 Code session for
each work item in the "ready" status, keeping at most "concurrency" sessions
running. With several trackers the slots are shared and the trackers take
turns; --tracker limits the run to some of them. A work item that is blocked
by one that is not done yet (GitHub: "Blocked by", Jira: "is blocked by")
waits until its blockers are done.

For every work item it starts, t3aw first sets the status to "in_progress" and
then calls the dispatcher. A slot is freed when the item leaves "in_progress"
(e.g. the agent moved it to "question" or "review"), when it is closed or done,
or (cli dispatcher) when the T3 Code thread has ended. With the cli dispatcher,
an item that left "in_progress" keeps its slot while its thread still works,
for example on the checks and AI reviews of its pull request.

Changes to agentic-worker.yaml and agentic-worker.local.yaml are taken over
before the next poll; an invalid change is logged and the previous
configuration stays in use.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			log, err := g.logger(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			path, err := g.findConfig()
			if err != nil {
				return err
			}
			g.configPath = path
			loaded := configContent(path)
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
			w.Reload = g.configReloader(e, loaded)
			return w.Run(ctx)
		},
	}
	cmd.Flags().BoolVar(&once, "once", false, "run a single poll cycle and exit")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "log which work items would be started without changing anything")
	return cmd
}

func newValidateCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Check the configuration against the trackers and the dispatcher settings",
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
			w, err := g.newWorker(e, false, false)
			if err != nil {
				return err
			}
			for _, src := range w.Sources {
				if err := validateSource(out, g, e, src); err != nil {
					return err
				}
			}
			fmt.Fprintf(out, "\nconcurrency: %d (shared by %s), poll interval %s\n", e.cfg.Concurrency, sourceNames(w.Sources), e.cfg.PollInterval.String())
			fmt.Fprintf(out, "worker id:   %s (pins work items with the label %s%s)\n", w.ID, worker.PinPrefix, w.ID)
			fmt.Fprintln(out, "OK")
			return nil
		},
	}
}

func validateSource(out io.Writer, g *globals, e *env, src *worker.Source) error {
	p := src.Tracker.Project()
	st := src.Tracker.Statuses()
	fmt.Fprintf(out, "\n[%s]\n", src.Name())
	fmt.Fprintf(out, "project:     %s (%s)\n", p.Title, p.URL)
	if p.Closed {
		fmt.Fprintln(out, "warning:     the project is closed")
	}
	for _, line := range p.Info {
		k, v, _ := strings.Cut(line, ": ")
		fmt.Fprintf(out, "%-12s %s\n", k+":", v)
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "statuses:")
	for _, role := range src.Settings.RoleNames() {
		fmt.Fprintf(tw, "  %s\t%s\n", role, st.Names[role])
	}
	_ = tw.Flush()
	if _, ok := st.Names[config.RoleFailed]; !ok {
		fmt.Fprintln(out, "note:        no \"failed\" status configured; ended sessions are only released")
	}
	if src.Settings.Concurrency > 0 {
		fmt.Fprintf(out, "sessions:    at most %d\n", src.Settings.Concurrency)
	}
	fmt.Fprintln(out, "prompt:      ok")
	disp, err := newDispatcher(e.cfg, src.Settings.Dispatcher, g.userAgent())
	if err != nil {
		return fmt.Errorf("%s: %w", src.Name(), err)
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
	return nil
}

func sourceNames(sources []*worker.Source) string {
	names := make([]string, len(sources))
	for i, s := range sources {
		names[i] = s.Name()
	}
	return strings.Join(names, ", ")
}

func newStatusCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show running sessions and the queue of ready work items",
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
			var ready [][]tracker.Item
			var pinned []string             // ready items waiting for another worker
			var blocked []string            // ready items waiting for their blockers
			statusOf := map[string]string{} // item id -> status
			counted := map[string]bool{}    // trackers whose status counts are shown
			listed := map[string]bool{}     // ready items listed; workflows can share a ready status
			for _, src := range w.Sources {
				items, err := src.Tracker.Items(cmd.Context())
				if err != nil {
					return fmt.Errorf("%s: %w", src.Name(), err)
				}
				counts := map[string]int{}
				for _, it := range items {
					statusOf[it.ID] = it.Status
					if !it.Removed {
						counts[it.Status]++
					}
				}
				p := src.Tracker.Project()
				fmt.Fprintf(out, "[%s] %s (%s)\n", src.Name(), p.Title, p.URL)
				if !counted[src.Tracker.Name()] { // the workflows of a tracker share its board
					counted[src.Tracker.Name()] = true
					for _, name := range src.Tracker.Statuses().All {
						fmt.Fprintf(out, "  %-20s %d\n", name, counts[name])
					}
				} else {
					fmt.Fprintf(out, "  ready: %s\n", src.Tracker.Statuses().Names[config.RoleReady])
				}
				if src.Settings.Concurrency > 0 {
					fmt.Fprintf(out, "  sessions: %d of at most %d\n", len(w.Claims(src)), src.Settings.Concurrency)
				}
				fmt.Fprintln(out)
				var startable []tracker.Item
				for _, it := range w.Candidates(src, items) {
					if listed[it.ID] {
						continue
					}
					listed[it.ID] = true
					refs, err := src.Tracker.BlockedBy(cmd.Context(), it)
					if err != nil {
						return fmt.Errorf("%s: checking whether %s is blocked: %w", src.Name(), it.Ref, err)
					}
					if len(refs) > 0 {
						blocked = append(blocked, fmt.Sprintf("  %s  %s  (blocked by %s)", it.Ref, it.Title, strings.Join(refs, ", ")))
						continue
					}
					startable = append(startable, it)
				}
				ready = append(ready, startable)
				readyName := src.Tracker.Statuses().Names[config.RoleReady]
				for _, it := range items {
					if other := w.PinnedTo(it); other != "" && it.Open() && it.Status == readyName && !listed[it.ID] {
						listed[it.ID] = true
						pinned = append(pinned, fmt.Sprintf("  %s  %s  (waits for worker %s)", it.Ref, it.Title, other))
					}
				}
			}
			fmt.Fprintf(out, "Sessions started by t3aw: %d of %d\n", w.Running(), e.cfg.Concurrency)
			tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
			for _, c := range w.State.Claims() {
				status, ok := statusOf[c.ItemID]
				if _, watched := w.Source(c.TrackerName()); !watched {
					// It blocks the item until its workflow runs again.
					status = fmt.Sprintf("(%s is not watched)", c.TrackerName())
				} else if !ok {
					status = "(not on board)"
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\tsince %s\n", c.IssueRef, status, c.SessionID, c.ClaimedAt.Local().Format("2006-01-02 15:04"))
			}
			_ = tw.Flush()
			queue := interleave(ready)
			fmt.Fprintf(out, "\nReady queue: %d\n", len(queue))
			for i, it := range queue {
				if i == 10 {
					fmt.Fprintf(out, "  … and %d more\n", len(queue)-10)
					break
				}
				fmt.Fprintf(out, "  %s  %s\n", it.Ref, it.Title)
			}
			if len(pinned) > 0 {
				fmt.Fprintf(out, "\nPinned to other workers: %d\n%s\n", len(pinned), strings.Join(pinned, "\n"))
			}
			if len(blocked) > 0 {
				fmt.Fprintf(out, "\nBlocked by unfinished work items: %d\n%s\n", len(blocked), strings.Join(blocked, "\n"))
			}
			fmt.Fprintf(out, "\nWorker id: %s\nState file: %s\n", w.ID, w.State.Path())
			return nil
		},
	}
}

// interleave merges the ready queues of several trackers in the order the
// worker takes turns between them.
func interleave(lists [][]tracker.Item) []tracker.Item {
	var out []tracker.Item
	for i := 0; ; i++ {
		added := false
		for _, l := range lists {
			if i < len(l) {
				out = append(out, l[i])
				added = true
			}
		}
		if !added {
			return out
		}
	}
}

func newInitCmd(g *globals) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create an example agentic-worker.yaml",
		Long: `Create an example agentic-worker.yaml with the built-in prompts.

  t3aw init                                  for a GitHub project
  t3aw init --tracker jira                   for a Jira project
  t3aw init --tracker github --tracker jira  for both`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			trackers := []string{config.TrackerGitHub}
			if len(g.trackers) > 0 {
				trackers = nil
				for _, t := range g.trackers {
					name := strings.ToLower(strings.TrimSpace(t))
					if !slices.Contains(config.TrackerNames, name) {
						return fmt.Errorf("--tracker %s: unknown tracker (supported: %s)", t, strings.Join(config.TrackerNames, ", "))
					}
					trackers = append(trackers, name)
				}
			}
			path := filepath.Join(dir, config.FileName)
			if _, err := os.Stat(path); err == nil && !force {
				return fmt.Errorf("%s already exists (use --force to overwrite)", path)
			}
			if err := os.WriteFile(path, []byte(config.Example(trackers...)), 0o644); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Created %s\n\nNext steps:\n", path)
			step := 1
			if slices.Contains(trackers, config.TrackerGitHub) {
				fmt.Fprintf(out, "  %d. Set github.owner, github.project and the status names.\n", step)
				step++
			}
			if slices.Contains(trackers, config.TrackerJira) {
				fmt.Fprintf(out, "  %d. Set jira.project and the status names; log in with `acli jira auth login`.\n", step)
				step++
			}
			fmt.Fprintf(out, "  %d. Add %s to .gitignore and put machine-specific settings there.\n", step, config.LocalFileName)
			fmt.Fprintf(out, "  %d. Run `t3aw validate`, then `t3aw run`.\n", step+1)
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing file")
	return cmd
}

func newPromptCmd(g *globals) *cobra.Command {
	var issue string
	var repo string
	var t3Task, resume bool
	cmd := &cobra.Command{
		Use:   "prompt",
		Short: "Render the prompt for a work item, or the prompt for a T3 Code webhook task",
		Long: `Render the configured prompt.

  t3aw prompt --issue 12          the prompt a session for issue #12 would get
  t3aw prompt --issue TEAM-12     the same for the Jira work item TEAM-12
  t3aw prompt --issue 12 --resume the message its earlier session would get when
                                  #12 comes back to ready (cli dispatcher)
  t3aw prompt --t3-task           a prompt to paste into a T3 Code scheduled task
                                  with a webhook trigger (with several trackers or
                                  workflows, pick one with --tracker github,
                                  --tracker github/review, …: each needs its own task)

The prompt of a further workflow: --tracker <tracker>/<workflow>.

T3 Code marks every value inserted from a webhook request as untrusted data.
That is why the webhook dispatcher does not rely on {{body.prompt}}: with
--t3-task the instructions are rendered into the task prompt itself and only
issue fields become placeholders such as {{body.issue.number}}. Re-run it
whenever you change the prompt.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if (issue == "") == !t3Task {
				return errors.New("pass either --issue <number|KEY-123> or --t3-task")
			}
			if resume && issue == "" {
				return errors.New("--resume needs --issue")
			}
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
			if t3Task {
				if len(w.Sources) > 1 {
					return fmt.Errorf("several trackers or workflows are configured (%s); each needs its own T3 Code task: pass --tracker with one of them", sourceNames(w.Sources))
				}
				src := w.Sources[0]
				text, err := prompt.Render("prompt", src.Settings.Prompt, w.Placeholders(src))
				if err != nil {
					return err
				}
				_, err = io.WriteString(cmd.OutOrStdout(), text)
				return err
			}
			return renderIssuePrompt(cmd.Context(), cmd.OutOrStdout(), w, issue, repo, resume)
		},
	}
	cmd.Flags().StringVar(&issue, "issue", "", "issue number (GitHub, or the number in a Jira key) or a Jira key such as TEAM-12")
	cmd.Flags().StringVar(&repo, "repo", "", "owner/name, when several repositories on the GitHub board have that issue number")
	cmd.Flags().BoolVar(&t3Task, "t3-task", false, "render the prompt for a T3 Code webhook task")
	cmd.Flags().BoolVar(&resume, "resume", false, "render the resume prompt instead (with --issue)")
	return cmd
}

type match struct {
	src *worker.Source
	it  tracker.Item
}

func renderIssuePrompt(ctx context.Context, out io.Writer, w *worker.Worker, query, repo string, resume bool) error {
	query = strings.TrimSpace(query)
	number, numErr := strconv.Atoi(strings.TrimPrefix(query, "#"))
	var matches []match
	for _, src := range w.Sources {
		items, err := src.Tracker.Items(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", src.Name(), err)
		}
		for _, it := range items {
			ok := strings.EqualFold(it.Ref, query) || (numErr == nil && it.Number == number)
			// The first workflow of a tracker wins; --tracker picks another one.
			ok = ok && !slices.ContainsFunc(matches, func(m match) bool { return m.it.ID == it.ID })
			if ok && (repo == "" || strings.EqualFold(it.Repository, repo)) {
				matches = append(matches, match{src, it})
			}
		}
	}
	switch len(matches) {
	case 0:
		return fmt.Errorf("%s is not on the board (or not in a watched status)", query)
	case 1:
	default:
		refs := make([]string, len(matches))
		for i, m := range matches {
			refs[i] = m.it.Ref
		}
		return fmt.Errorf("%s is ambiguous, pass --repo, --tracker or the full key: %s", query, strings.Join(refs, ", "))
	}
	req, err := w.Request(ctx, matches[0].src, matches[0].it)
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
