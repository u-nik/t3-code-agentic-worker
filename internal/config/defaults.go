package config

import (
	_ "embed"
	"strings"
)

//go:embed github_prompt.md
var githubPrompt string

//go:embed github_resume_prompt.md
var githubResumePrompt string

//go:embed jira_prompt.md
var jiraPrompt string

//go:embed jira_resume_prompt.md
var jiraResumePrompt string

//go:embed example_header.yaml
var exampleHeader string

//go:embed example_github.yaml
var exampleGitHub string

//go:embed example_jira.yaml
var exampleJira string

//go:embed example_shared.yaml
var exampleShared string

// DefaultPrompts are the built-in prompts per tracker, used when neither the
// tracker section nor the top level defines a prompt.
var DefaultPrompts = map[string]string{
	TrackerGitHub: lf(githubPrompt),
	TrackerJira:   lf(jiraPrompt),
}

// DefaultResumePrompts are the built-in resume prompts per tracker.
var DefaultResumePrompts = map[string]string{
	TrackerGitHub: lf(githubResumePrompt),
	TrackerJira:   lf(jiraResumePrompt),
}

var exampleSections = map[string]string{
	TrackerGitHub: exampleGitHub,
	TrackerJira:   exampleJira,
}

// promptDocs describes the template data of each tracker's prompt.
var promptDocs = map[string]string{
	TrackerGitHub: `Go template (https://pkg.go.dev/text/template) for the session prompt.
Data: .issue (number, title, body, url, slug, ref, repository, repo_owner,
repo_name, labels, assignees, author, item_id, node_id), .project (id, host,
owner, number, title, url, status_field, status_field_id), .status,
.status_id, .statuses (all option names), .tracker and .worker (name, version).
Functions: join, lower, upper, trim, slug, indent, default.
Preview it with ` + "`t3aw prompt --issue <number>`" + `.`,
	TrackerJira: `Go template (https://pkg.go.dev/text/template) for the session prompt of
Jira work items. Data: .issue (key, number, title, body, url, slug, ref,
type, priority, labels, assignees, author, id), .project (key, name, id,
site, url, jql), .status, .statuses, .tracker and .worker (name, version).
Functions: join, lower, upper, trim, slug, indent, default.
Preview it with ` + "`t3aw prompt --issue <KEY-123>`" + `.`,
}

const resumeDocs = `Sent instead of the prompt when a work item comes back to the ready status
and continues in its earlier session (dispatcher cli). Same data as the prompt.`

// lf normalizes line endings, in case the embedded files were checked out
// with CRLF (Git on Windows).
func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// Example returns a commented example agentic-worker.yaml for the given
// trackers (default: github), including the built-in prompts. With one
// tracker the prompts are top-level settings; with several, each tracker
// section gets its own.
func Example(trackers ...string) string {
	if len(trackers) == 0 {
		trackers = []string{TrackerGitHub}
	}
	var selected []string
	for _, name := range TrackerNames {
		for _, t := range trackers {
			if t == name {
				selected = append(selected, name)
				break
			}
		}
	}
	multi := len(selected) > 1
	var b strings.Builder
	b.WriteString(lf(exampleHeader))
	for _, name := range selected {
		b.WriteString(lf(exampleSections[name]))
		if multi {
			writePrompts(&b, name, "  ")
		}
	}
	b.WriteString(lf(exampleShared))
	if len(selected) == 1 {
		writePrompts(&b, selected[0], "")
	}
	return b.String()
}

func writePrompts(b *strings.Builder, tracker, indent string) {
	b.WriteString("\n")
	writeComment(b, indent, promptDocs[tracker])
	writeBlock(b, indent, "prompt", DefaultPrompts[tracker])
	b.WriteString("\n")
	writeComment(b, indent, resumeDocs)
	writeBlock(b, indent, "resume_prompt", DefaultResumePrompts[tracker])
}

func writeComment(b *strings.Builder, indent, text string) {
	for _, line := range strings.Split(text, "\n") {
		b.WriteString(indent + "# " + line + "\n")
	}
}

// writeBlock writes a YAML literal block scalar.
func writeBlock(b *strings.Builder, indent, key, text string) {
	b.WriteString(indent + key + ": |\n")
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if line == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString(indent + "  ")
		b.WriteString(line)
		b.WriteString("\n")
	}
}
