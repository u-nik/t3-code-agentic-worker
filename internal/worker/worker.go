// Package worker watches one or more trackers (GitHub, Jira, …) and starts
// T3 Code sessions for work items in the ready status, up to the configured
// limits: the overall concurrency, the concurrency groups and each
// workflow's own.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/config"
	"github.com/u-nik/t3-code-agentic-worker/internal/dispatch"
	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
	"github.com/u-nik/t3-code-agentic-worker/internal/state"
	"github.com/u-nik/t3-code-agentic-worker/internal/tracker"
)

// Source is one tracker the worker takes work items from, with its
// effective settings and its dispatcher.
type Source struct {
	Tracker  tracker.Tracker
	Settings config.TrackerSettings
	// Dispatcher starts the sessions; nil for read-only use (status, prompt).
	Dispatcher dispatch.Dispatcher

	// draining is set when a reload removed the tracker: it starts nothing
	// but its sessions keep their slots until they are over.
	draining bool
}

// Name returns the tracker's name, or tracker/workflow for a further
// workflow of the tracker. Claims and sessions belong to it.
func (s *Source) Name() string {
	if s.Settings.Workflow != "" {
		return s.Tracker.Name() + "/" + s.Settings.Workflow
	}
	return s.Tracker.Name()
}

// Others returns the assignees that keep the source from starting a work
// item: all of them if the source leaves work items of other users alone
// (assignee.skip_others) and the tracker's user is not among them;
// otherwise none.
func (s *Source) Others(assignees []tracker.User) []tracker.User {
	if !s.Settings.SkipOthers || slices.ContainsFunc(assignees, s.Tracker.Me().Is) {
		return nil
	}
	return assignees
}

// Worker runs the poll loop.
type Worker struct {
	// Config holds the shared settings: concurrency, poll interval, stale_after.
	Config  *config.Config
	Sources []*Source
	State   *state.Store
	Log     *slog.Logger
	Info    prompt.Worker
	DryRun  bool
	Now     func() time.Time
	// ID names this worker in the label that pins a work item to it.
	ID string
	// ClaimDelay is the wait between pinning a new work item and checking
	// that no other worker pinned it too (see pin).
	ClaimDelay time.Duration
	// Reload, if set, is called before every poll cycle of Run. When the
	// configuration files changed since the last call, it returns the new
	// configuration and sources; otherwise nil.
	Reload func(ctx context.Context) (*config.Config, []*Source, error)

	// observers check the sessions of dispatchers a reload replaced, by
	// source and dispatcher name (observerKey), so that sessions they
	// started keep their slots.
	observers map[string]dispatch.SessionTracker
	backoff   map[string]retry  // item id -> retry state after failed starts
	turn      int               // index of the source whose turn it is to start next
	waiting   map[string]string // item id -> the blockers last logged for it
	// paused holds, by source name, until when a source starts no sessions
	// because one of its threads hit a usage limit.
	paused map[string]time.Time
	// settleFailed holds the sessions whose failure to settle was logged.
	settleFailed map[string]bool
	// noSettle is set when the t3 CLI turned out to have no settle command.
	//
	// ponytail: until the next start of t3aw, also if T3 Code is updated
	// meanwhile, instead of trying it on every poll.
	noSettle bool
}

// retry tracks failed start attempts of one item.
type retry struct {
	failures int
	until    time.Time
}

// maxBackoff caps the wait before retrying an item whose start failed.
const maxBackoff = 30 * time.Minute

// limitPause is how long a tracker starts no sessions after one of its
// threads hit a usage limit of its provider.
//
// ponytail: fixed; wait until the reset time once `t3 thread show --json`
// carries usageLimitResetAt (pingdotgg/t3code#35270).
const limitPause = 30 * time.Minute

// PinPrefix starts the label that pins a work item to the worker that
// started it: t3aw:<worker id>. Other workers leave a pinned item alone, so
// that it comes back to the worker, and the T3 environment, that has its
// thread.
const PinPrefix = "t3aw:"

// DefaultClaimDelay is the ClaimDelay of t3aw run.
const DefaultClaimDelay = 10 * time.Second

// TickResult summarizes one poll cycle.
type TickResult struct {
	Running    int
	Ready      int
	Started    []string
	Released   []string
	Failed     []string
	WouldStart []string // dry run
}

// Init checks that the templates of every source render.
func (w *Worker) Init() error {
	if w.Now == nil {
		w.Now = time.Now
	}
	if len(w.Sources) == 0 {
		return errors.New("no tracker to watch")
	}
	if w.ID == "" {
		return errors.New("no worker id")
	}
	for _, src := range w.Sources {
		if err := w.checkTemplates(src); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) checkTemplates(src *Source) error {
	it, body := src.Tracker.Sample()
	sample := w.data(src, it, body)
	hint := func(err error) error {
		if strings.Contains(err.Error(), "map has no entry") && len(w.Sources) > 1 {
			return fmt.Errorf("%s: %w\nhint: a top-level prompt is shared by all trackers; set %s.prompt and %s.resume_prompt (or remove the top-level ones to use the built-in prompts)", src.Name(), err, src.Name(), src.Name())
		}
		return fmt.Errorf("%s: %w", src.Name(), err)
	}
	if _, err := prompt.Render("prompt", src.Settings.Prompt, sample); err != nil {
		return hint(err)
	}
	if _, err := prompt.Render("resume_prompt", src.Settings.ResumePrompt, sample); err != nil {
		return hint(err)
	}
	if _, err := renderTitle(src, sample); err != nil {
		return hint(err)
	}
	if _, err := renderBranch(src, sample); err != nil {
		return hint(err)
	}
	return nil
}

// Source returns the source of a tracker.
func (w *Worker) Source(name string) (*Source, bool) {
	for _, s := range w.Sources {
		if s.Name() == name {
			return s, true
		}
	}
	return nil, false
}

// Run polls until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	for _, src := range w.Sources {
		p := src.Tracker.Project()
		attrs := []any{"tracker", src.Name(), "project", p.Title, "url", p.URL,
			"ready", src.Tracker.Statuses().Names[config.RoleReady]}
		if src.Settings.Concurrency > 0 {
			attrs = append(attrs, "max_sessions", src.Settings.Concurrency)
		}
		if groups := w.Config.ConcurrencyGroups.Of(src.Name()); len(groups) > 0 {
			attrs = append(attrs, "concurrency_groups", strings.Join(groups, ","))
		}
		if src.Dispatcher != nil {
			attrs = append(attrs, "dispatcher", src.Dispatcher.Name())
		}
		w.Log.Info("watching project", attrs...)
	}
	w.Log.Info("worker started", "concurrency", limit(w.Config.Concurrency),
		"interval", w.Config.PollInterval.String(), "state", w.State.Path(), "dry_run", w.DryRun)
	for _, c := range w.State.Claims() {
		if _, ok := w.Source(c.TrackerName()); !ok {
			w.Log.Warn("work item claimed by a tracker or workflow that is not running; no other workflow takes it until that one runs again and releases it",
				"issue", c.IssueRef, "tracker", c.TrackerName())
		}
	}
	ticker := time.NewTicker(w.Config.PollInterval.Duration)
	defer ticker.Stop()
	for {
		if w.reload(ctx) {
			ticker.Reset(w.Config.PollInterval.Duration)
		}
		if _, err := w.Tick(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if dispatch.IsConfigError(err) {
				// Every work item would fail the same way; stop instead of
				// moving items back and forth on every poll.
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

// reload takes over a changed configuration. If it cannot be loaded or its
// templates do not render, the worker goes on with the previous one.
func (w *Worker) reload(ctx context.Context) bool {
	if w.Reload == nil {
		return false
	}
	cfg, sources, err := w.Reload(ctx)
	if err == nil && cfg == nil {
		return false
	}
	old := w.Sources
	if err == nil {
		w.Sources = sources
		for _, src := range sources {
			if err = w.checkTemplates(src); err != nil {
				break
			}
		}
		w.Sources = old
	}
	if err != nil {
		w.Log.Error("configuration changed but cannot be used; keeping the previous one", "err", err)
		return false
	}
	for _, src := range old {
		if st, ok := src.Dispatcher.(dispatch.SessionTracker); ok {
			if w.observers == nil {
				w.observers = map[string]dispatch.SessionTracker{}
			}
			w.observers[observerKey(src.Name(), src.Dispatcher.Name())] = st
		}
		if !slices.ContainsFunc(sources, func(s *Source) bool { return s.Name() == src.Name() }) && len(w.Claims(src)) > 0 {
			src.draining = true
			sources = append(sources, src)
			w.Log.Info("tracker removed from the configuration; its sessions keep their slots until they are over", "tracker", src.Name())
		}
	}
	w.Config = cfg
	w.Sources = sources
	w.turn %= len(sources)
	w.Log.Info("configuration reloaded", "trackers", len(sources), "concurrency", limit(cfg.Concurrency),
		"interval", cfg.PollInterval.String())
	return true
}

// limit logs the overall concurrency: 0 is no cap.
func limit(n int) any {
	if n == 0 {
		return "no limit"
	}
	return n
}

// queue holds the ready items of one source during a tick.
type queue struct {
	src   *Source
	index int // of src in Sources
	items []tracker.Item
	free  int // slots this source may still take; -1 = no own limit
	// groups are the free slots of the concurrency groups of src, shared
	// with the queues of the other sources in them.
	groups []*int
}

// Tick runs one poll cycle: release finished sessions, then start new ones.
// A tracker that cannot be polled is skipped; the others go on.
func (w *Worker) Tick(ctx context.Context) (TickResult, error) {
	var res TickResult
	var errs []error
	var queues []*queue
	for i, src := range w.Sources {
		items, err := src.Tracker.Items(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: loading work items: %w", src.Name(), err))
			continue
		}
		byID := make(map[string]tracker.Item, len(items))
		for _, it := range items {
			byID[it.ID] = it
		}
		res.Released = append(res.Released, w.reconcile(ctx, src, byID)...)
		w.settlePrevious(ctx, src, byID)
		if src.draining {
			continue
		}
		ready := w.Candidates(src, items)
		res.Ready += len(ready)
		q := &queue{src: src, index: i, items: ready, free: w.sourceFree(src)}
		if w.now().Before(w.paused[src.Name()]) {
			q.free = 0
		}
		queues = append(queues, q)
	}
	// Forget the blockers of items that no longer wait in ready.
	maps.DeleteFunc(w.waiting, func(id, _ string) bool {
		return !slices.ContainsFunc(queues, func(q *queue) bool {
			return slices.ContainsFunc(q.items, func(it tracker.Item) bool { return it.ID == id })
		})
	})

	// The groups count the sessions that are left after every release.
	groupFree := w.groupFree()
	for _, q := range queues {
		for _, g := range w.Config.ConcurrencyGroups.Of(q.src.Name()) {
			q.groups = append(q.groups, groupFree[g])
		}
	}

	res.Running = w.Running()
	free := math.MaxInt // no overall cap
	if w.Config.Concurrency > 0 {
		free = w.Config.Concurrency - res.Running
	}
	if free > 0 && res.Ready > 0 {
		if err := w.fill(ctx, queues, free, &res); err != nil {
			errs = append(errs, err)
		}
	} else {
		w.Log.Debug("poll", "running", res.Running, "ready", res.Ready, "free", max(free, 0))
	}
	res.Running = w.Running()
	w.Sources = slices.DeleteFunc(w.Sources, func(s *Source) bool { return s.draining && len(w.Claims(s)) == 0 })
	w.turn %= len(w.Sources)
	return res, errors.Join(errs...)
}

// fill starts sessions for ready items. The sources take turns, also across
// polls, so that one tracker with a long queue does not starve the others;
// each source stops at its own limit and at those of its groups.
func (w *Worker) fill(ctx context.Context, queues []*queue, free int, res *TickResult) error {
	n := len(w.Sources)
	// Start with the source whose turn it is.
	slices.SortFunc(queues, func(a, b *queue) int {
		return (a.index-w.turn+n)%n - (b.index-w.turn+n)%n
	})
	for free > 0 {
		progressed := false
		for _, q := range queues {
			if free == 0 {
				break
			}
			if q.free == 0 || slices.ContainsFunc(q.groups, func(n *int) bool { return *n <= 0 }) {
				continue
			}
			started, err := w.startNext(ctx, q, res)
			if err != nil {
				return err
			}
			if started {
				free--
				if q.free > 0 {
					q.free--
				}
				for _, n := range q.groups {
					*n--
				}
				w.turn = (q.index + 1) % n
				progressed = true
			}
		}
		if !progressed {
			return nil
		}
	}
	return nil
}

// startNext starts the first item of the queue that is not blocked and does
// not fail. It reports whether it started (or, in a dry run, would start) one.
func (w *Worker) startNext(ctx context.Context, q *queue, res *TickResult) (bool, error) {
	for len(q.items) > 0 {
		it := q.items[0]
		q.items = q.items[1:]
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if w.State.Has(it.ID) || w.DryRun && slices.Contains(res.WouldStart, it.Ref) {
			continue // another workflow with the same ready status took it
		}
		if r, ok := w.backoff[it.ID]; ok && w.now().Before(r.until) {
			continue // it failed in another workflow's queue during this poll
		}
		blocked, err := w.blocked(ctx, q.src, it)
		if err != nil {
			res.Failed = append(res.Failed, it.Ref)
			wait := w.recordFailure(it.ID)
			w.Log.Error("could not check whether the issue is blocked", "issue", it.Ref, "err", err, "retry_in", wait.String())
			continue
		}
		if blocked {
			continue
		}
		if w.DryRun {
			res.WouldStart = append(res.WouldStart, it.Ref)
			w.Log.Info("dry run: would start session", "tracker", q.src.Name(), "issue", it.Ref, "title", it.Title)
			return true, nil
		}
		if err := w.start(ctx, q.src, it); err != nil {
			var pinned *pinnedError
			if errors.As(err, &pinned) {
				w.Log.Info("another worker took the issue", "issue", it.Ref, "worker", pinned.worker)
				continue
			}
			var assigned *assignedError
			if errors.As(err, &assigned) {
				w.Log.Info("the issue was assigned to another user; leaving it alone", "issue", it.Ref, "assignees", tracker.Names(assigned.users))
				continue
			}
			res.Failed = append(res.Failed, it.Ref)
			if dispatch.IsConfigError(err) {
				return false, fmt.Errorf("could not start a session for %s, stopping: %w", it.Ref, err)
			}
			wait := w.recordFailure(it.ID)
			w.Log.Error("could not start session", "issue", it.Ref, "err", err, "retry_in", wait.String())
			continue
		}
		delete(w.backoff, it.ID)
		res.Started = append(res.Started, it.Ref)
		return true, nil
	}
	return false, nil
}

// blocked reports whether work items that are not done yet block it. It logs
// an item's blockers when they change, not on every poll.
func (w *Worker) blocked(ctx context.Context, src *Source, it tracker.Item) (bool, error) {
	refs, err := src.Tracker.BlockedBy(ctx, it)
	if err != nil {
		return false, err
	}
	if len(refs) == 0 {
		delete(w.waiting, it.ID)
		return false, nil
	}
	list := strings.Join(refs, ", ")
	if w.waiting[it.ID] != list {
		if w.waiting == nil {
			w.waiting = map[string]string{}
		}
		w.waiting[it.ID] = list
		w.Log.Info("issue is blocked; it waits until its blockers are done", "tracker", src.Name(), "issue", it.Ref, "blocked_by", list)
	}
	return true, nil
}

// Running returns the number of claimed items of the watched trackers.
func (w *Worker) Running() int {
	n := 0
	for _, c := range w.State.Claims() {
		if _, ok := w.Source(c.TrackerName()); ok {
			n++
		}
	}
	return n
}

// Claims returns the claims of a source.
func (w *Worker) Claims(src *Source) []*state.Claim {
	var out []*state.Claim
	for _, c := range w.State.Claims() {
		if c.TrackerName() == src.Name() {
			out = append(out, c)
		}
	}
	return out
}

// groupFree returns how many more sessions each concurrency group may start.
// Like Running, it counts the sessions of the watched workflows only.
func (w *Worker) groupFree() map[string]*int {
	free := map[string]*int{}
	for name, g := range w.Config.ConcurrencyGroups {
		n := g.Concurrency - w.GroupRunning(name)
		free[name] = &n
	}
	return free
}

// GroupRunning returns the number of claimed items of the watched workflows
// in a concurrency group.
func (w *Worker) GroupRunning(group string) int {
	n := 0
	if g := w.Config.ConcurrencyGroups[group]; g != nil {
		for _, src := range w.Sources {
			if slices.Contains(g.Workflows, src.Name()) {
				n += len(w.Claims(src))
			}
		}
	}
	return n
}

// sourceFree returns how many more sessions a source may start under its
// own limit, or -1 without one.
func (w *Worker) sourceFree(src *Source) int {
	if src.Settings.Concurrency <= 0 {
		return -1
	}
	return max(src.Settings.Concurrency-len(w.Claims(src)), 0)
}

// Candidates returns the open items of a source in the ready status that
// pass the filters and are not assigned to other users, in priority order.
func (w *Worker) Candidates(src *Source, items []tracker.Item) []tracker.Item {
	var out []tracker.Item
	for _, it := range items {
		if w.eligible(src, it) && len(src.Others(it.Assignees)) == 0 {
			out = append(out, it)
		}
	}
	return out
}

// AssignedElsewhere returns the items that would be candidates of a source
// if they were not assigned to other users.
func (w *Worker) AssignedElsewhere(src *Source, items []tracker.Item) []tracker.Item {
	var out []tracker.Item
	for _, it := range items {
		if w.eligible(src, it) && len(src.Others(it.Assignees)) > 0 {
			out = append(out, it)
		}
	}
	return out
}

// eligible reports whether an item is open, in the ready status, not taken
// by this or another worker, not waiting for a retry and passes the filters.
func (w *Worker) eligible(src *Source, it tracker.Item) bool {
	f := src.Settings.Filters
	if !it.Open() || it.Status != src.Tracker.Statuses().Names[config.RoleReady] {
		return false
	}
	if w.State.Has(it.ID) || w.PinnedTo(it) != "" {
		return false
	}
	if r, ok := w.backoff[it.ID]; ok && w.now().Before(r.until) {
		return false
	}
	if len(f.Repositories) > 0 && !containsFold(f.Repositories, it.Repository) {
		return false
	}
	return hasAll(it, f.Labels) && !hasAny(it, f.ExcludeLabels)
}

// recordFailure schedules the next attempt for an item whose start failed:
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

// reconcile releases the claims of a source whose sessions are over.
func (w *Worker) reconcile(ctx context.Context, src *Source, byID map[string]tracker.Item) []string {
	inProgress := src.Tracker.Statuses().Names[config.RoleInProgress]
	var released []string
	for _, c := range w.Claims(src) {
		it, ok := byID[c.ItemID]
		sessions := w.sessionTracker(src, c)
		tracked := sessions != nil && c.Trackable && c.SessionID != ""
		reason := ""
		switch {
		case !ok || it.Removed:
			reason = "item no longer on the board"
		case it.Closed:
			reason = "issue closed"
		case it.Status != inProgress:
			reason = fmt.Sprintf("status is now %q", it.Status)
			// The agent may go on after the status change, for example while
			// T3 Code watches its pull request for checks and AI reviews and
			// wakes it for their comments. The slot stays taken until the
			// thread is idle; a thread that cannot be checked frees it.
			if tracked {
				if ss, err := sessions.SessionState(ctx, c.SessionID); err == nil && ss.Active {
					w.Log.Debug("status changed, thread still active; keeping its slot",
						"issue", c.IssueRef, "status", it.Status, "session", ss.Status)
					reason = ""
				}
			}
		case tracked:
			ss, err := sessions.SessionState(ctx, c.SessionID)
			switch {
			case err != nil:
				w.Log.Warn("could not check session", "issue", c.IssueRef, "session", c.SessionID, "err", err)
			case !ss.Active && ss.Limited:
				reason = "session hit a usage limit"
				w.limitReached(ctx, src, it, ss.Error)
			case !ss.Active:
				reason = fmt.Sprintf("session ended (%s) without a status change", ss.Status)
				w.markFailed(ctx, src, it, c.SessionID, ss)
			}
		}
		if reason == "" && w.Config.StaleAfter.Duration > 0 && w.now().Sub(c.ClaimedAt) > w.Config.StaleAfter.Duration {
			reason = fmt.Sprintf("stale after %s; the issue stays in %q", w.Config.StaleAfter.String(), it.Status)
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

// sessionTracker returns what checks the session of a claim: the source's
// dispatcher, or the one that started the session if a reload replaced it.
func (w *Worker) sessionTracker(src *Source, c *state.Claim) dispatch.SessionTracker {
	if st, ok := src.Dispatcher.(dispatch.SessionTracker); ok && src.Dispatcher.Name() == c.Dispatcher {
		return st
	}
	return w.observers[observerKey(src.Name(), c.Dispatcher)]
}

func observerKey(source, dispatcher string) string { return source + " " + dispatcher }

// settlePrevious settles the threads of a source's previous sessions that
// are done, so that they leave T3 Code's active list and its storage cleanup
// can remove their worktrees. Those of items that cannot come back to ready
// (closed, archived or no longer on the board) are settled and forgotten.
// With config.SettleSession, those of other items are settled too once the
// item waits for nobody in this workflow; they continue when it comes back.
// A thread that still works or cannot be settled is tried again on the next
// poll.
func (w *Worker) settlePrevious(ctx context.Context, src *Source, byID map[string]tracker.Item) {
	if w.DryRun {
		return
	}
	running := map[string]bool{}
	for _, c := range w.Claims(src) {
		running[c.ItemID] = true
	}
	for _, c := range w.State.PreviousOf(src.Name()) {
		it, ok := byID[c.ItemID]
		finished := !ok || !it.Open()
		due := finished || src.Settings.Settle == config.SettleSession && !c.Settled && !threadNeeded(src, it)
		if !due || running[c.ItemID] {
			continue
		}
		if err := w.settle(ctx, src, c); err != nil && (!finished || !errors.Is(err, dispatch.ErrSettleUnsupported)) {
			continue
		}
		var err error
		if finished {
			err = w.State.Forget(src.Name(), c.ItemID)
		} else {
			err = w.State.MarkSettled(src.Name(), c.ItemID)
		}
		if err != nil {
			w.Log.Error("could not update state file", "err", err)
		}
	}
}

// threadNeeded reports whether an item is in a status of the source in which its
// thread is still needed: it is about to continue or works, or a person has
// to look at it.
func threadNeeded(src *Source, it tracker.Item) bool {
	names := src.Tracker.Statuses().Names
	for _, role := range []string{config.RoleReady, config.RoleInProgress, config.RoleQuestion, config.RoleFailed} {
		if name, ok := names[role]; ok && it.Status == name {
			return true
		}
	}
	return false
}

// settle settles the thread of a previous session, if it has one. It logs a
// failure once per thread.
func (w *Worker) settle(ctx context.Context, src *Source, c *state.Claim) error {
	sessions := w.sessionTracker(src, c)
	if sessions == nil || !c.Trackable || c.SessionID == "" {
		return nil
	}
	if w.noSettle {
		return dispatch.ErrSettleUnsupported
	}
	err := sessions.Settle(ctx, c.SessionID)
	switch {
	case err == nil:
		delete(w.settleFailed, c.SessionID)
		w.Log.Info("thread settled", "issue", c.IssueRef, "tracker", src.Name(), "session", c.SessionID)
	case errors.Is(err, dispatch.ErrSettleUnsupported):
		w.noSettle = true
		w.Log.Warn("cannot settle finished threads, they stay open in T3 Code; update T3 Code, then restart t3aw", "err", err)
	case errors.Is(err, dispatch.ErrSessionActive):
		w.Log.Debug("thread still active; settling it later", "issue", c.IssueRef, "session", c.SessionID)
	case !w.settleFailed[c.SessionID]:
		if w.settleFailed == nil {
			w.settleFailed = map[string]bool{}
		}
		w.settleFailed[c.SessionID] = true
		w.Log.Warn("could not settle the thread; trying again on every poll", "issue", c.IssueRef, "session", c.SessionID, "err", err)
	}
	return err
}

// limitReached handles an item whose thread stopped at a usage limit: the
// item goes back to ready, and its tracker starts no sessions for
// limitPause. Then the item's thread continues with the resume prompt.
func (w *Worker) limitReached(ctx context.Context, src *Source, it tracker.Item, msg string) {
	if w.paused == nil {
		w.paused = map[string]time.Time{}
	}
	until := w.now().Add(limitPause)
	w.paused[src.Name()] = until
	w.Log.Warn("session hit a usage limit; the tracker starts no sessions until the pause is over",
		"tracker", src.Name(), "issue", it.Ref, "err", msg, "until", until.Format(time.RFC3339))
	w.revert(ctx, src, it)
}

// markFailed moves an item whose session ended without a status change to
// the failed status and comments why, so that the cause shows on the board.
func (w *Worker) markFailed(ctx context.Context, src *Source, it tracker.Item, session string, ss dispatch.SessionState) {
	names := src.Tracker.Statuses().Names
	name, ok := names[config.RoleFailed]
	if !ok {
		return
	}
	if err := src.Tracker.SetStatus(ctx, it, config.RoleFailed); err != nil {
		w.Log.Error("could not set failed status", "issue", it.Ref, "err", err)
		return
	}
	w.Log.Warn("session ended without a status change, moved issue", "issue", it.Ref, "status", name,
		"session", session, "session_status", ss.Status, "err", ss.Error)
	cause := "The thread reported no error."
	if msg := strings.TrimSpace(ss.Error); msg != "" {
		cause = "Last error: " + msg
	}
	body := fmt.Sprintf("t3aw moved this to %q: its T3 Code thread %s ended (status %q) without changing the status.\n\n%s\n\nMove it back to %q to continue in the same thread.",
		name, session, ss.Status, cause, names[config.RoleReady])
	if err := src.Tracker.Comment(ctx, it, body); err != nil {
		w.Log.Warn("could not comment why the issue was moved", "issue", it.Ref, "err", err)
	}
}

func (w *Worker) data(src *Source, it tracker.Item, body string) prompt.Data {
	t := src.Tracker
	return prompt.New(t.Name(), t.ProjectData(), t.IssueData(it, body), t.Statuses(), w.Info)
}

// Request renders the dispatch request for an item.
func (w *Worker) Request(ctx context.Context, src *Source, it tracker.Item) (dispatch.Request, error) {
	body, err := src.Tracker.Body(ctx, it)
	if err != nil {
		return dispatch.Request{}, fmt.Errorf("loading issue body: %w", err)
	}
	data := w.data(src, it, body)
	text, err := prompt.Render("prompt", src.Settings.Prompt, data)
	if err != nil {
		return dispatch.Request{}, err
	}
	resume, err := prompt.Render("resume_prompt", src.Settings.ResumePrompt, data)
	if err != nil {
		return dispatch.Request{}, err
	}
	title, err := renderTitle(src, data)
	if err != nil {
		return dispatch.Request{}, err
	}
	branch, err := renderBranch(src, data)
	if err != nil {
		return dispatch.Request{}, err
	}
	return dispatch.Request{
		Data:         data,
		Prompt:       text,
		Title:        title,
		Branch:       branch,
		ResumePrompt: resume,
	}, nil
}

func renderTitle(src *Source, data prompt.Data) (string, error) {
	t, err := prompt.Render("title", src.Settings.Dispatcher.CLI.Title, data)
	return strings.TrimSpace(t), err
}

func renderBranch(src *Source, data prompt.Data) (string, error) {
	if src.Settings.Dispatcher.CLI.Branch == "" {
		return "", nil
	}
	b, err := prompt.Render("branch", src.Settings.Dispatcher.CLI.Branch, data)
	return strings.TrimSpace(b), err
}

// start claims an item (status -> in_progress), then dispatches a session:
// a new one, or the item's previous session continues. If dispatching fails,
// the status is reverted to ready. Once the session runs, the tracker's user
// is assigned. An item assigned to other users meanwhile fails with an
// *assignedError.
func (w *Worker) start(ctx context.Context, src *Source, it tracker.Item) error {
	assignees := it.Assignees
	if src.Settings.SkipOthers {
		// Someone may have assigned it since the poll.
		var err error
		if assignees, err = src.Tracker.Assignees(ctx, it); err != nil {
			return fmt.Errorf("loading assignees: %w", err)
		}
		if others := src.Others(assignees); len(others) > 0 {
			return &assignedError{others}
		}
	}
	req, err := w.Request(ctx, src, it)
	if err != nil {
		return err
	}
	if prev, ok := w.State.Previous(src.Name(), it.ID); ok && prev.Trackable && prev.Dispatcher == src.Dispatcher.Name() {
		req.Previous = prev.SessionID
	}
	// Finish pin + claim + dispatch + revert even if shutdown starts meanwhile.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()

	added, err := w.pin(ctx, src, it)
	if err != nil {
		return err
	}
	// A new item that does not start is free for other workers again.
	unpin := func() {
		if added {
			w.unpin(ctx, src, it)
		}
	}
	if err := src.Tracker.SetStatus(ctx, it, config.RoleInProgress); err != nil {
		unpin()
		return fmt.Errorf("claiming issue: %w", err)
	}
	claimed := it
	claimed.Status = src.Tracker.Statuses().Names[config.RoleInProgress]
	claim := &state.Claim{
		ItemID:     it.ID,
		Tracker:    src.Name(),
		IssueRef:   it.Ref,
		URL:        it.URL,
		Dispatcher: src.Dispatcher.Name(),
		ClaimedAt:  w.now(),
	}
	if err := w.State.Put(claim); err != nil {
		w.revert(ctx, src, claimed)
		unpin()
		return fmt.Errorf("saving state: %w", err)
	}
	sess, err := src.Dispatcher.Dispatch(ctx, req)
	if err != nil {
		w.revert(ctx, src, claimed)
		unpin()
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
	attrs := []any{"tracker", src.Name(), "issue", claim.IssueRef, "title", it.Title, "dispatcher", src.Dispatcher.Name(), "session", sess.ID}
	if sess.Note != "" {
		attrs = append(attrs, "note", sess.Note)
	}
	if src.Settings.Assign && w.assign(ctx, src, it, assignees) {
		attrs = append(attrs, "assigned_to", src.Tracker.Me().String())
	}
	msg := "session started"
	if sess.Resumed {
		msg = "session resumed"
	}
	w.Log.Info(msg, attrs...)
	return nil
}

// assign makes the tracker's user an assignee of an item whose session
// started, unless it is one of the item's assignees already. It reports
// whether it assigned the user. A failure is logged only: the session runs.
func (w *Worker) assign(ctx context.Context, src *Source, it tracker.Item, assignees []tracker.User) bool {
	me := src.Tracker.Me()
	if slices.ContainsFunc(assignees, me.Is) {
		return false
	}
	err := src.Tracker.Assign(ctx, it)
	if err == nil {
		// GitHub may skip a user who cannot be assigned, and acli does not
		// report every refusal (see jira.ACLI.Transition); read it back.
		if assignees, err = src.Tracker.Assignees(ctx, it); err == nil && !slices.ContainsFunc(assignees, me.Is) {
			err = errors.New("the tracker did not take the assignment; can the user be assigned to it?")
		}
	}
	if err != nil {
		w.Log.Warn("could not assign the issue; the session runs anyway", "issue", it.Ref, "user", me.String(), "err", err)
		return false
	}
	return true
}

// pinnedError means that the item is pinned to another worker.
type pinnedError struct{ worker string }

func (e *pinnedError) Error() string { return "pinned to worker " + e.worker }

// assignedError means that the item is assigned to other users.
type assignedError struct{ users []tracker.User }

func (e *assignedError) Error() string { return "assigned to " + tracker.Names(e.users) }

// pins returns the worker ids in the pin labels among labels.
func pins(labels []string) []string {
	var ids []string
	for _, l := range labels {
		if id, ok := strings.CutPrefix(strings.ToLower(l), PinPrefix); ok && id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// PinnedTo returns the worker an item is pinned to if that is not this
// worker, or "".
func (w *Worker) PinnedTo(it tracker.Item) string {
	ids := pins(it.Labels)
	if len(ids) == 0 || slices.Contains(ids, w.ID) {
		return ""
	}
	return slices.Min(ids)
}

// pin pins an item to this worker before it starts. An item without a pin
// gets this worker's label; after ClaimDelay the labels are read again, and
// if another worker pinned the item meanwhile, the smaller worker id wins and
// the other one removes its label. added reports whether this call added the
// label. An item pinned to another worker fails with a *pinnedError.
//
// ponytail: labels have no compare-and-swap. This is safe as long as no
// worker takes longer than ClaimDelay from loading the labels to adding its
// own (Fischer's mutual exclusion); a tracker call that hangs longer can
// still let two workers start the same item.
func (w *Worker) pin(ctx context.Context, src *Source, it tracker.Item) (added bool, err error) {
	own := PinPrefix + w.ID
	labels, err := src.Tracker.Labels(ctx, it)
	if err != nil {
		return false, fmt.Errorf("loading labels: %w", err)
	}
	if !slices.Contains(pins(labels), w.ID) {
		if ids := pins(labels); len(ids) > 0 {
			return false, &pinnedError{slices.Min(ids)}
		}
		if err := src.Tracker.AddLabel(ctx, it, own); err != nil {
			return false, fmt.Errorf("adding label %s: %w", own, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(w.ClaimDelay):
		}
		if labels, err = src.Tracker.Labels(ctx, it); err != nil {
			w.unpin(ctx, src, it)
			return false, fmt.Errorf("loading labels: %w", err)
		}
		if !slices.Contains(pins(labels), w.ID) {
			return false, fmt.Errorf("label %s was not added", own)
		}
		added = true
	}
	if first := slices.Min(pins(labels)); first != w.ID {
		w.unpin(ctx, src, it)
		return false, &pinnedError{first}
	}
	return added, nil
}

func (w *Worker) unpin(ctx context.Context, src *Source, it tracker.Item) {
	// The claim's context may have run out by now; the label must still go.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	label := PinPrefix + w.ID
	if err := src.Tracker.RemoveLabel(ctx, it, label); err != nil {
		w.Log.Error("could not remove the pin label; remove it on the board", "issue", it.Ref, "label", label, "err", err)
	}
}

func (w *Worker) revert(ctx context.Context, src *Source, it tracker.Item) {
	if err := src.Tracker.SetStatus(ctx, it, config.RoleReady); err != nil {
		w.Log.Error("could not revert status to ready; fix it on the board", "issue", it.Ref, "err", err)
		return
	}
	w.Log.Warn("reverted status to ready", "issue", it.Ref)
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

func hasAll(it tracker.Item, labels []string) bool {
	for _, l := range labels {
		if !it.HasLabel(l) {
			return false
		}
	}
	return true
}

func hasAny(it tracker.Item, labels []string) bool {
	for _, l := range labels {
		if it.HasLabel(l) {
			return true
		}
	}
	return false
}
