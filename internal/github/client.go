// Package github talks to the GitHub GraphQL API for Projects (v2).
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

// Client is a minimal GitHub GraphQL client.
type Client struct {
	endpoint string
	token    string
	// refresh returns the current token after the host refused the one in use
	// (nil: the token never changes). Tokens of the gh CLI can expire within
	// hours, and gh replaces them.
	refresh   func(ctx context.Context) (string, error)
	userAgent string
	http      *http.Client
	// noDependencies is set when the host does not know issue dependencies.
	noDependencies atomic.Bool
}

// transport pings idle HTTP/2 connections. Without that, a connection that
// died silently (sleep, changed network) fails every request with a timeout
// until the TCP keepalive gives up minutes later.
var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 15 * time.Second}
	return t
}()

// NewClient creates a client for the given GraphQL endpoint.
func NewClient(endpoint, token, userAgent string) *Client {
	return &Client{
		endpoint:  endpoint,
		token:     token,
		userAgent: userAgent,
		http:      &http.Client{Timeout: 30 * time.Second, Transport: transport},
	}
}

// GraphQLEndpoint returns the GraphQL URL for a GitHub host.
func GraphQLEndpoint(host, override string) string {
	if override != "" {
		return override
	}
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://"), "/")
	switch {
	case host == "" || host == "github.com":
		return "https://api.github.com/graphql"
	case strings.HasSuffix(host, ".ghe.com"):
		return "https://api." + host + "/graphql"
	default:
		return "https://" + host + "/api/graphql"
	}
}

// ResolveToken finds a token in the environment or via `gh auth token`.
func ResolveToken(ctx context.Context, host, tokenEnv string) (string, error) {
	envs := []string{"GITHUB_TOKEN", "GH_TOKEN"}
	if tokenEnv != "" {
		envs = []string{tokenEnv}
	}
	for _, name := range envs {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v, nil
		}
	}
	if host == "" {
		host = "github.com"
	}
	// gh refreshes an expiring token here. Killing it halfway can lose the
	// login, so a shutdown does not interrupt it and the timeout is generous.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", host)
	detach(cmd)
	out, err := cmd.Output()
	if err == nil {
		if tok := strings.TrimSpace(string(out)); tok != "" {
			return tok, nil
		}
	}
	return "", fmt.Errorf("no GitHub token found: set $%s or log in with `gh auth login -h %s -s project`", strings.Join(envs, " / $"), host)
}

type gqlRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type gqlError struct {
	Type       string `json:"type"`
	Message    string `json:"message"`
	Path       []any  `json:"path"`
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

// Error is returned for GraphQL-level errors.
type Error struct {
	Errors []gqlError
}

func (e *Error) Error() string {
	msgs := make([]string, 0, len(e.Errors))
	for _, x := range e.Errors {
		msgs = append(msgs, x.Message)
	}
	return "github graphql: " + strings.Join(msgs, "; ")
}

// IsNotFound reports whether the error is a GraphQL NOT_FOUND error.
func IsNotFound(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	for _, x := range e.Errors {
		if x.Type == "NOT_FOUND" {
			return true
		}
	}
	return false
}

// Do runs a GraphQL query and decodes data into out.
func (c *Client) Do(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(gqlRequest{Query: query, Variables: vars})
	if err != nil {
		return err
	}
	status, raw, err := c.post(ctx, body)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized && c.refresh != nil {
		token, err := c.refresh(ctx)
		if err != nil {
			return fmt.Errorf("github graphql: HTTP %d, and there is no new token: %w", status, err)
		}
		if token != c.token {
			c.token = token
			if status, raw, err = c.post(ctx, body); err != nil {
				return err
			}
		}
	}
	if status != http.StatusOK {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		hint := ""
		if status == http.StatusUnauthorized {
			hint = " (check the token)"
		}
		return fmt.Errorf("github graphql: HTTP %d%s: %s", status, hint, msg)
	}
	var gr gqlResponse
	if err := json.Unmarshal(raw, &gr); err != nil {
		return fmt.Errorf("github graphql: decoding response: %w", err)
	}
	// Decode partial data even when errors are present so callers can decide
	// whether the errors are fatal.
	if out != nil && len(gr.Data) > 0 && string(gr.Data) != "null" {
		if err := json.Unmarshal(gr.Data, out); err != nil {
			return fmt.Errorf("github graphql: decoding data: %w", err)
		}
	}
	if len(gr.Errors) > 0 {
		return &Error{Errors: gr.Errors}
	}
	return nil
}

// post sends one request and returns the HTTP status and the response body.
func (c *Client) post(ctx context.Context, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "bearer "+c.token)
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("github graphql: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("github graphql: reading response: %w", err)
	}
	return resp.StatusCode, raw, nil
}

// onlyErrorsUnder reports whether every error points into the given field,
// e.g. "content": an issue in a repository the token cannot read.
func onlyErrorsUnder(err error, field string) bool {
	var e *Error
	if !errors.As(err, &e) || len(e.Errors) == 0 {
		return false
	}
	for _, x := range e.Errors {
		found := false
		for _, p := range x.Path {
			if s, ok := p.(string); ok && s == field {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// isUndefinedField reports whether the server does not know a field of the
// query, e.g. a GitHub Enterprise Server version without that feature.
func isUndefinedField(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	for _, x := range e.Errors {
		if x.Extensions.Code == "undefinedField" {
			return true
		}
	}
	return false
}
