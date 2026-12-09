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

// Dispatch implements Dispatcher.
func (c *CLI) Dispatch(ctx context.Context, req Request) (Session, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	out, err := c.run(ctx, req.Prompt, c.Command, c.StartArgs(req)...)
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
