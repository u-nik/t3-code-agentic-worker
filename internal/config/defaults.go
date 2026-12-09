package config

import (
	_ "embed"
	"strings"
)

//go:embed default_prompt.md
var defaultPrompt string

//go:embed example.yaml
var exampleHeader string

// DefaultPrompt is used when the config does not define a prompt.
var DefaultPrompt = lf(defaultPrompt)

// lf normalizes line endings, in case the embedded files were checked out
// with CRLF (Git on Windows).
func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// Example returns a commented example agentic-worker.yaml that includes the
// default prompt.
func Example() string {
	var b strings.Builder
	b.WriteString(lf(exampleHeader))
	b.WriteString("prompt: |\n")
	for _, line := range strings.Split(strings.TrimRight(DefaultPrompt, "\n"), "\n") {
		if line == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString("  ")
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}
