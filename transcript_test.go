package main

import (
	"bytes"
	"encoding/json"
	"os"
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

func TestVerboseCLI(t *testing.T) {
	marker := fakeProviders(t)
	o, err := parse([]string{"--verbose", "--json", "--provider", "both", "HEAD"})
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
	for _, want := range []string{"codex   review 1/1", "Checking imports.", "repair", "unassigned hunks H1", "claude  audit 1/1", "read", "head/app.py", "done"} {
		if !bytes.Contains(log, []byte(want)) {
			t.Fatalf("missing %q in %s", want, log)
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
