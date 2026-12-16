package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// Each provider invocation owns its stream. Keep only the unfinished line
// and Claude's last result, which can be followed by more events.
type transcript struct {
	out                  console
	provider, stage, dir string
	pending, result      []byte
	failure              string
	structuredID         string
}

func (s *transcript) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		s.pending = append(s.pending, line...)
		if complete {
			s.event(s.pending)
			s.pending = s.pending[:0]
		}
		p = rest
	}
	return n, nil
}

func (s *transcript) print(kind, text string) {
	c := s.out
	style := "36"
	switch kind {
	case "note":
		style = "1"
	case "output":
		style = "2"
	case "error":
		style = "31"
	case "repair":
		style = "33"
	case "done":
		style = "32"
	}
	label := c.paint("2", fmt.Sprintf("  %-6s  %-10s  ", s.provider, s.stage)) + c.paint(style, fmt.Sprintf("%-6s", kind)) + "  "
	text = clean(text)
	if s.dir != "" {
		text = strings.ReplaceAll(text, s.dir+string(filepath.Separator), "")
	}
	width := 120
	if c.width > 0 {
		width = max(1, c.width-ansi.StringWidth(label))
	}
	if kind == "output" || kind == "error" {
		lines := strings.SplitN(strings.TrimSpace(text), "\n", 4)
		if len(lines) > 3 {
			lines[3] = "…"
		}
		for i, line := range lines {
			lines[i] = ansi.Truncate(strings.ReplaceAll(line, "\t", "    "), width, "…")
		}
		text = c.paint(style, strings.Join(lines, "\n"))
	}
	if c.width > 0 {
		text = ansi.Wrap(text, width, "")
	}
	c.aligned(label, text)
}

func (s *transcript) done(target any, elapsed time.Duration) {
	detail := elapsed.Round(time.Millisecond).String()
	if elapsed >= time.Second {
		detail = elapsed.Round(100 * time.Millisecond).String()
	}
	switch result := target.(type) {
	case *Plan:
		for _, area := range result.Areas {
			s.print("area", area.Focus)
		}
	case *Review:
		detail += " · " + result.Summary
	case *Overview:
		detail += " · " + result.Summary
	}
	s.print("done", detail)
}

func (s *transcript) message(text string) {
	text = strings.TrimSpace(text)
	// The final structured message belongs to the report.
	if text != "" && !(strings.HasPrefix(text, "{") && json.Valid([]byte(text))) {
		s.print("note", text)
	}
}

func (s *transcript) event(line []byte) {
	if len(line) == 0 {
		return
	}
	if s.provider == "codex" {
		s.codex(line)
	} else {
		s.claude(line)
	}
}

func (s *transcript) codex(line []byte) {
	var e struct {
		Type, Message string
		Error         struct{ Message string }
		Item          struct {
			Type, Text, Command, Status string
			Output                      string `json:"aggregated_output"`
			Exit                        int    `json:"exit_code"`
		}
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	item := e.Item
	switch e.Type {
	case "item.started":
		if item.Type == "command_execution" {
			s.print("run", item.Command)
		}
	case "item.completed":
		switch item.Type {
		case "agent_message":
			s.message(item.Text)
		case "command_execution":
			if item.Exit != 0 || item.Status == "failed" {
				s.print("error", fmt.Sprintf("exit %d · %s", item.Exit, item.Output))
			} else if strings.TrimSpace(item.Output) != "" {
				s.print("output", item.Output)
			} else {
				s.print("output", "exit 0")
			}
		}
	case "error":
		s.failure = e.Message
		s.print("error", e.Message)
	case "turn.failed":
		s.failure = e.Error.Message
	}
}

func (s *transcript) claude(line []byte) {
	var e struct {
		Type, Result string
		Message      struct {
			Content []struct {
				Type, Text, Name, ID string
				ToolID               string `json:"tool_use_id"`
				Input                struct {
					File                string `json:"file_path"`
					Path, Pattern, Glob string
				}
				Content json.RawMessage
				IsError bool `json:"is_error"`
			}
		}
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	if e.Type == "result" {
		s.result = bytes.Clone(line)
		s.failure = e.Result
		return
	}
	for _, block := range e.Message.Content {
		switch {
		case e.Type == "assistant" && block.Type == "text":
			s.message(block.Text)
		case e.Type == "assistant" && block.Type == "tool_use":
			in := block.Input
			switch block.Name {
			case "StructuredOutput":
				s.structuredID = block.ID
			case "Read":
				s.print("read", in.File)
			case "Grep", "Glob":
				args := []string{fmt.Sprintf("%q", in.Pattern)}
				for _, arg := range []string{in.Path, in.Glob} {
					if arg != "" {
						args = append(args, arg)
					}
				}
				s.print(strings.ToLower(block.Name), strings.Join(args, "  "))
			}
		case e.Type == "user" && block.Type == "tool_result":
			if !block.IsError && block.ToolID != "" && block.ToolID == s.structuredID {
				continue
			}
			text := toolText(block.Content)
			if block.IsError {
				s.print("error", text)
			} else if strings.TrimSpace(text) != "" {
				s.print("output", text)
			}
		}
	}
}

// Claude tool results can be either a string or a list of content blocks.
func toolText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var lines []string
	for _, p := range parts {
		if p.Type == "text" {
			lines = append(lines, p.Text)
		}
	}
	return strings.Join(lines, "\n")
}
