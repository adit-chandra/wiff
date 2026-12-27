package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestCodexTranscript(t *testing.T) {
	var out bytes.Buffer
	stream := transcript{provider: "codex", stage: "review 2/3", out: console{Writer: &out, color: true, width: 64}}
	// An event may span writes. Complete lines must be visible before EOF.
	stream.Write([]byte(`{"type":"item.started","item":{"type":"command_execution","command":"cat`))
	if out.Len() != 0 {
		t.Fatal("printed incomplete command")
	}
	stream.Write([]byte(" catalog.txt\"}}\n"))
	if !strings.Contains(out.String(), "cat catalog.txt") {
		t.Fatal("command buffered until exit")
	}
	stream.Write([]byte(`{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"alpha\u001b[2J\nbeta\ngamma\nomitted","exit_code":0}}
{"type":"item.completed","item":{"type":"reasoning","text":"hidden"}}
{"type":"item.completed","item":{"type":"agent_message","text":"Inspecting callers."}}
{"type":"item.completed","item":{"type":"agent_message","text":"{\"summary\":\"omitted\"}"}}
{"type":"item.completed","item":{"type":"command_execution","exit_code":1,"aggregated_output":"no matches"}}
`))
	got := ansi.Strip(out.String())
	for _, want := range []string{"codex", "review 2/3", "alpha�[2J", "beta", "gamma", "…", "Inspecting callers.", "exit 1 · no matches"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "hidden") || strings.Contains(got, "omitted") {
		t.Fatal(got)
	}
}

func TestClaudeTranscript(t *testing.T) {
	var out bytes.Buffer
	stream := transcript{provider: "claude", stage: "audit 1/2", dir: "/tmp/review", out: console{Writer: &out}}
	stream.Write([]byte(`{"type":"system","subtype":"init","session_id":"hidden"}
{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"Checking usages."},{"type":"tool_use","name":"Read","input":{"file_path":"/tmp/review/head/main.go"}},{"type":"tool_use","name":"Grep","input":{"pattern":"parse","glob":"*.go"}},{"type":"tool_use","name":"Glob","input":{"pattern":"**/*.py"}},{"type":"tool_use","name":"StructuredOutput","id":"answer","input":{"summary":"hidden"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"parser\u001b[2J"}]},{"type":"tool_result","is_error":true,"content":"file missing"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":"` + strings.Repeat("x", 200000) + `"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"answer","content":"hidden"}]}}
{"type":"result","structured_output":{"ok":true}}
{"type":"system","subtype":"status"}
`))
	got := out.String()
	for _, want := range []string{"claude", "audit 1/2", "Checking usages.", "head/main.go", "grep", `"parse"  *.go`, "glob", "**/*.py", "parser�[2J", "error", "file missing", "…"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if len(got) > 1000 || strings.Contains(got, "/tmp") || strings.Contains(got, "\x1b") || strings.Contains(got, "hidden") || strings.Contains(got, "structured_output") {
		t.Fatal("unexpected transcript content")
	}
	b, err := claudeResult(stream.result)
	if err != nil || string(b) != `{"ok":true}` {
		t.Fatal(string(b), err)
	}
}

func TestTranscriptFailures(t *testing.T) {
	for _, tc := range []struct{ provider, event string }{
		{"codex", `{"type":"turn.failed","error":{"message":"unavailable"}}`},
		{"claude", `{"type":"result","is_error":true,"result":"unavailable"}`},
	} {
		var out bytes.Buffer
		stream := transcript{provider: tc.provider, out: console{Writer: &out}}
		stream.event([]byte(tc.event))
		if stream.failure != "unavailable" {
			t.Fatalf("%s lost failure: %q", tc.provider, stream.failure)
		}
	}
}

func TestProgressCLI(t *testing.T) {
	t.Run("default", func(t *testing.T) { checkProgressCLI(t, false) })
	t.Run("verbose", func(t *testing.T) { checkProgressCLI(t, true) })
}

func checkProgressCLI(t *testing.T, verbose bool) {
	marker := fakeProviders(t)
	write(t, filepath.Join(filepath.Dir(marker), "invalid-once"), "")
	t.Setenv("CODEX_API_KEY", "")
	args := []string{"--json", "--provider", "both", "HEAD"}
	if verbose {
		args = append([]string{"--verbose"}, args...)
	}
	o, err := parse(args)
	if err != nil {
		t.Fatal(err)
	}
	capture := func(file **os.File) string {
		f, err := os.CreateTemp(t.TempDir(), "capture")
		if err != nil {
			t.Fatal(err)
		}
		old := *file
		*file = f
		t.Cleanup(func() {
			*file = old
			f.Close()
		})
		return f.Name()
	}
	stdout, stderr := capture(&os.Stdout), capture(&os.Stderr)
	if err := run(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(stdout)
	var report Report
	if err != nil || json.Unmarshal(data, &report) != nil || report.Summary != valid().Summary || bytes.Contains(data, []byte("Checking imports.")) {
		t.Fatalf("unexpected JSON report: %s, %v", data, err)
	}
	log, err := os.ReadFile(stderr)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Join(strings.Fields(string(log)), " ")
	for _, want := range []string{
		"done changes HEAD · 1 file · 1 hunk", "done provider codex · signed in with ChatGPT",
		"running snapshot Preparing base", "done snapshot head", "1 reused",
		"running review 1/1", "retry review 1/1", "validation failed", "repair 1/2",
		"done review 1/1 codex · 1 hunk · 2 tool calls", "done audit 1/1 claude · 1 hunk · 1 tool call",
	} {
		if !strings.Contains(lines, want) {
			t.Fatalf("missing %q in %s", want, log)
		}
	}
	if strings.ContainsAny(string(log), "\x1b\r") || strings.Count(lines, "done review 1/1") != 1 {
		t.Fatalf("unexpected status output: %s", log)
	}
	for _, detail := range []string{"codex   review 1/1", "Checking imports.", "unassigned hunks H1", "claude  audit 1/1", "cat head/app.py", "private source", "head/app.py"} {
		if bytes.Contains(log, []byte(detail)) != verbose {
			t.Fatalf("unexpected transcript visibility for %q in %s", detail, log)
		}
	}
	o.verbose = false
	if err := run(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if calls, err := os.ReadFile(marker); err != nil || string(calls) != "codex\ncodex\nclaude\n" {
		t.Fatalf("unexpected calls after cache hit: %q, %v", calls, err)
	}
}
