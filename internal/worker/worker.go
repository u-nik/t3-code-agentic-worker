// Package worker watches a GitHub project and starts T3 Code sessions for
// issues in the ready status, up to the configured concurrency.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/github"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
)

// Board is the subset of the GitHub client the worker needs.
type Board interface {
	Items(ctx context.Context, p *github.Project) ([]github.Item, error)
	IssueBody(ctx context.Context, issueNodeID string) (string, error)
	SetStatus(ctx context.Context, p *github.Project, itemID, optionID string) error
}

// Worker runs the poll loop.
type Worker struct {
	Config     *config.Config
	Project    *github.Project
	Board      Board
	Dispatcher dispatch.Dispatcher
	State      *state.Store
	Log        *slog.Logger
	Info       prompt.Worker
	DryRun     bool
	Now        func() time.Time

	statuses prompt.Statuses
	backoff  map[string]retry // item id -> retry state after failed starts
}

// retry tracks failed start attempts of one issue.
type retry struct {
	failures int
	until    time.Time
}

// maxBackoff caps the wait before retrying an issue whose start failed.
const maxBackoff = 30 * time.Minute

// TickResult summarizes one poll cycle.
type TickResult struct {
	Running    int
	Ready      int
	Started    []string
	Released   []string
	Failed     []string
	WouldStart []string // dry run
}

// Statuses resolves the configured status roles against the project's status
// field. It fails if a configured status does not exist.
func Statuses(cfg *config.Config, p *github.Project) (prompt.Statuses, error) {
	st := prompt.Statuses{Names: map[string]string{}, IDs: map[string]string{}, All: p.StatusField.OptionNames()}
	var missing []string
	for _, role := range cfg.RoleNames() {
		name := cfg.Statuses[role]
		id, ok := p.StatusField.OptionID(name)
		if !ok {
			missing = append(missing, fmt.Sprintf("statuses.%s: %q", role, name))
			continue
		}
		st.Names[role] = name
		st.IDs[role] = id
	}
	if len(missing) > 0 {
		return st, fmt.Errorf("status options not found in field %q of project %q:\n  - %s\navailable options: %s",
			p.StatusField.Name, p.Title, strings.Join(missing, "\n  - "), quoteAll(st.All))
	}
	return st, nil
}

func quoteAll(s []string) string {
	q := make([]string, len(s))
	for i, x := range s {
		q[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(q, ", ")
}

// Init resolves statuses and checks that the templates render.
func (w *Worker) Init() error {
	if w.Now == nil {
		w.Now = time.Now
	}
	st, err := Statuses(w.Config, w.Project)
	if err != nil {
		return err
	}
	w.statuses = st
	sample := prompt.Sample(w.Project, st, w.Info)
	if _, err := prompt.Render("prompt", w.Config.Prompt, sample); err != nil {
		return err
	}
	if _, err := prompt.Render("resume_prompt", w.Config.ResumePrompt, sample); err != nil {
		return err
	}
	if _, err := w.renderTitle(sample); err != nil {
		return err
	}
	if _, err := w.renderBranch(sample); err != nil {
		return err
	}
	return nil
}

// StatusInfo exposes the resolved statuses.
func (w *Worker) StatusInfo() prompt.Statuses { return w.statuses }

// Run polls until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	w.Log.Info("watching project",
		"project", w.Project.Title, "url", w.Project.URL,
		"ready", w.statuses.Names[config.RoleReady], "concurrency", w.Config.Concurrency,
		"interval", w.Config.PollInterval.String(), "dispatcher", w.Dispatcher.Name(),
		"state", w.State.Path(), "dry_run", w.DryRun)
	ticker := time.NewTicker(w.Config.PollInterval.Duration)
	defer ticker.Stop()
	for {
		if _, err := w.Tick(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if dispatch.IsConfigError(err) {
				// Every issue would fail the same way; stop instead of
				// moving issues back and forth on every poll.
				return err
			}
			w.Log.Error("poll failed", "err", err)
		}
		select {
		case <-ctx.Done():
			w.Log.Info("stopped")
			return nil
		case <-ticker.C:
		}
	}
}

// Tick runs one poll cycle: release finished sessions, then start new ones.
func (w *Worker) Tick(ctx context.Context) (TickResult, error) {
	var res TickResult
	items, err := w.Board.Items(ctx, w.Project)
	if err != nil {
		return res, fmt.Errorf("loading project items: %w", err)
	}
	byID := make(map[string]github.Item, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}

	res.Released = w.reconcile(ctx, byID)
	w.forgetFinished(byID)

	ready := w.Candidates(items)
	res.Ready = len(ready)
	res.Running = w.State.Len()
	free := w.Config.Concurrency - res.Running
	if free <= 0 || len(ready) == 0 {
		w.Log.Debug("poll", "running", res.Running, "ready", res.Ready, "free", max(free, 0))
		return res, nil
	}
	for _, it := range ready {
		if free == 0 {
			break
		}
		if err := ctx.Err(); err != nil {
			res.Running = w.State.Len()
			return res, err
		}
		if w.DryRun {
			res.WouldStart = append(res.WouldStart, it.Issue.Ref())
			w.Log.Info("dry run: would start session", "issue", it.Issue.Ref(), "title", it.Issue.Title)
			free--
			continue
		}
		if err := w.start(ctx, it); err != nil {
			res.Failed = append(res.Failed, it.Issue.Ref())
			if dispatch.IsConfigError(err) {
				res.Running = w.State.Len()
				return res, fmt.Errorf("could not start a session for %s, stopping: %w", it.Issue.Ref(), err)
			}
			wait := w.recordFailure(it.ID)
			w.Log.Error("could not start session", "issue", it.Issue.Ref(), "err", err, "retry_in", wait.String())
			continue
		}
		delete(w.backoff, it.ID)
		res.Started = append(res.Started, it.Issue.Ref())
		free--
	}
	res.Running = w.State.Len()
	return res, nil
}

// Candidates returns open issues in the ready status that pass the filters,
// in board order.
func (w *Worker) Candidates(items []github.Item) []github.Item {
	readyName := w.Config.Statuses[config.RoleReady]
	f := w.Config.Filters
	var out []github.Item
	for _, it := range items {
		if it.Archived || it.Issue == nil || it.Status != readyName {
			continue
		}
		if !strings.EqualFold(it.Issue.State, "OPEN") {
			continue
		}
		if w.State.Has(it.ID) {
			continue
		}
		if r, ok := w.backoff[it.ID]; ok && w.now().Before(r.until) {
			continue
		}
		if len(f.Repositories) > 0 && !containsFold(f.Repositories, it.Issue.Repository) {
			continue
		}
		if !hasAll(it.Issue, f.Labels) || hasAny(it.Issue, f.ExcludeLabels) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// recordFailure schedules the next attempt for an issue whose start failed:
// two poll intervals after the first failure, doubling up to maxBackoff.
func (w *Worker) recordFailure(itemID string) time.Duration {
	if w.backoff == nil {
		w.backoff = map[string]retry{}
	}
	r := w.backoff[itemID]
	r.failures++
	wait := w.Config.PollInterval.Duration
	for i := 0; i < r.failures && wait < maxBackoff; i++ {
		wait *= 2
	}
	wait = min(wait, maxBackoff)
	r.until = w.now().Add(wait)
	w.backoff[itemID] = r
	return wait
}

func (w *Worker) now() time.Time {
	if w.Now == nil {
		return time.Now()
	}
	return w.Now()
}

// reconcile releases claims whose sessions are over.
func (w *Worker) reconcile(ctx context.Context, byID map[string]github.Item) []string {
	inProgress := w.Config.Statuses[config.RoleInProgress]
	tracker, _ := w.Dispatcher.(dispatch.Tracker)
	var released []string
	for _, c := range w.State.Claims() {
		it, ok := byID[c.ItemID]
		reason := ""
		switch {
		case !ok || it.Archived:
			reason = "item removed from project"
		case it.Issue != nil && !strings.EqualFold(it.Issue.State, "OPEN"):
			reason = "issue closed"
		case it.Status != inProgress:
			reason = fmt.Sprintf("status is now %q", it.Status)
		}
		if reason == "" && tracker != nil && c.Trackable && c.SessionID != "" {
			ss, err := tracker.SessionState(ctx, c.SessionID)
			switch {
			case err != nil:
				w.Log.Warn("could not check session", "issue", c.IssueRef, "session", c.SessionID, "err", err)
			case !ss.Active:
				reason = fmt.Sprintf("session ended (%s) without a status change", ss.Status)
				w.markFailed(ctx, c)
			}
		}
		if reason == "" && w.Config.StaleAfter.Duration > 0 && w.Now().Sub(c.ClaimedAt) > w.Config.StaleAfter.Duration {
			reason = fmt.Sprintf("stale after %s; the issue stays in %q", w.Config.StaleAfter.String(), inProgress)
			w.Log.Warn("releasing stale session", "issue", c.IssueRef, "since", c.ClaimedAt.Format(time.RFC3339))
		}
		if reason == "" {
			continue
		}
		if err := w.State.Release(c.ItemID); err != nil {
			w.Log.Error("could not update state file", "err", err)
			continue
		}
		released = append(released, c.IssueRef)
		w.Log.Info("session finished, slot released", "issue", c.IssueRef, "reason", reason)
	}
	return released
}

// forgetFinished drops the previous sessions of issues that cannot come back
// to ready: closed, archived or removed from the project.
func (w *Worker) forgetFinished(byID map[string]github.Item) {
	err := w.State.Prune(func(itemID string) bool {
		it, ok := byID[itemID]
		return ok && !it.Archived && it.Issue != nil && strings.EqualFold(it.Issue.State, "OPEN")
	})
	if err != nil {
		w.Log.Error("could not update state file", "err", err)
	}
}

func (w *Worker) markFailed(ctx context.Context, c *state.Claim) {
	id, ok := w.statuses.IDs[config.RoleFailed]
	if !ok {
		return
	}
	if err := w.Board.SetStatus(ctx, w.Project, c.ItemID, id); err != nil {
		w.Log.Error("could not set failed status", "issue", c.IssueRef, "err", err)
		return
	}
	w.Log.Warn("session ended without a status change, moved issue", "issue", c.IssueRef, "status", w.statuses.Names[config.RoleFailed])
}

// Request renders the dispatch request for an item.
func (w *Worker) Request(ctx context.Context, it github.Item) (dispatch.Request, error) {
	body, err := w.Board.IssueBody(ctx, it.Issue.NodeID)
	if err != nil {
		return dispatch.Request{}, fmt.Errorf("loading issue body: %w", err)
	}
	data := prompt.Build(w.Project, it, body, w.statuses, w.Info)
	text, err := prompt.Render("prompt", w.Config.Prompt, data)
	if err != nil {
		return dispatch.Request{}, err
	}
	resume, err := prompt.Render("resume_prompt", w.Config.ResumePrompt, data)
	if err != nil {
		return dispatch.Request{}, err
	}
	title, err := w.renderTitle(data)
	if err != nil {
		return dispatch.Request{}, err
	}
	branch, err := w.renderBranch(data)
	if err != nil {
		return dispatch.Request{}, err
	}
	return dispatch.Request{
		DispatchID:   fmt.Sprintf("%s:%d", it.ID, w.Now().Unix()),
		Data:         data,
		Prompt:       text,
		Title:        title,
		Branch:       branch,
		ResumePrompt: resume,
	}, nil
}

func (w *Worker) renderTitle(data prompt.Data) (string, error) {
	t, err := prompt.Render("title", w.Config.Dispatcher.CLI.Title, data)
	return strings.TrimSpace(t), err
}

func (w *Worker) renderBranch(data prompt.Data) (string, error) {
	if w.Config.Dispatcher.CLI.Branch == "" {
		return "", nil
	}
	b, err := prompt.Render("branch", w.Config.Dispatcher.CLI.Branch, data)
	return strings.TrimSpace(b), err
}

// start claims an item (status -> in_progress), then dispatches a session:
// a new one, or the issue's previous session continues. If dispatching fails,
// the status is reverted to ready.
func (w *Worker) start(ctx context.Context, it github.Item) error {
	req, err := w.Request(ctx, it)
	if err != nil {
		return err
	}
	if prev, ok := w.State.Previous(it.ID); ok && prev.Trackable && prev.Dispatcher == w.Dispatcher.Name() {
		req.Previous = prev.SessionID
	}
	// Finish claim + dispatch + revert even if shutdown starts meanwhile.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()

	inProgress := w.statuses.IDs[config.RoleInProgress]
	if err := w.Board.SetStatus(ctx, w.Project, it.ID, inProgress); err != nil {
		return fmt.Errorf("claiming issue: %w", err)
	}
	claim := &state.Claim{
		ItemID:     it.ID,
		IssueRef:   it.Issue.Ref(),
		URL:        it.Issue.URL,
		Dispatcher: w.Dispatcher.Name(),
		ClaimedAt:  w.Now(),
	}
	if err := w.State.Put(claim); err != nil {
		w.revert(ctx, it)
		return fmt.Errorf("saving state: %w", err)
	}
	sess, err := w.Dispatcher.Dispatch(ctx, req)
	if err != nil {
		w.revert(ctx, it)
		if delErr := w.State.Delete(it.ID); delErr != nil {
			err = errors.Join(err, delErr)
		}
		return err
	}
	claim.SessionID = sess.ID
	claim.Trackable = sess.Trackable
	if err := w.State.Put(claim); err != nil {
		w.Log.Error("could not save session id", "issue", claim.IssueRef, "err", err)
	}
	attrs := []any{"issue", claim.IssueRef, "title", it.Issue.Title, "dispatcher", w.Dispatcher.Name(), "session", sess.ID}
	if sess.Note != "" {
		attrs = append(attrs, "note", sess.Note)
	}
	msg := "session started"
	if sess.Resumed {
		msg = "session resumed"
	}
	w.Log.Info(msg, attrs...)
	return nil
}

func (w *Worker) revert(ctx context.Context, it github.Item) {
	ready := w.statuses.IDs[config.RoleReady]
	if err := w.Board.SetStatus(ctx, w.Project, it.ID, ready); err != nil {
		w.Log.Error("could not revert status to ready; fix it on the board", "issue", it.Issue.Ref(), "err", err)
		return
	}
	w.Log.Warn("reverted status to ready", "issue", it.Issue.Ref())
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

func hasAll(is *github.Issue, labels []string) bool {
	for _, l := range labels {
		if !is.HasLabel(l) {
			return false
		}
	}
	return true
}

func hasAny(is *github.Issue, labels []string) bool {
	for _, l := range labels {
		if is.HasLabel(l) {
			return true
		}
	}
	return false
}
