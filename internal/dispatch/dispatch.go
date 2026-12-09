// Package dispatch starts T3 Code sessions.
package dispatch

import (
	"context"

	"github.com/u-nik/t3-code-agentic-worker/internal/prompt"
)

// Request describes one session to start.
type Request struct {
	DispatchID string
	Data       prompt.Data
	Prompt     string
	Title      string
	Branch     string
}

// Session identifies a started session.
type Session struct {
	// ID is the T3 thread id (cli) or the webhook delivery id (webhook).
	ID string
	// Trackable is true when the session's state can be polled.
	Trackable bool
	// Note is an optional human-readable remark (e.g. a duplicate delivery).
	Note string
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
}

// Tracker reports the state of sessions it started.
type Tracker interface {
	SessionState(ctx context.Context, id string) (SessionState, error)
}
