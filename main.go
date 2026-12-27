package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"golang.org/x/term"
)

type options struct {
	rev, provider, model, auditModel, context, html, ask, show, image, test      string
	work, staged, stdin, noCache, full, json, interactive, doctor, fast, verbose bool
	jobs                                                                         int
	timeout                                                                      time.Duration
}

func parse(args []string) (options, error) {
	o := options{}
	f := flag.NewFlagSet("wiff", flag.ContinueOnError)
	f.SetOutput(io.Discard) // Print each error just once, through the same console as runtime errors.
	f.Usage = func() {}
	f.StringVar(&o.provider, "provider", os.Getenv("WIFF_PROVIDER"), "auto, codex, claude, or both")
	f.StringVar(&o.model, "model", "", "review model (default from provider)")
	f.StringVar(&o.auditModel, "audit-model", "", "audit model (default from auditor)")
	f.BoolVar(&o.fast, "fast", false, "single pass, skip independent audit")
	f.BoolVar(&o.verbose, "verbose", false, "stream agent messages and tool activity to stderr")
	f.BoolVar(&o.doctor, "doctor", false, "check Codex and Claude sign-in")
	f.BoolVar(&o.work, "w", false, "unstaged tracked changes")
	f.BoolVar(&o.staged, "staged", false, "staged changes")
	f.BoolVar(&o.stdin, "stdin", false, "read a patch without repository context")
	f.BoolVar(&o.noCache, "no-cache", false, "disable cache reads and writes")
	f.BoolVar(&o.full, "full", false, "expand primary diffs and excerpts, then append the original patch")
	f.StringVar(&o.show, "show", "", "print one original hunk, e.g. H3 (offline)")
	f.BoolVar(&o.json, "json", false, "print the full report as indented JSON")
	f.StringVar(&o.html, "html", "", "save a standalone HTML review to a new file")
	f.StringVar(&o.context, "context", "", "PR description or issue context text file")
	f.StringVar(&o.ask, "ask", "", "answer a follow-up question about the review")
	f.BoolVar(&o.interactive, "i", false, "interactive follow-up questions and hunk navigation")
	f.IntVar(&o.jobs, "jobs", 2, "maximum parallel investigations for large diffs")
	f.DurationVar(&o.timeout, "timeout", 15*time.Minute, "review timeout")
	f.StringVar(&o.test, "test", "", "test command to run in Docker on both snapshots")
	f.StringVar(&o.image, "image", "", "local Docker image for --test (requires sh)")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			output(os.Stderr).usage(f)
		}
		return o, err
	}
	if o.provider == "" {
		o.provider = "auto"
	}
	o.rev = f.Arg(0)
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice == 0 && !o.work && !o.staged && o.rev == "" && !o.interactive {
		o.stdin = true
	}
	n := f.NArg()
	for _, v := range []bool{o.work, o.staged, o.stdin} {
		if v {
			n++
		}
	}
	if n > 1 {
		return o, errors.New("choose one revision, range, -w, --staged or --stdin")
	}
	if o.jobs < 1 || o.timeout <= 0 {
		return o, errors.New("jobs and timeout must be positive")
	}
	if o.fast && (o.provider == "both" || o.auditModel != "") {
		return o, errors.New("--fast skips the audit, remove --provider both or --audit-model")
	}
	if o.json && (o.ask != "" || o.interactive) || o.interactive && o.stdin {
		return o, errors.New("use terminal output and non-piped input for interactive review, omit --json for --ask")
	}
	if (o.image == "") != (o.test == "") || strings.HasPrefix(o.image, "-") || o.test != "" && o.stdin {
		return o, errors.New("--test and --image require each other and a repository snapshot")
	}
	return o, nil
}

func providers(ctx context.Context, o options, tmp string) ([]Client, error) {
	const probeTimeout = 20 * time.Second
	var result []Client
	var problems []error
	for _, name := range []string{"codex", "claude"} {
		if !o.doctor && o.provider != "auto" && o.provider != "both" && o.provider != name {
			continue
		}
		check, stop := context.WithTimeout(ctx, probeTimeout)
		probe := begin(check, "provider", "Checking "+name+" sign-in")
		c, err := checkClient(check, tmp, name, o.model)
		if check.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("%s sign-in check timed out after %s", name, probeTimeout)
		}
		stop()
		if err != nil {
			if ctx.Err() != nil {
				probe.end(ctx.Err())
				return nil, ctx.Err()
			}
			if o.provider == "auto" && name == "codex" {
				probe.finish("skipped", err.Error()+" · trying claude")
			} else {
				probe.end(err)
			}
			problems = append(problems, err)
			if o.doctor {
				output(os.Stdout).status("error", name+" · "+err.Error())
			}
			continue
		}
		probe.finish("done", name+" · signed in with "+c.auth)
		if o.doctor {
			output(os.Stdout).status("ready", c.Version+" · signed in with "+c.auth)
		}
		c.verbose = o.verbose
		result = append(result, c)
		if !o.doctor && o.provider == "auto" {
			break
		}
	}
	if len(result) == 0 || o.provider == "both" && len(result) < 2 {
		if len(problems) == 0 {
			return nil, errors.New("provider must be auto, codex, claude or both")
		}
		return nil, errors.Join(problems...)
	}
	if !o.fast {
		if len(result) == 1 {
			result = append(result, result[0])
		} else {
			result[1].Model = ""
		}
		if o.auditModel != "" {
			result[1].Model = o.auditModel
		}
	}
	return result, nil
}

const protocol = "wiff-v2"

func cachePath(o options, in Input, clients []Client) string {
	if o.noCache || o.test != "" {
		return ""
	}
	root, ok := os.LookupEnv("WIFF_CACHE")
	if !ok {
		p, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		root = filepath.Join(p, "wiff")
	}
	if root == "" {
		return ""
	}
	var backends [][]string
	for _, c := range clients {
		backends = append(backends, backend(c.Name))
	}
	key := digest(encode([]any{protocol, guide, schema(reflect.TypeOf(Review{})), clients, backends, in}))
	return filepath.Join(root, key+".json")
}

func load(path string) (Review, bool) {
	var r Review
	if path == "" {
		return r, false
	}
	b, e := os.ReadFile(path)
	if e != nil {
		return r, false
	}
	err := json.Unmarshal(b, &r)
	return r, err == nil
}

func store(path string, r Review) error {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "review-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(encode(r))
	e := f.Close()
	if err != nil {
		return err
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}

func run(ctx context.Context, o options) error {
	tmp, err := os.MkdirTemp("", "wiff-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if o.doctor {
		_, err = providers(ctx, o, tmp)
		return err
	}
	if o.show == "" {
		var stop func()
		ctx, stop = withActivity(ctx, output(os.Stderr))
		defer stop()
	}
	deadline, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	source := o.rev
	switch {
	case o.stdin:
		source = "patch from stdin"
	case o.work:
		source = "unstaged changes"
	case o.staged:
		source = "staged changes"
	case source == "":
		source = "HEAD"
	}
	// Don't repaint a live status row over a patch being typed or pasted.
	var changes *activity
	if o.stdin && term.IsTerminal(int(os.Stdin.Fd())) {
		progress("input", "Paste a patch, then press Ctrl-D on a new line to review it")
	} else {
		changes = begin(deadline, "changes", "Reading "+source)
	}
	if o.context != "" {
		b, e := os.ReadFile(o.context)
		if e != nil {
			changes.end(e)
			return e
		}
		o.context = string(b)
	}
	in, r, err := collect(deadline, o, tmp)
	if err != nil {
		changes.end(err)
		return err
	}
	files := make(map[string]bool)
	for _, h := range in.Hunks {
		files[h.File] = true
	}
	changes.finish("done", source+" · "+quantity(len(files), "file")+" · "+quantity(len(in.Hunks), "hunk"))
	renderDiffs := func(hunks []Hunk) diffViews {
		views, err := highlight(ctx, tmp, hunks)
		if err != nil {
			progress("warning", "Using plain diffs · "+err.Error())
		}
		return views
	}
	if o.show != "" {
		out := output(os.Stdout)
		for _, h := range in.Hunks {
			if h.ID != o.show {
				continue
			}
			var views diffViews
			if out.color {
				views = renderDiffs([]Hunk{h})
			}
			out.hunk(h, views[h.ID], "")
			return nil
		}
		return fmt.Errorf("unknown hunk %s", o.show)
	}
	clients, err := providers(deadline, o, tmp)
	if err != nil {
		return err
	}
	dir := filepath.Join(tmp, "review")
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	key := cachePath(o, in, clients)
	report := Report{}
	if saved, ok := load(key); ok && in.citedFiles(r, tmp, saved) == nil {
		if excerpts, e := validate(saved, in.Hunks, tmp); e == nil {
			report = Report{in, saved, excerpts, clients, "cached"}
			progress("cached", "Reusing saved review")
		}
	}
	if report.Summary == "" || o.ask != "" || o.interactive {
		if err = in.prepare(r, dir); err != nil {
			return err
		}
		if o.test != "" {
			for _, name := range []string{"base", "head"} {
				step := begin(deadline, "test "+name, "Running in Docker")
				t, e := sandbox(deadline, dir, name, o.image, o.test)
				if e != nil {
					step.end(e)
					return e
				}
				if t.Exit != 0 {
					step.finish("warning", fmt.Sprintf("exit %d · continuing review", t.Exit))
				} else {
					step.finish("done", "Tests passed")
				}
				in.Tests = append(in.Tests, t)
			}
		}
		for name, b := range map[string][]byte{"history.txt": []byte(in.History), "context.txt": []byte(in.Context), "tests.json": encode(in.Tests)} {
			if err = os.WriteFile(filepath.Join(dir, name), b, 0400); err != nil {
				return err
			}
		}
	}
	if report.Summary == "" {
		report, err = review(deadline, o, dir, in, clients)
		if err != nil {
			return err
		}
		if err = store(key, report.Review); err != nil {
			progress("warning", "Could not save review · "+err.Error())
		}
	}
	out := output(os.Stdout)
	var views diffViews
	if o.html != "" || !o.json && out.color {
		hunks := in.Hunks
		if o.html == "" && !o.full && !o.interactive {
			hunks = inlineEvidence(report)
		}
		views = renderDiffs(hunks)
	}
	if o.html != "" {
		if err = writeHTML(o.html, report, views); err != nil {
			return err
		}
	}
	if o.json {
		return jsonReport(os.Stdout, report)
	}
	folded := out.review(report, views, o.full)
	if o.ask == "" && !o.interactive {
		if folded != "" {
			fmt.Fprintln(out)
			out.paragraph("", out.paint("2", "Longer diffs are folded. Rerun with --show "+folded+" to open one, --full for everything, or -i to browse and ask questions."))
		}
		return nil
	}
	if err = os.WriteFile(filepath.Join(dir, "review.json"), encode(report.Review), 0400); err != nil {
		return err
	}
	var history []exchange
	question := func(q string) error {
		c, stop := context.WithTimeout(ctx, o.timeout)
		defer stop()
		return ask(c, clients[0], dir, report, q, &history)
	}
	if o.ask != "" {
		if err = question(o.ask); err != nil {
			return err
		}
	}
	if o.interactive {
		s := bufio.NewScanner(os.Stdin)
		prompt := output(os.Stderr)
		idx := indexHunks(report)
		for {
			fmt.Fprint(prompt, "\n", prompt.paint("1;36", "wiff"), prompt.paint("2", "  Hn · /diff · /quit · ask a question"), " › ")
			if !s.Scan() {
				return s.Err()
			}
			q := strings.TrimSpace(s.Text())
			out = output(os.Stdout)
			switch {
			case q == "":
				continue
			case q == "/quit":
				return nil
			case q == "/diff":
				out.original(in, views)
			case idx[q].ID != "":
				out.hunk(idx[q], views[q], "")
			default:
				if err = question(q); err != nil && ctx.Err() == nil {
					reportError(err, o.timeout)
				}
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	return nil
}

func reportError(err error, timeout time.Duration) {
	switch {
	case errors.Is(err, context.Canceled):
		progress("canceled", "Stopped by user")
	case errors.Is(err, context.DeadlineExceeded):
		progress("error", fmt.Sprintf("Reached the %s time limit · use --timeout to allow more time", timeout))
	default:
		progress("error", err.Error())
	}
}

func main() {
	o, err := parse(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err == nil {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		err = run(ctx, o)
		cancel()
	}
	if err != nil {
		reportError(err, o.timeout)
		os.Exit(1)
	}
}
