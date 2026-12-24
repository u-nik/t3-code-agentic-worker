package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// CLI starts sessions with `t3 thread start` and tracks them with
// `t3 thread show`.
type CLI struct {
	Command  string
	BaseDir  string
	Project  string
	Provider string
	Model    string
	Options  map[string]string
	Worktree string
	Timeout  time.Duration

	// Run executes the command (default: os/exec); tests replace it.
	Run func(ctx context.Context, stdin string, name string, args ...string) ([]byte, error)
}

// NewCLI creates a CLI dispatcher.
func NewCLI(c CLI) *CLI {
	if c.Run == nil {
		c.Run = runCommand
	}
	return &c
}

// Name implements Dispatcher.
func (c *CLI) Name() string { return "cli" }

// ResolveCommand finds the t3 executable. A bare "t3" that is not on PATH
// falls back to T3 Code's default launcher location (~/.t3/bin/t3, or
// $T3CODE_HOME/bin/t3).
func ResolveCommand(command string) (string, error) {
	if p, err := exec.LookPath(command); err == nil {
		return p, nil
	}
	if command == "t3" {
		var dirs []string
		if h := os.Getenv("T3CODE_HOME"); h != "" {
			dirs = append(dirs, filepath.Join(h, "bin"))
		}
		if home, err := os.UserHomeDir(); err == nil {
			dirs = append(dirs, filepath.Join(home, ".t3", "bin"))
		}
		for _, d := range dirs {
			for _, name := range []string{"t3", "t3.cmd", "t3.exe"} {
				p := filepath.Join(d, name)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					return p, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%q not found on PATH or in ~/.t3/bin; set dispatcher.cli.command to the full path of the t3 CLI", command)
}

// StartArgs returns the arguments for `t3 thread start`.
func (c *CLI) StartArgs(req Request) []string {
	args := []string{"thread", "start", "--json"}
	if c.BaseDir != "" {
		args = append(args, "--base-dir", c.BaseDir)
	}
	if req.Title != "" {
		args = append(args, "--title", req.Title)
	}
	if c.Provider != "" {
		args = append(args, "--provider", c.Provider, "--model", c.Model)
		keys := make([]string, 0, len(c.Options))
		for k := range c.Options {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--option", k+"="+c.Options[k])
		}
	}
	if c.Worktree != "" {
		args = append(args, "--worktree", c.Worktree)
		if req.Branch != "" {
			args = append(args, "--branch", req.Branch)
		}
	}
	return append(args, c.Project, "-")
}

// Dispatch implements Dispatcher. An issue with a previous session continues
// in that thread. Otherwise a new thread starts; if its branch already exists,
// the thread that works on that branch continues, and without one the new
// thread gets a branch named by T3 Code.
func (c *CLI) Dispatch(ctx context.Context, req Request) (Session, error) {
	canResume := strings.TrimSpace(req.ResumePrompt) != ""
	if canResume && req.Previous != "" {
		sess, err := c.resume(ctx, req.Previous, req)
		if !errors.Is(err, errThreadGone) {
			return sess, err
		}
	}
	sess, err := c.start(ctx, req)
	if err == nil || req.Branch == "" || c.Worktree == "" || !isBranchExists(err) {
		return sess, err
	}
	if canResume {
		if id := c.findThread(ctx, req); id != "" {
			sess, err := c.resume(ctx, id, req)
			if err == nil {
				sess.Note = fmt.Sprintf("branch %q already exists, continued the thread that works on it", req.Branch)
			}
			if !errors.Is(err, errThreadGone) {
				return sess, err
			}
		}
	}
	retry := req
	retry.Branch = ""
	sess, err = c.start(ctx, retry)
	if err == nil {
		sess.Note = fmt.Sprintf("branch %q already exists and no thread works on it, T3 Code named the new branch", req.Branch)
	}
	return sess, err
}

func (c *CLI) start(ctx context.Context, req Request) (Session, error) {
	out, err := c.t3(ctx, req.Prompt, c.StartArgs(req)...)
	if err != nil {
		return Session{}, classifyCLIError(fmt.Errorf("%s thread start: %w", c.Command, err))
	}
	var res struct {
		ThreadID string `json:"threadId"`
	}
	if err := json.Unmarshal(lastJSON(out), &res); err != nil || res.ThreadID == "" {
		return Session{}, fmt.Errorf("%s thread start: unexpected output: %s", c.Command, truncate(string(out), 300))
	}
	return Session{ID: res.ThreadID, Trackable: true}, nil
}

// errThreadGone means a thread was deleted or archived and cannot continue.
var errThreadGone = errors.New("thread no longer available")

// resume sends the resume prompt to an existing thread. A busy thread gets
// it as its next turn.
func (c *CLI) resume(ctx context.Context, id string, req Request) (Session, error) {
	th, err := c.show(ctx, id)
	if err != nil {
		return Session{}, err
	}
	if th.Archived {
		return Session{}, errThreadGone
	}
	args := []string{"thread", "send", "--json"}
	if c.BaseDir != "" {
		args = append(args, "--base-dir", c.BaseDir)
	}
	args = append(args, id, "-")
	if _, err := c.t3(ctx, req.ResumePrompt, args...); err != nil {
		if isThreadGone(err, id) {
			return Session{}, errThreadGone
		}
		return Session{}, fmt.Errorf("%s thread send: %w", c.Command, err)
	}
	return Session{ID: id, Trackable: true, Resumed: true}, nil
}

// findThread returns the newest thread of the project that has the request's
// title and works on its branch, or "".
func (c *CLI) findThread(ctx context.Context, req Request) string {
	if req.Title == "" {
		return ""
	}
	args := []string{"thread", "list", "--json"}
	if c.BaseDir != "" {
		args = append(args, "--base-dir", c.BaseDir)
	}
	args = append(args, "--project", c.Project)
	out, err := c.t3(ctx, "", args...)
	if err != nil {
		return ""
	}
	var threads []struct {
		ThreadID string `json:"threadId"`
		Title    string `json:"title"`
	}
	if json.Unmarshal(lastJSON(out), &threads) != nil {
		return ""
	}
	for _, t := range threads {
		if t.Title != req.Title {
			continue
		}
		if th, err := c.show(ctx, t.ThreadID); err == nil && !th.Archived && th.Branch == req.Branch {
			return t.ThreadID
		}
	}
	return ""
}

// isBranchExists reports whether `t3 thread start` refused the branch name
// because the branch exists, typically from an earlier session of the issue.
func isBranchExists(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "branch") && strings.Contains(msg, "already exists")
}

// isThreadGone reports whether t3 does not know the thread (any more).
func isThreadGone(err error, id string) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, strings.ToLower("thread "+id+" ")) &&
		(strings.Contains(msg, "no longer available") || strings.Contains(msg, "was not found"))
}

// classifyCLIError marks failures of `t3 thread start` that no retry can fix.
func classifyCLIError(err error) error {
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return &ConfigError{Err: err, Hint: "set dispatcher.cli.command to the full path of the t3 CLI"}
	case strings.Contains(msg, "no default model"):
		return &ConfigError{Err: err, Hint: "the T3 project has no default model: set dispatcher.cli.provider and dispatcher.cli.model in agentic-worker.yaml (see `t3 thread list --json` for the provider ids in use)"}
	case strings.Contains(msg, "no t3 code project matches"):
		return &ConfigError{Err: err, Hint: "add the repository as a project in T3 Code, or set dispatcher.cli.project to a T3 project id or a folder inside a T3 project"}
	}
	return err
}

// activeStatuses are thread states that still occupy a slot. "waiting"
// means the agent waits for an answer in the thread, or for a background
// task it awaits, such as T3 Code's watch of its pull request.
var activeStatuses = map[string]bool{
	"preparing": true, "queued": true, "pending": true, "starting": true,
	"running": true, "waiting": true,
}

// thread is the part of `t3 thread show --json` t3aw uses.
type thread struct {
	Status              string `json:"status"`
	PendingRequestCount int    `json:"pendingRequestCount"`
	Archived            bool   `json:"archived"`
	Branch              string `json:"branch"`
	// Error is the latest run's error, from the top level of the output.
	Error string `json:"-"`
}

func (t thread) active() bool { return activeStatuses[t.Status] || t.PendingRequestCount > 0 }

// limitError matches the error of a run that a usage or rate limit of its
// provider stopped, such as "Claude API rate limit reached. Try again later."
//
// ponytail: matches the message, as `t3 thread show --json` has no error
// class; use lastErrorClass once T3 exposes it (pingdotgg/t3code#35270).
var limitError = regexp.MustCompile(`(?i)rate.?limit|usage limit|hit your .*limit|quota|too many requests`)

func (c *CLI) show(ctx context.Context, id string) (thread, error) {
	args := []string{"thread", "show", "--json", "--messages", "1"}
	if c.BaseDir != "" {
		args = append(args, "--base-dir", c.BaseDir)
	}
	args = append(args, id)
	out, err := c.t3(ctx, "", args...)
	if err != nil {
		if isThreadGone(err, id) {
			return thread{}, fmt.Errorf("%s thread show: %w: %w", c.Command, errThreadGone, err)
		}
		return thread{}, fmt.Errorf("%s thread show: %w", c.Command, err)
	}
	var res struct {
		Thread thread `json:"thread"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(lastJSON(out), &res); err != nil || res.Thread.Status == "" {
		return thread{}, fmt.Errorf("%s thread show: unexpected output: %s", c.Command, truncate(string(out), 300))
	}
	res.Thread.Error = res.Error
	return res.Thread, nil
}

// SessionState implements SessionTracker.
func (c *CLI) SessionState(ctx context.Context, id string) (SessionState, error) {
	th, err := c.show(ctx, id)
	if err != nil {
		return SessionState{}, err
	}
	return SessionState{
		Status:  th.Status,
		Active:  th.active(),
		Limited: limitError.MatchString(th.Error),
		Error:   th.Error,
	}, nil
}

// Settle implements SessionTracker.
func (c *CLI) Settle(ctx context.Context, id string) error {
	th, err := c.show(ctx, id)
	if errors.Is(err, errThreadGone) || err == nil && th.Archived {
		return nil
	}
	if err != nil {
		return err
	}
	if th.active() {
		return ErrSessionActive
	}
	args := []string{"thread", "settle", "--json"}
	if c.BaseDir != "" {
		args = append(args, "--base-dir", c.BaseDir)
	}
	if _, err := c.t3(ctx, "", append(args, id)...); err != nil {
		msg := strings.ToLower(err.Error())
		switch {
		case strings.Contains(msg, "unknown subcommand"):
			return ErrSettleUnsupported
		case isThreadGone(err, id) || strings.Contains(msg, "the thread was not found"):
			return nil
		}
		return fmt.Errorf("%s thread settle: %w", c.Command, err)
	}
	return nil
}

// t3 runs the t3 CLI with the configured timeout.
func (c *CLI) t3(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	return c.Run(ctx, stdin, c.Command, args...)
}

func runCommand(ctx context.Context, stdin string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("%w: %s", err, truncate(msg, 500))
	}
	return stdout.Bytes(), nil
}

// lastJSON returns the JSON document in out, skipping any log lines printed
// before it.
func lastJSON(out []byte) []byte {
	s := bytes.TrimSpace(out)
	if i := bytes.IndexAny(s, "{["); i > 0 {
		return s[i:]
	}
	return s
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
