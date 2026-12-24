// Package dispatch starts T3 Code sessions.
package dispatch

import (
	"context"
	"errors"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
)

// Request describes one session to start.
type Request struct {
	Data   prompt.Data
	Prompt string
	Title  string
	Branch string
	// ResumePrompt is sent instead of Prompt when the issue continues in an
	// earlier session.
	ResumePrompt string
	// Previous is the id of the issue's last session, if t3aw started one.
	// Dispatchers that can continue a session send ResumePrompt to it instead
	// of starting a new one.
	Previous string
}

// Session identifies a started session.
type Session struct {
	// ID is the T3 thread id.
	ID string
	// Trackable is true when the session's state can be polled.
	Trackable bool
	// Note is an optional human-readable remark (e.g. a duplicate delivery).
	Note string
	// Resumed is true when an earlier session continues instead of a new one.
	Resumed bool
}

// Dispatcher starts sessions.
type Dispatcher interface {
	Name() string
	Dispatch(ctx context.Context, req Request) (Session, error)
}

// SessionState is the state of a tracked session.
type SessionState struct {
	Status string
	Active bool
	// Limited is true when the last run stopped at a usage or rate limit of
	// the session's provider.
	Limited bool
	// Error is the last run's error message, if it failed.
	Error string
}

// SessionTracker reports the state of sessions it started and settles them.
type SessionTracker interface {
	SessionState(ctx context.Context, id string) (SessionState, error)
	// Settle marks the thread of a session as done, so that it leaves T3
	// Code's active list. A message to the thread brings it back. Settling a
	// settled or deleted thread does nothing. It fails with ErrSessionActive
	// while the thread still works and with ErrSettleUnsupported if the t3
	// CLI is too old.
	Settle(ctx context.Context, id string) error
}

var (
	// ErrSessionActive means that a thread still works or waits for an answer.
	ErrSessionActive = errors.New("the thread is still active")
	// ErrSettleUnsupported means that the t3 CLI cannot settle threads.
	ErrSettleUnsupported = errors.New("the t3 CLI has no `thread settle` command")
)

// ConfigError is a dispatch failure caused by the configuration (or the T3
// Code setup). It fails the same way for every issue, so retrying is pointless.
type ConfigError struct {
	Err  error
	Hint string
}

func (e *ConfigError) Error() string {
	if e.Hint == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + "\nhint: " + e.Hint
}

func (e *ConfigError) Unwrap() error { return e.Err }

// IsConfigError reports whether err is a ConfigError.
func IsConfigError(err error) bool {
	var ce *ConfigError
	return errors.As(err, &ce)
}
