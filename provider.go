package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

//go:embed guide.md
var guide string

type Client struct {
	Name    string `json:"name"`
	Model   string `json:"model,omitempty"`
	Version string `json:"version"`
	auth    string
	verbose bool
}

// Pass each client only its own credentials. It chooses between them and any
// saved login by its own rules.
var credentials = map[string][]string{
	"codex":  {"CODEX_API_KEY"},
	"claude": {"ANTHROPIC_", "CLAUDE_CODE_OAUTH_", "CLAUDE_CODE_USE_", "CLAUDE_CODE_SKIP_", "CLAUDE_CODE_CLIENT_"},
}

// Claude Code needs these only when told to use a cloud provider.
var cloudCredentials = []string{"AWS_", "AZURE_", "GOOGLE_", "GCLOUD_PROJECT", "CLOUD_ML_REGION", "VERTEX_REGION_"}

func usesCloud() bool {
	for _, name := range []string{"BEDROCK", "MANTLE", "VERTEX", "FOUNDRY", "ANTHROPIC_AWS", "ANTHROPIC_GOOGLE_CLOUD"} {
		switch strings.ToLower(os.Getenv("CLAUDE_CODE_USE_" + name)) {
		case "", "0", "false", "no", "off":
		default:
			return true
		}
	}
	return false
}

// Settings that change which model or service answers belong in the cache key.
func backend(client string) []string {
	var env []string
	for _, s := range cleanEnv(client) {
		k, _, _ := strings.Cut(s, "=")
		if strings.HasPrefix(k, "CLAUDE_CODE_USE_") || strings.HasPrefix(k, "ANTHROPIC_") && (strings.Contains(k, "_MODEL") || strings.HasSuffix(k, "_BASE_URL") || strings.HasSuffix(k, "_RESOURCE")) {
			env = append(env, s)
		}
	}
	slices.Sort(env)
	return env
}

func cleanEnv(client string) []string {
	allowed := credentials[client]
	if client == "claude" && usesCloud() {
		allowed = slices.Concat(allowed, cloudCredentials)
	}
	var env []string
	for _, s := range os.Environ() {
		k, _, _ := strings.Cut(s, "=")
		switch k {
		case "ANTHROPIC_MODEL":
			// Only --model selects a model, so the cache key can include it.
			continue
		case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "TZ", "TERM", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS":
			env = append(env, s)
			continue
		}
		if slices.ContainsFunc(allowed, func(prefix string) bool { return strings.HasPrefix(k, prefix) }) {
			env = append(env, s)
		}
	}
	return env
}

func (c Client) command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.Name, args...)
	cmd.Dir = dir
	cmd.Env = cleanEnv(c.Name)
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
		// Login status ignores CODEX_API_KEY, though codex exec prefers it.
		if os.Getenv("CODEX_API_KEY") != "" {
			c.auth = "API key"
			return c, nil
		}
		b, err := c.command(ctx, dir, "--no-daemon", "login", "status").CombinedOutput()
		if err != nil {
			return c, errors.New("Codex is not signed in. Run codex login or set CODEX_API_KEY")
		}
		// Never show this output. It can contain part of the key.
		status := strings.ToLower(string(b))
		switch {
		case strings.Contains(status, "chatgpt"):
			c.auth = "ChatGPT"
		case strings.Contains(status, "api key"):
			c.auth = "API key"
		default:
			c.auth = "a saved login"
		}
	} else {
		b, err := c.command(ctx, dir, "auth", "status", "--json").Output()
		var auth struct {
			LoggedIn                bool
			AuthMethod, APIProvider string
		}
		if err != nil || json.Unmarshal(b, &auth) != nil || !auth.LoggedIn {
			return c, errors.New("Claude Code is not signed in. Run claude auth login or set ANTHROPIC_API_KEY")
		}
		switch auth.AuthMethod {
		case "claude.ai":
			c.auth = "Claude.ai"
		case "api_key":
			c.auth = "API key"
		case "third_party":
			c.auth = auth.APIProvider
		default:
			c.auth = strings.ReplaceAll(auth.AuthMethod, "_", " ")
		}
		// A gateway receives the source under review, so name it.
		if gateway := os.Getenv("ANTHROPIC_BASE_URL"); gateway != "" {
			host := "a custom gateway"
			if u, err := url.Parse(gateway); err == nil && u.Host != "" {
				host = u.Host
			}
			c.auth += " via " + host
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
		args = []string{"--no-daemon", "exec", "--ignore-user-config", "--ignore-rules", "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral", "--color", "never", "--output-schema", file, "--output-last-message", last,
			// Keep credentials out of the commands the model runs.
			"-c", "shell_environment_policy.ignore_default_excludes=false"}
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
			// Claude reports a rejected key inside its JSON result.
			var failed struct{ Result string }
			if c.Name == "claude" && json.Unmarshal(b, &failed) == nil && failed.Result != "" {
				msg = failed.Result
			}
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
