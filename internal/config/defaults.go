package config

import (
	_ "embed"
	"strings"
)

//go:embed default_prompt.md
var defaultPrompt string

//go:embed default_resume_prompt.md
var defaultResumePrompt string

//go:embed example.yaml
var exampleHeader string

// DefaultPrompt is used when the config does not define a prompt.
var DefaultPrompt = lf(defaultPrompt)

// DefaultResumePrompt is used when the config does not define a
// resume_prompt.
var DefaultResumePrompt = lf(defaultResumePrompt)

// lf normalizes line endings, in case the embedded files were checked out
// with CRLF (Git on Windows).
func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// Example returns a commented example agentic-worker.yaml that includes the
// default prompts.
func Example() string {
	var b strings.Builder
	b.WriteString(lf(exampleHeader))
	writeBlock(&b, "prompt", DefaultPrompt)
	b.WriteString("\n# Sent instead of the prompt when an issue comes back to the ready status\n")
	b.WriteString("# and continues in its earlier session (dispatcher cli). Same data as the prompt.\n")
	writeBlock(&b, "resume_prompt", DefaultResumePrompt)
	return b.String()
}

// writeBlock writes a YAML literal block scalar.
func writeBlock(b *strings.Builder, key, text string) {
	b.WriteString(key + ": |\n")
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if line == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString("  ")
		b.WriteString(line)
		b.WriteString("\n")
	}
}
