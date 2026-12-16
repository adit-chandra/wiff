package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

//go:embed guide.md
var guide string

type Client struct {
	Name    string `json:"name"`
	Model   string `json:"model,omitempty"`
	Version string `json:"version"`
	verbose bool
}

func cleanEnv() []string {
	var env []string
	for _, s := range os.Environ() {
		k, _, _ := strings.Cut(s, "=")
		switch k {
		case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "TZ", "TERM", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS":
			env = append(env, s)
		}

	}
	return env
}

func (c Client) command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.Name, args...)
	cmd.Dir = dir
	cmd.Env = cleanEnv()
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

func checkClient(ctx context.Context, dir, name, model string) (Client, error) {
	c := Client{Name: name, Model: model}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if name != "codex" && name != "claude" {
		return c, fmt.Errorf("unknown provider %q", name)
	}
	v, err := c.command(ctx, dir, "--version").Output()
	if err != nil {
		return c, fmt.Errorf("%s: %w", name, err)
	}
	c.Version = strings.TrimSpace(string(v))
	if name == "codex" {
		b, err := c.command(ctx, dir, "--no-daemon", "login", "status").CombinedOutput()
		if err != nil || !strings.Contains(strings.ToLower(string(b)), "logged in using chatgpt") {
			return c, errors.New("Codex needs ChatGPT sign-in. Run codex login and check codex login status")
		}
	} else {
		b, err := c.command(ctx, dir, "auth", "status", "--json").Output()
		var auth struct {
			LoggedIn                bool
			AuthMethod, APIProvider string
		}
		if err != nil || json.Unmarshal(b, &auth) != nil || !auth.LoggedIn || auth.AuthMethod != "claude.ai" || auth.APIProvider != "firstParty" {
			return c, errors.New("Claude needs Claude.ai sign-in. Run claude auth login and check claude auth status")
		}
	}
	return c, nil
}

// Both CLIs accept the same closed JSON schema. Derive it from the wire
// types so there is no second hand-written protocol to keep in sync.
func schema(t reflect.Type) any {
	switch t.Kind() {
	case reflect.Struct:
		props := map[string]any{}
		var required []string
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			k := f.Tag.Get("json")
			required = append(required, k)
			props[k] = schema(f.Type)
		}
		return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
	case reflect.Slice:
		return map[string]any{"type": "array", "items": schema(t.Elem())}
	case reflect.String:
		return map[string]any{"type": "string"}
	default:
		panic(t.String())
	}
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func (c Client) infer(ctx context.Context, dir, stage, prompt string, target any, repair error) error {
	tmp, err := os.MkdirTemp("", "wiff-output-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	spec := encode(schema(reflect.TypeOf(target).Elem()))
	var args []string
	last := filepath.Join(tmp, "answer.json")
	if c.Name == "codex" {
		file := filepath.Join(tmp, "schema.json")
		if err = os.WriteFile(file, spec, 0600); err != nil {
			return err
		}
		args = []string{"--no-daemon", "exec", "--ignore-user-config", "--ignore-rules", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "--color", "never", "--output-schema", file, "--output-last-message", last}
		if c.verbose {
			args = append(args, "--json")
		}
	} else {
		args = []string{"-p", "--safe-mode", "--restricted", "--strict-mcp-config", "--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob", "--allowedTools", "Read,Grep,Glob", "--no-session-persistence", "--json-schema", string(spec)}
		if c.verbose {
			args = append(args, "--output-format", "stream-json", "--verbose")
		} else {
			args = append(args, "--output-format", "json")
		}
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	if c.Name == "codex" {
		args = append(args, "-")
	}
	cmd := c.command(ctx, dir, args...)
	cmd.Stdin = strings.NewReader(prompt)
	var stderr tail
	cmd.Stderr = &stderr
	var b []byte
	var stream transcript
	start := time.Now()
	if c.verbose {
		stream = transcript{out: output(os.Stderr), provider: c.Name, stage: stage, dir: dir}
		if repair != nil {
			stream.print("repair", repair.Error())
		}
		cmd.Stdout = &stream
		err = cmd.Run()
		stream.event(stream.pending)
		b = stream.result
	} else {
		b, err = cmd.Output()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		msg := string(stderr)
		if msg == "" && c.verbose {
			msg = stream.failure
		} else if msg == "" {
			msg = string(b)
		}
		if len(msg) > 800 {
			msg = msg[len(msg)-800:]
		}
		return fmt.Errorf("%s failed (%w) %s", c.Name, err, clean(msg))
	}
	if c.Name == "codex" {
		b, err = os.ReadFile(last)
		if err != nil {
			return fmt.Errorf("codex result: %w", err)
		}
	} else {
		b, err = claudeResult(b)
		if err != nil {
			return err
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if !json.Valid(b) {
		return fmt.Errorf("%s returned no valid JSON review", c.Name)
	}
	if err = dec.Decode(target); err != nil {
		return fmt.Errorf("%s review: %w", c.Name, err)
	}
	if c.verbose {
		stream.done(target, time.Since(start))
	}
	return nil
}

type tail []byte

func (t *tail) Write(b []byte) (int, error) {
	*t = append(*t, b...)
	if len(*t) > 4096 {
		*t = (*t)[len(*t)-4096:]
	}
	return len(b), nil
}

// Some Claude installations emit the full event array even in json mode.
func claudeResult(data []byte) ([]byte, error) {
	type event struct {
		Type       string
		IsError    bool            `json:"is_error"`
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
	}
	var env event
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		var events []json.RawMessage
		if err := json.Unmarshal(data, &events); err != nil {
			return nil, err
		}
		for i := len(events) - 1; i >= 0; i-- {
			var item event
			if json.Unmarshal(events[i], &item) == nil && item.Type == "result" {
				env = item
				break
			}
		}
	} else if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("claude response: %w", err)
	}
	if env.IsError {
		return nil, fmt.Errorf("claude: %s", clean(env.Result))
	}
	if len(env.Structured) > 0 && string(env.Structured) != "null" {
		return env.Structured, nil
	}
	if env.Result == "" {
		return nil, errors.New("Claude returned no structured result")
	}
	return []byte(env.Result), nil
}
