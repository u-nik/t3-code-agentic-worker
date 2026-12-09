package jira

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// adfNode is a node of the Atlassian Document Format.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Content []adfNode      `json:"content"`
	Marks   []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	} `json:"marks"`
}

// ADFText converts an Atlassian Document Format value (as Jira returns
// descriptions and comments) into Markdown-like plain text. A JSON string is
// returned as it is.
func ADFText(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var doc adfNode
	if err := json.Unmarshal(raw, &doc); err != nil {
		return string(raw)
	}
	return strings.TrimSpace(block(doc))
}

// blocks renders block nodes separated by sep.
func blocks(nodes []adfNode, sep string) string {
	parts := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if s := block(n); strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, sep)
}

func block(n adfNode) string {
	switch n.Type {
	case "doc", "panel", "layoutSection", "layoutColumn", "bodiedExtension", "nestedExpand":
		return blocks(n.Content, "\n\n")
	case "paragraph":
		return inline(n.Content)
	case "heading":
		level := attrInt(n.Attrs, "level", 1)
		return strings.Repeat("#", max(1, min(level, 6))) + " " + inline(n.Content)
	case "bulletList", "orderedList", "taskList", "decisionList":
		return list(n)
	case "codeBlock":
		return "```" + attrString(n.Attrs, "language") + "\n" + plain(n.Content) + "\n```"
	case "blockquote":
		return prefixLines(blocks(n.Content, "\n\n"), "> ", "> ")
	case "rule":
		return "---"
	case "expand":
		body := blocks(n.Content, "\n\n")
		if title := attrString(n.Attrs, "title"); title != "" {
			return title + "\n\n" + body
		}
		return body
	case "table":
		return table(n)
	case "mediaSingle", "mediaGroup":
		return blocks(n.Content, "\n")
	case "media":
		if alt := attrString(n.Attrs, "alt"); alt != "" {
			return "[attachment: " + alt + "]"
		}
		return "[attachment]"
	case "blockCard", "embedCard":
		return attrString(n.Attrs, "url")
	}
	if len(n.Content) > 0 {
		return blocks(n.Content, "\n\n")
	}
	return inline([]adfNode{n})
}

func list(n adfNode) string {
	start := attrInt(n.Attrs, "order", 1)
	lines := make([]string, 0, len(n.Content))
	for i, item := range n.Content {
		var marker string
		switch {
		case n.Type == "orderedList":
			marker = strconv.Itoa(start+i) + ". "
		case item.Type == "taskItem" || item.Type == "decisionItem":
			marker = "- [ ] "
			if strings.EqualFold(attrString(item.Attrs, "state"), "DONE") || strings.EqualFold(attrString(item.Attrs, "state"), "DECIDED") {
				marker = "- [x] "
			}
		default:
			marker = "- "
		}
		var body string
		if item.Type == "taskItem" || item.Type == "decisionItem" {
			body = inline(item.Content)
		} else {
			body = blocks(item.Content, "\n")
		}
		lines = append(lines, prefixLines(body, marker, strings.Repeat(" ", len(marker))))
	}
	return strings.Join(lines, "\n")
}

func table(n adfNode) string {
	var rows []string
	for i, row := range n.Content {
		cells := make([]string, 0, len(row.Content))
		header := true
		for _, cell := range row.Content {
			if cell.Type != "tableHeader" {
				header = false
			}
			text := strings.ReplaceAll(blocks(cell.Content, " "), "\n", " ")
			cells = append(cells, strings.ReplaceAll(text, "|", "\\|"))
		}
		rows = append(rows, "| "+strings.Join(cells, " | ")+" |")
		if i == 0 && header && len(cells) > 0 {
			rows = append(rows, "|"+strings.Repeat(" --- |", len(cells)))
		}
	}
	return strings.Join(rows, "\n")
}

// inline renders inline nodes (text with marks, mentions, …).
func inline(nodes []adfNode) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.Type {
		case "text":
			b.WriteString(marked(n))
		case "hardBreak":
			b.WriteString("\n")
		case "mention":
			name := attrString(n.Attrs, "text")
			if name != "" && !strings.HasPrefix(name, "@") {
				name = "@" + name
			}
			b.WriteString(name)
		case "emoji":
			if t := attrString(n.Attrs, "text"); t != "" {
				b.WriteString(t)
			} else {
				b.WriteString(attrString(n.Attrs, "shortName"))
			}
		case "inlineCard":
			b.WriteString(attrString(n.Attrs, "url"))
		case "status":
			b.WriteString("[" + attrString(n.Attrs, "text") + "]")
		case "date":
			b.WriteString(date(attrString(n.Attrs, "timestamp")))
		default:
			if len(n.Content) > 0 {
				b.WriteString(inline(n.Content))
			} else {
				b.WriteString(n.Text)
			}
		}
	}
	return b.String()
}

func marked(n adfNode) string {
	s := n.Text
	link := ""
	for _, m := range n.Marks {
		switch m.Type {
		case "code":
			s = "`" + s + "`"
		case "strong":
			s = "**" + s + "**"
		case "em":
			s = "*" + s + "*"
		case "strike":
			s = "~~" + s + "~~"
		case "link":
			link = attrString(m.Attrs, "href")
		}
	}
	if link != "" && link != n.Text {
		s = "[" + s + "](" + link + ")"
	}
	return s
}

// plain returns the text of nodes without any formatting (code blocks).
func plain(nodes []adfNode) string {
	var b strings.Builder
	for _, n := range nodes {
		if n.Type == "hardBreak" {
			b.WriteString("\n")
			continue
		}
		b.WriteString(n.Text)
		b.WriteString(plain(n.Content))
	}
	return b.String()
}

func prefixLines(s, first, rest string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		p := rest
		if i == 0 {
			p = first
		}
		if l == "" && i > 0 {
			lines[i] = strings.TrimRight(p, " ")
			continue
		}
		lines[i] = p + l
	}
	return strings.Join(lines, "\n")
}

func date(ms string) string {
	v, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return ms
	}
	return time.UnixMilli(v).UTC().Format("2006-01-02")
}

func attrString(attrs map[string]any, key string) string {
	v, ok := attrs[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func attrInt(attrs map[string]any, key string, def int) int {
	switch v := attrs[key].(type) {
	case float64:
		return int(v)
	case string:
		if i, err := strconv.Atoi(v); err == nil {
			return i
		}
	}
	return def
}
