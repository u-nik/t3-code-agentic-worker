package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
)

func request() Request {
	return Request{
		Prompt: "do it",
		Title:  "#1 Thing",
		Branch: "feature/1-thing",
		Data:   prompt.Data{"issue": map[string]any{"number": 1, "title": "Thing"}},
	}
}

type call struct {
	stdin string
	name  string
	args  []string
}

func fakeRun(calls *[]call, out string, err error) func(context.Context, string, string, ...string) ([]byte, error) {
	return func(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, call{stdin, name, args})
		return []byte(out), err
	}
}

func TestCLIDispatch(t *testing.T) {
	var calls []call
	c := NewCLI(CLI{
		Command: "t3", Project: "/repo", Provider: "claudeAgent", Model: "claude-opus-5-5",
		Options: map[string]string{"effort": "high", "fastMode": "false"}, Worktree: "main", Timeout: time.Second,
	})
	c.Run = fakeRun(&calls, "some log line\n{\"threadId\":\"th-1\",\"runId\":\"r-1\"}\n", nil)
	sess, err := c.Dispatch(context.Background(), request())
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID != "th-1" || !sess.Trackable {
		t.Errorf("session = %+v", sess)
	}
	want := []string{"thread", "start", "--json", "--title", "#1 Thing", "--provider", "claudeAgent", "--model", "claude-opus-5-5",
		"--option", "effort=high", "--option", "fastMode=false", "--worktree", "main", "--branch", "feature/1-thing", "/repo", "-"}
	if !reflect.DeepEqual(calls[0].args, want) {
		t.Errorf("args =\n%v\nwant\n%v", calls[0].args, want)
	}
	if calls[0].stdin != "do it" {
		t.Errorf("prompt must go to stdin, got %q", calls[0].stdin)
	}

	c.Run = fakeRun(&calls, "", errors.New("exit status 1: server not running"))
	if _, err := c.Dispatch(context.Background(), request()); err == nil || !strings.Contains(err.Error(), "server not running") {
		t.Errorf("got %v", err)
	}
	c.Run = fakeRun(&calls, "not json", nil)
	if _, err := c.Dispatch(context.Background(), request()); err == nil {
		t.Error("expected error for unexpected output")
	}
}

func TestCLISessionState(t *testing.T) {
	cases := map[string]bool{
		`{"thread":{"status":"running","pendingRequestCount":0}}`:   true,
		`{"thread":{"status":"waiting","pendingRequestCount":1}}`:   true,
		`{"thread":{"status":"completed","pendingRequestCount":0}}`: false,
		`{"thread":{"status":"failed","pendingRequestCount":0}}`:    false,
		`{"thread":{"status":"idle","pendingRequestCount":1}}`:      true,
	}
	for out, active := range cases {
		var calls []call
		c := NewCLI(CLI{Command: "t3", BaseDir: "/b", Timeout: time.Second})
		c.Run = fakeRun(&calls, out, nil)
		st, err := c.SessionState(context.Background(), "th-1")
		if err != nil {
			t.Fatal(err)
		}
		if st.Active != active {
			t.Errorf("%s: active = %v", out, st.Active)
		}
		want := []string{"thread", "show", "--json", "--messages", "1", "--base-dir", "/b", "th-1"}
		if !reflect.DeepEqual(calls[0].args, want) {
			t.Errorf("args = %v", calls[0].args)
		}
	}
}

func TestCLISessionLimited(t *testing.T) {
	cases := map[string]bool{
		`{"thread":{"status":"failed"},"error":"Claude API rate limit reached. Try again later."}`: true,
		`{"thread":{"status":"failed"},"error":"You've hit your usage limit."}`:                    true,
		`{"thread":{"status":"failed"},"error":"exit status 1"}`:                                   false,
		`{"thread":{"status":"completed"},"error":null}`:                                           false,
	}
	for out, limited := range cases {
		var calls []call
		c := NewCLI(CLI{Command: "t3", Timeout: time.Second})
		c.Run = fakeRun(&calls, out, nil)
		st, err := c.SessionState(context.Background(), "th-1")
		if err != nil {
			t.Fatal(err)
		}
		if st.Limited != limited || st.Active {
			t.Errorf("%s: limited = %v, active = %v", out, st.Limited, st.Active)
		}
	}
}

func TestResolveCommand(t *testing.T) {
	home := t.TempDir()
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	t.Setenv("HOME", empty)
	t.Setenv("USERPROFILE", empty)
	t.Setenv("T3CODE_HOME", home)
	if _, err := ResolveCommand("t3"); err == nil {
		t.Fatal("expected error when t3 is nowhere")
	}
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(home, "bin", "t3")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveCommand("t3")
	if err != nil || got != launcher {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := ResolveCommand("definitely-not-a-command-t3aw"); err == nil {
		t.Error("unknown command must fail")
	}
}

func TestCLIConfigErrors(t *testing.T) {
	cases := map[string]bool{
		"exit status 1: Pass modelSelection: the project has no default model. orchestrator_capabilities lists providers and models.": true,
		"exit status 1: No T3 Code project matches '/x'. Pass a project id or a path inside a project.":                               true,
		"exit status 1: server not running": false,
	}
	for msg, isConfig := range cases {
		var calls []call
		c := NewCLI(CLI{Command: "t3", Project: "/repo", Timeout: time.Second})
		c.Run = fakeRun(&calls, "", errors.New(msg))
		_, err := c.Dispatch(context.Background(), request())
		if IsConfigError(err) != isConfig {
			t.Errorf("%q: IsConfigError = %v", msg, !isConfig)
		}
		if isConfig && !strings.Contains(err.Error(), "hint:") {
			t.Errorf("%q: missing hint in %q", msg, err)
		}
	}
	c := NewCLI(CLI{Command: "definitely-not-a-command-t3aw", Project: "/repo", Timeout: time.Second})
	if _, err := c.Dispatch(context.Background(), request()); !IsConfigError(err) {
		t.Errorf("missing command must be a config error, got %v", err)
	}
}

// scriptedT3 answers t3 subcommands (start, send, show <id>, list) from a map
// and records every call.
type scriptedT3 struct {
	calls   []call
	results map[string]struct {
		out string
		err error
	}
}

func (s *scriptedT3) on(key, out string, err error) {
	if s.results == nil {
		s.results = map[string]struct {
			out string
			err error
		}{}
	}
	s.results[key] = struct {
		out string
		err error
	}{out, err}
}

func (s *scriptedT3) run(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, call{stdin, name, args})
	key := args[1]
	switch key {
	case "show", "settle":
		key += " " + args[len(args)-1]
	case "send":
		key += " " + args[len(args)-2] // the id comes before "-"
	case "start":
		if !slices.Contains(args, "--branch") {
			key = "start-generated"
		}
	}
	r, ok := s.results[key]
	if !ok {
		return nil, fmt.Errorf("unexpected call %v", args)
	}
	return []byte(r.out), r.err
}

func (s *scriptedT3) subcommands() []string {
	var out []string
	for _, c := range s.calls {
		out = append(out, c.args[1])
	}
	return out
}

func resumeRequest(previous string) Request {
	req := request()
	req.ResumePrompt = "continue"
	req.Previous = previous
	return req
}

func newScriptedCLI(s *scriptedT3) *CLI {
	c := NewCLI(CLI{Command: "t3", Project: "/repo", Worktree: "origin/main", Timeout: time.Second})
	c.Run = s.run
	return c
}

const branchExists = `exit status 1: Branch "feature/1-thing" already exists in project "repo". No thread was created. Pass a branch name that does not exist yet, or omit branch to get a generated name.`

func TestCLISettle(t *testing.T) {
	const idle, gone = `{"thread":{"status":"completed"}}`, "exit status 1: Thread th-1 is no longer available."
	for name, tc := range map[string]struct {
		show      string
		showErr   error
		settleErr error
		want      error
		calls     []string
	}{
		"idle":            {show: idle, calls: []string{"show", "settle"}},
		"running":         {show: `{"thread":{"status":"running"}}`, want: ErrSessionActive, calls: []string{"show"}},
		"open question":   {show: `{"thread":{"status":"completed","pendingRequestCount":1}}`, want: ErrSessionActive, calls: []string{"show"}},
		"archived":        {show: `{"thread":{"status":"completed","archived":true}}`, calls: []string{"show"}},
		"deleted":         {showErr: errors.New(gone), calls: []string{"show"}},
		"deleted between": {show: idle, settleErr: errors.New("exit status 1: The thread was not found. Thread ids belong to one environment"), calls: []string{"show", "settle"}},
		"old t3":          {show: idle, settleErr: errors.New("exit status 1: ERROR\n  Unknown subcommand \"settle\" for \"t3 thread\""), want: ErrSettleUnsupported, calls: []string{"show", "settle"}},
	} {
		s := &scriptedT3{}
		s.on("show th-1", tc.show, tc.showErr)
		s.on("settle th-1", `{"threadId":"th-1","settled":true}`, tc.settleErr)
		c := newScriptedCLI(s)
		c.BaseDir = "/data"
		if err := c.Settle(context.Background(), "th-1"); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
		if got := s.subcommands(); !reflect.DeepEqual(got, tc.calls) {
			t.Errorf("%s: calls = %v, want %v", name, got, tc.calls)
		}
		if last := s.calls[len(s.calls)-1].args; last[1] == "settle" && !reflect.DeepEqual(last, []string{"thread", "settle", "--json", "--base-dir", "/data", "th-1"}) {
			t.Errorf("%s: args = %v", name, last)
		}
	}
	s := &scriptedT3{}
	s.on("show th-1", idle, nil)
	s.on("settle th-1", "", errors.New("exit status 1: could not reach the T3 Code server"))
	if err := newScriptedCLI(s).Settle(context.Background(), "th-1"); err == nil {
		t.Error("another failure must be returned")
	}
}

func TestCLIResumesPreviousThread(t *testing.T) {
	s := &scriptedT3{}
	s.on("show th-old", `{"thread":{"status":"completed","archived":false,"branch":"feature/1-thing"}}`, nil)
	s.on("send th-old", `{"delivery":"sent","runId":"r-2"}`, nil)
	sess, err := newScriptedCLI(s).Dispatch(context.Background(), resumeRequest("th-old"))
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID != "th-old" || !sess.Resumed || !sess.Trackable {
		t.Errorf("session = %+v", sess)
	}
	if got := s.subcommands(); !reflect.DeepEqual(got, []string{"show", "send"}) {
		t.Fatalf("calls = %v", got)
	}
	if send := s.calls[1]; send.stdin != "continue" || !reflect.DeepEqual(send.args, []string{"thread", "send", "--json", "th-old", "-"}) {
		t.Errorf("send = %+v", send)
	}
}

func TestCLIStartsNewThreadWhenPreviousIsGone(t *testing.T) {
	for name, show := range map[string]struct {
		out string
		err error
	}{
		"deleted":  {"", errors.New("exit status 1: Thread th-old is no longer available. Thread ids belong to one environment")},
		"archived": {`{"thread":{"status":"completed","archived":true}}`, nil},
	} {
		s := &scriptedT3{}
		s.on("show th-old", show.out, show.err)
		s.on("start", `{"threadId":"th-new"}`, nil)
		sess, err := newScriptedCLI(s).Dispatch(context.Background(), resumeRequest("th-old"))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sess.ID != "th-new" || sess.Resumed {
			t.Errorf("%s: session = %+v", name, sess)
		}
		if s.calls[len(s.calls)-1].stdin != "do it" {
			t.Errorf("%s: a new thread must get the full prompt", name)
		}
	}
}

func TestCLIResumeFailureIsReturned(t *testing.T) {
	s := &scriptedT3{}
	s.on("show th-old", "", errors.New("exit status 1: could not reach the T3 Code server"))
	_, err := newScriptedCLI(s).Dispatch(context.Background(), resumeRequest("th-old"))
	if err == nil || !strings.Contains(err.Error(), "could not reach") {
		t.Fatalf("got %v", err)
	}
	if got := s.subcommands(); !reflect.DeepEqual(got, []string{"show"}) {
		t.Errorf("must not start a second thread while the first may still exist, calls = %v", got)
	}
}

func TestCLIBranchExistsContinuesThreadOnBranch(t *testing.T) {
	s := &scriptedT3{}
	s.on("start", "", errors.New(branchExists))
	s.on("list", `[{"threadId":"th-other","title":"Something else"},{"threadId":"th-arch","title":"#1 Thing"},{"threadId":"th-1","title":"#1 Thing"}]`, nil)
	s.on("show th-arch", `{"thread":{"status":"completed","archived":true,"branch":"feature/1-thing"}}`, nil)
	s.on("show th-1", `{"thread":{"status":"completed","archived":false,"branch":"feature/1-thing"}}`, nil)
	s.on("send th-1", `{"delivery":"sent"}`, nil)
	sess, err := newScriptedCLI(s).Dispatch(context.Background(), resumeRequest(""))
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID != "th-1" || !sess.Resumed || !strings.Contains(sess.Note, "already exists") {
		t.Errorf("session = %+v", sess)
	}
	want := []string{"start", "list", "show", "show", "show", "send"}
	if got := s.subcommands(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if list := s.calls[1].args; !reflect.DeepEqual(list, []string{"thread", "list", "--json", "--project", "/repo"}) {
		t.Errorf("list args = %v", list)
	}
}

func TestCLIBranchExistsWithoutThreadStartsOnGeneratedBranch(t *testing.T) {
	s := &scriptedT3{}
	s.on("start", "", errors.New(branchExists))
	s.on("list", `[]`, nil)
	s.on("start-generated", `{"threadId":"th-new"}`, nil)
	sess, err := newScriptedCLI(s).Dispatch(context.Background(), resumeRequest(""))
	if err != nil {
		t.Fatal(err)
	}
	if sess.ID != "th-new" || sess.Resumed || !strings.Contains(sess.Note, "T3 Code named the new branch") {
		t.Errorf("session = %+v", sess)
	}
	retry := s.calls[len(s.calls)-1]
	if slices.Contains(retry.args, "--branch") || !slices.Contains(retry.args, "--worktree") || retry.stdin != "do it" {
		t.Errorf("retry = %+v", retry)
	}
}
