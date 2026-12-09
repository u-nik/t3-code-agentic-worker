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
var DefaultPrompt = defaultPrompt

// Example returns a commented example agentic-worker.yaml that includes the
// default prompt.
func Example() string {
	var b strings.Builder
	b.WriteString(exampleHeader)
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
