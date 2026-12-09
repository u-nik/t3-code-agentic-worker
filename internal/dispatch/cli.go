package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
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

	// run executes the command; replaced in tests.
	run func(ctx context.Context, stdin string, name string, args ...string) ([]byte, error)
}

// NewCLI creates a CLI dispatcher.
func NewCLI(c CLI) *CLI {
	if c.run == nil {
		c.run = runCommand
	}
	return &c
}

// Name implements Dispatcher.
func (c *CLI) Name() string { return "cli" }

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

// Dispatch implements Dispatcher.
func (c *CLI) Dispatch(ctx context.Context, req Request) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	out, err := c.run(ctx, req.Prompt, c.Command, c.StartArgs(req)...)
	if err != nil {
		return Session{}, fmt.Errorf("%s thread start: %w", c.Command, err)
	}
	var res struct {
		ThreadID string `json:"threadId"`
	}
	if err := json.Unmarshal(lastJSON(out), &res); err != nil || res.ThreadID == "" {
		return Session{}, fmt.Errorf("%s thread start: unexpected output: %s", c.Command, truncate(string(out), 300))
	}
	return Session{ID: res.ThreadID, Trackable: true}, nil
}

// activeStatuses are thread states that still occupy a slot. "waiting"
// means the agent waits for an answer in the thread.
var activeStatuses = map[string]bool{
	"preparing": true, "queued": true, "pending": true, "starting": true,
	"running": true, "waiting": true,
}

// SessionState implements Tracker.
func (c *CLI) SessionState(ctx context.Context, id string) (SessionState, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	args := []string{"thread", "show", "--json", "--messages", "1"}
	if c.BaseDir != "" {
		args = append(args, "--base-dir", c.BaseDir)
	}
	args = append(args, id)
	out, err := c.run(ctx, "", c.Command, args...)
	if err != nil {
		return SessionState{}, fmt.Errorf("%s thread show: %w", c.Command, err)
	}
	var res struct {
		Thread struct {
			Status              string `json:"status"`
			PendingRequestCount int    `json:"pendingRequestCount"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(lastJSON(out), &res); err != nil || res.Thread.Status == "" {
		return SessionState{}, fmt.Errorf("%s thread show: unexpected output: %s", c.Command, truncate(string(out), 300))
	}
	st := res.Thread.Status
	return SessionState{Status: st, Active: activeStatuses[st] || res.Thread.PendingRequestCount > 0}, nil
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
