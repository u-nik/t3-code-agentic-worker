// Package dispatch starts T3 Code sessions.
package dispatch

import (
	"context"
	"errors"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
)

// Request describes one session to start.
type Request struct {
	DispatchID string
	Data       prompt.Data
	Prompt     string
	Title      string
	Branch     string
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
	// ID is the T3 thread id (cli) or the webhook delivery id (webhook).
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

// SessionTracker reports the state of sessions it started.
type SessionTracker interface {
	SessionState(ctx context.Context, id string) (SessionState, error)
}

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
