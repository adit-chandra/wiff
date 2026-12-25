package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:generate bun install --cwd renderer --frozen-lockfile --ignore-scripts
//go:generate bun run --cwd renderer build

// Embed the generated bundle when present. A Go-only build still supports
// the original plain renderer, including on hosts without a JS runtime.
//
//go:embed renderer/*.mjs
var renderer embed.FS

type diffToken struct {
	Text, Light, Dark string
	Changed           bool
}

type diffRow struct {
	Old, New int
	Sign     string
	Tokens   []diffToken
	Meta     string
}

type diffView struct {
	Name              string
	Rows              []diffRow
	Adds, Dels, Width int
}

type diffViews map[string]diffView

type patchBlock struct {
	Raw  string
	View diffView
}

// Interleave the original Git headers and metadata with the same rows used
// for evidence. New/deleted file modes precede the @@ line in h.Text, but
// the original patch may also have index and filename lines between them.
func (views diffViews) original(in Input) []patchBlock {
	var blocks []patchBlock
	rest := in.Diff
	for _, h := range in.Hunks {
		if h.Header == "file change" {
			continue
		}
		start := strings.Index(h.Text, h.Header)
		if start < 0 {
			continue
		}
		before, after, found := strings.Cut(rest, h.Text[start:])
		if !found {
			break
		}
		v, ok := views[h.ID]
		if ok {
			v.Rows = v.Rows[strings.Count(h.Text[:start], "\n"):]
		} else {
			before += h.Text[start:]
		}
		blocks = append(blocks, patchBlock{before, v})
		rest = after
	}
	if rest != "" {
		blocks = append(blocks, patchBlock{Raw: rest})
	}
	return blocks
}

// Keep each original hunk intact, including mode changes, @@ context and
// no-newline markers. Reject even a single reordered or missing line.
func (v *diffView) match(text string) bool {
	rows := v.Rows
	v.Rows = nil
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		if line == "" || !strings.Contains(" +-", line[:1]) {
			v.Rows = append(v.Rows, diffRow{Meta: line})
			continue
		}
		if len(rows) == 0 {
			return false
		}
		row := rows[0]
		rows = rows[1:]
		var raw strings.Builder
		raw.WriteString(row.Sign)
		for _, token := range row.Tokens {
			raw.WriteString(token.Text)
		}
		if raw.String() != line {
			return false
		}
		v.Width = max(v.Width, len(strconv.Itoa(max(row.Old, row.New))))
		switch row.Sign {
		case "+":
			v.Adds++
		case "-":
			v.Dels++
		}
		v.Rows = append(v.Rows, row)
	}
	return len(rows) == 0 && v.Width > 0
}

// Run Pierre once for the entire presentation. Use a private directory and
// the bundled dependencies, never modules or scripts in the reviewed repo.
func highlight(ctx context.Context, dir string, hunks []Hunk) (diffViews, error) {
	var code []Hunk
	for _, h := range hunks {
		if h.Header != "file change" {
			h.File, h.Text = clean(h.File), clean(h.Text)
			code = append(code, h)
		}
	}
	if len(code) == 0 {
		return nil, nil
	}
	script, err := renderer.ReadFile("renderer/bundle.mjs")
	if err != nil {
		return nil, fmt.Errorf("build with go generate and go build to enable Pierre")
	}
	path := filepath.Join(dir, "pierre.mjs")
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", path)
	if cmd.Err != nil {
		cmd = exec.CommandContext(ctx, "bun", "--no-install", path)
		if cmd.Err != nil {
			return nil, fmt.Errorf("Pierre needs Node.js 22+ or Bun on PATH")
		}
	}
	if err := os.WriteFile(path, script, 0600); err != nil {
		return nil, err
	}
	cmd.Dir, cmd.Env = dir, cleanEnv("")
	cmd.Stdin = bytes.NewReader(encode(code))
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("Pierre failed with %s: %w", filepath.Base(cmd.Path), err)
	}
	var views diffViews
	if err := json.Unmarshal(out, &views); err != nil {
		return nil, err
	}
	for _, h := range code {
		v, ok := views[h.ID]
		if ok && v.match(h.Text) {
			v.Name = strings.ReplaceAll(clean(v.Name), "\n", `\n`)
			views[h.ID] = v
		} else {
			delete(views, h.ID)
		}
	}
	return views, nil
}
