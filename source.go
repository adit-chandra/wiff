package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Hunk struct {
	ID     string `json:"id"`
	File   string `json:"file"`
	Header string `json:"header"`
	Text   string `json:"diff"`
}

type Input struct {
	Base    string    `json:"base"`
	Head    string    `json:"head"`
	History string    `json:"history,omitempty"`
	Hunks   []Hunk    `json:"hunks"`
	Diff    string    `json:"diff"`
	Context string    `json:"context,omitempty"`
	Tests   []TestRun `json:"tests,omitempty"`
}

type repo struct {
	ctx context.Context
	dir string
	env []string
}

func (r repo) command(args ...string) *exec.Cmd {
	cmd := exec.CommandContext(r.ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), r.env...)
	return cmd
}

func (r repo) git(args ...string) (string, error) {
	cmd := r.command(args...)
	b, err := cmd.Output()
	if err != nil {
		if r.ctx.Err() != nil {
			return "", r.ctx.Err()
		}
		var e *exec.ExitError
		if errors.As(err, &e) {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(e.Stderr)))
		}
		return "", err
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

func (r repo) resolve(ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	return r.git("rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
}

func (r repo) revisions(rev string) (string, string, error) {
	if left, right, ok := strings.Cut(rev, ".."); ok {
		merge := strings.HasPrefix(right, ".")
		if merge {
			right = right[1:]
		}
		a, err := r.resolve(left)
		if err != nil {
			return "", "", err
		}
		b, err := r.resolve(right)
		if err != nil {
			return "", "", err
		}
		if merge {
			a, err = r.git("merge-base", a, b)
		}
		return a, b, err
	}
	b, err := r.resolve(rev)
	if err != nil {
		return "", "", err
	}
	parents, err := r.git("rev-list", "--parents", "-n", "1", b)
	if err != nil {
		return "", "", err
	}
	if ids := strings.Fields(parents); len(ids) > 1 {
		return ids[1], b, nil
	}
	a, err := r.git("mktree")
	return a, b, err
}

// Build index and tracked worktree trees in a disposable object store. No
// checkout, stash, references or writes to the user's index are required.
func (r *repo) localTrees(tmp string, work bool) (string, string, error) {
	objects, err := r.git("rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", "", err
	}
	index, err := r.git("rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", "", err
	}
	obj := filepath.Join(tmp, "objects")
	if err = os.Mkdir(obj, 0700); err != nil {
		return "", "", err
	}
	idx := filepath.Join(tmp, "index")
	data, err := os.ReadFile(index)
	if err == nil {
		if err = os.WriteFile(idx, data, 0600); err != nil {
			return "", "", err
		}
	} else if !os.IsNotExist(err) {
		return "", "", err
	}
	r.env = append(r.env, "GIT_INDEX_FILE="+idx, "GIT_OBJECT_DIRECTORY="+obj, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+strconv.Quote(objects), "GIT_OPTIONAL_LOCKS=0")
	staged, err := r.git("write-tree")
	if err != nil {
		return "", "", err
	}
	if !work {
		base, err := r.resolve("HEAD")
		if err != nil {
			if _, e := r.git("symbolic-ref", "-q", "HEAD"); e != nil {
				return "", "", err
			}
			base, err = r.git("mktree")
		}
		return base, staged, err
	}
	if _, err = r.git("add", "-u", "--", "."); err != nil {
		return "", "", err
	}
	head, err := r.git("write-tree")
	return staged, head, err
}

// An inherited pipe or terminal may not support read deadlines. Patch mode
// owns stdin until the CLI exits, including when the writer never sends EOF.
func readPatch(ctx context.Context, stdin *os.File) ([]byte, error) {
	var data []byte
	done := make(chan error, 1)
	go func() {
		var err error
		data, err = io.ReadAll(stdin)
		done <- err
	}()
	select {
	case err := <-done:
		return data, err
	case <-ctx.Done():
		stdin.Close()
		return nil, ctx.Err()
	}
}

func collect(ctx context.Context, o options, tmp string) (Input, repo, error) {
	in := Input{Context: o.context}
	r := repo{ctx: ctx}
	if o.stdin {
		b, err := readPatch(ctx, os.Stdin)
		if err != nil {
			return in, r, err
		}
		in.Diff = string(b)
	} else {
		root, err := r.git("rev-parse", "--show-toplevel")
		if err != nil {
			return in, r, err
		}
		r.dir = root
		if o.work || o.staged {
			in.Base, in.Head, err = r.localTrees(tmp, o.work)
		} else {
			in.Base, in.Head, err = r.revisions(o.rev)
		}
		if err != nil {
			return in, r, err
		}
		b, err := r.command("diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-relative", "--src-prefix=a/", "--dst-prefix=b/", "--find-renames", "--submodule=short", "-U3", in.Base, in.Head, "--").Output()
		if err != nil {
			if ctx.Err() != nil {
				return in, r, ctx.Err()
			}
			return in, r, fmt.Errorf("git diff: %w", err)
		}
		in.Diff = string(b)
		if o.work || o.staged {
			in.History, _ = r.git("log", "-12", "--format=%h %s", "HEAD", "--")
		} else {
			rangeSpec := in.Base + ".." + in.Head
			if typ, _ := r.git("cat-file", "-t", in.Base); typ == "tree" {
				rangeSpec = in.Head
			}
			in.History, _ = r.git("log", "-40", "--format=%h %s", rangeSpec, "--")
			if rangeSpec != in.Head {
				if prior, e := r.git("log", "-12", "--format=%h %s", in.Base, "--"); e == nil {
					in.History += "\n\nBefore the change\n" + prior
				}
			}
		}
	}
	if strings.TrimSpace(in.Diff) == "" {
		return in, r, errors.New("no changes to review")
	}
	var err error
	in.Hunks, err = splitDiff(in.Diff)
	return in, r, err
}

var hunkHeader = regexp.MustCompile(`^@@ -[0-9]+(?:,[0-9]+)? \+[0-9]+(?:,[0-9]+)? @@`)

func splitDiff(diff string) ([]Hunk, error) {
	var hunks []Hunk
	var file, header string
	var text strings.Builder
	flush := func() {
		if text.Len() == 0 {
			return
		}
		hunks = append(hunks, Hunk{fmt.Sprintf("H%d", len(hunks)+1), file, header, text.String()})
		text.Reset()
	}
	lines := strings.SplitAfter(diff, "\n")
	gitFormat := strings.HasPrefix(diff, "diff --git ") || strings.Contains(diff, "\ndiff --git ")
	for i, line := range lines {
		if strings.HasPrefix(line, "@@@") || strings.HasPrefix(line, "diff --cc ") || strings.HasPrefix(line, "diff --combined ") {
			return nil, errors.New("combined diff unsupported, select one parent")
		}
		if strings.HasPrefix(line, "diff --git ") || (!gitFormat && strings.HasPrefix(line, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ")) {
			flush()
			file = strings.TrimSuffix(line, "\n")
			if !gitFormat {
				file += " → " + strings.TrimSuffix(lines[i+1], "\n")
			}
			header = "file change"
		}
		if hunkHeader.MatchString(line) {
			if file == "" {
				return nil, errors.New("missing file header before hunk")
			}
			if header == "file change" {
				// Keep changes to metadata separately visible even alongside code.
				meta := text.String()
				if strings.Contains(meta, "\nnew file mode ") || strings.Contains(meta, "\ndeleted file mode ") {
					// Retain creation/deletion and mode on the first body hunk.
					text.Reset()
					for _, m := range strings.Split(meta, "\n") {
						if strings.HasPrefix(m, "new file mode ") || strings.HasPrefix(m, "deleted file mode ") {
							fmt.Fprintln(&text, m)
						}
					}
				} else if strings.Contains(meta, "\nold mode ") || strings.Contains(meta, "\nrename from ") || strings.Contains(meta, "\ncopy from ") {
					flush()
				} else {
					text.Reset()
				}
			} else {
				flush()
			}
			header = strings.TrimSuffix(line, "\n")
		}
		if file != "" {
			text.WriteString(line)
		}
	}
	flush()
	if len(hunks) == 0 {
		return nil, errors.New("expected a Git or unified diff with file headers")
	}
	return hunks, nil
}

type snapshotProgress struct {
	step                   *activity
	next                   time.Time
	entries, total, reused int
	bytes                  int64
}

// Count the bytes as they pass through so even a single large blob shows
// progress. Only format a new message a few times per second.
func (s *snapshotProgress) Write(p []byte) (int, error) {
	s.bytes += int64(len(p))
	s.refresh()
	return len(p), nil
}

func (s *snapshotProgress) refresh() {
	if now := time.Now(); !now.Before(s.next) {
		s.next = now.Add(200 * time.Millisecond)
		s.step.update(fmt.Sprintf("%d/%d entries · %s", s.entries, s.total, s.volume()))
	}
}

func (s *snapshotProgress) volume() string {
	size := float64(s.bytes)
	unit := "B"
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		if size < 1000 {
			break
		}
		size, unit = size/1000, u
	}
	text := fmt.Sprintf("%.3g %s read", size, unit)
	if s.reused > 0 {
		text += fmt.Sprintf(" · %d reused", s.reused)
	}
	return text
}

// Read regular blobs directly. Never follow symlinks, invoke smudge filters,
// initialize submodules or execute repository code when creating snapshots.
func (r repo) snapshot(ref, dest string, shared map[string]string, paths ...string) (err error) {
	var counts snapshotProgress
	files := 0
	if shared != nil {
		counts.step = begin(r.ctx, "snapshot", "Preparing "+filepath.Base(dest))
		defer func() {
			if r.ctx.Err() != nil {
				err = r.ctx.Err()
			}
			if err != nil {
				counts.step.end(err)
				return
			}
			counts.step.finish("done", filepath.Base(dest)+" · "+quantity(files, "file")+" · "+counts.volume())
		}()
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		return err
	}
	args := []string{"ls-tree", "-rz", ref, "--"}
	for _, path := range paths {
		args = append(args, ":(literal)"+path)
	}
	entries, err := r.git(args...)
	if err != nil {
		return err
	}
	counts.total = strings.Count(entries, "\x00")
	cmd := r.command("cat-file", "--batch")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	rd := bufio.NewReader(out)
	for i, entry := range strings.Split(entries, "\x00") {
		if entry == "" {
			continue
		}
		if err = r.ctx.Err(); err != nil {
			return err
		}
		counts.entries = i
		meta, path, ok := strings.Cut(entry, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || !filepath.IsLocal(path) {
			return fmt.Errorf("bad git entry %q", entry)
		}
		if f[0] != "100644" && f[0] != "100755" {
			continue
		}
		target := filepath.Join(dest, path)
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		files++
		// The complete ls-tree entry matches only for the same path, blob
		// and mode. Link exclusively between our private read-only trees.
		if prior := shared[entry]; prior != "" && os.Link(prior, target) == nil {
			counts.reused++
			counts.refresh()
			continue
		}
		if _, err = fmt.Fprintln(stdin, f[2]); err != nil {
			return err
		}
		info, err := rd.ReadString('\n')
		if err != nil {
			return err
		}
		parts := strings.Fields(info)
		if len(parts) != 3 || parts[0] != f[2] || parts[1] != "blob" {
			return fmt.Errorf("unexpected git blob header %q", info)
		}
		n, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || n < 0 {
			return errors.New("bad blob size")
		}
		mode := os.FileMode(0400)
		if f[0] == "100755" {
			mode = 0500
		}
		file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		var dst io.Writer = file
		if shared != nil {
			dst = io.MultiWriter(file, &counts)
		}
		_, err = io.CopyN(dst, rd, n)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if c, e := rd.ReadByte(); e != nil || c != '\n' {
			return errors.New("bad git blob delimiter")
		}
		if shared != nil {
			shared[entry] = target
		}
	}
	stdin.Close()
	return cmd.Wait()
}

func digest(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
func (in Input) prepare(r repo, dir string) error {
	if in.Base != "" {
		shared := make(map[string]string)
		for _, side := range []struct{ name, ref string }{{"base", in.Base}, {"head", in.Head}} {
			if err := r.snapshot(side.ref, filepath.Join(dir, side.name), shared); err != nil {
				return fmt.Errorf("%s snapshot: %w", side.name, err)
			}
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "changes"), 0700); err != nil {
		return err
	}
	var catalog bytes.Buffer
	for _, h := range in.Hunks {
		fmt.Fprintf(&catalog, "%s %s %s\n", h.ID, h.File, h.Header)
		if err := os.WriteFile(filepath.Join(dir, "changes", h.ID+".diff"), []byte(h.patch()), 0400); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "catalog.txt"), catalog.Bytes(), 0400)
}

// Shorten "diff --git a/x b/x" to x. Renames and other headers stay whole.
func (h Hunk) name() string {
	s, _ := strings.CutPrefix(h.File, "diff --git ")
	trim := func(side string) string {
		if len(side) > 2 && side[1] == '/' {
			return side[2:]
		}
		return side
	}
	if half := len(s) / 2; half > 0 && s[half] == ' ' && trim(s[:half]) == trim(s[half+1:]) {
		return trim(s[:half])
	}
	return s
}

func (h Hunk) patch() string {
	if h.Header == "file change" {
		return h.Text
	}
	return h.File + "\n" + h.Text
}

// A non-interactive cache hit needs only the files used for citations.
func (in Input) citedFiles(r repo, dir string, saved Review) error {
	paths := map[string]map[string]bool{"base": {}, "head": {}}
	for _, g := range saved.Groups {
		for _, ref := range g.Citations {
			m := citePattern.FindStringSubmatch(ref)
			if m == nil || !filepath.IsLocal(m[2]) || filepath.Clean(m[2]) != m[2] || in.Base == "" {
				return fmt.Errorf("invalid citation %q", ref)
			}
			paths[m[1]][m[2]] = true
		}
	}
	for side, ref := range map[string]string{"base": in.Base, "head": in.Head} {
		var files []string
		for path := range paths[side] {
			files = append(files, path)
		}
		if len(files) > 0 {
			if err := r.snapshot(ref, filepath.Join(dir, side), nil, files...); err != nil {
				return err
			}
		}
	}
	return nil
}
