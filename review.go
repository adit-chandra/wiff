package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type Finding struct {
	Severity string   `json:"severity"`
	Concern  string   `json:"concern"`
	Evidence []string `json:"evidence"`
}

type Group struct {
	Title       string    `json:"title"`
	Explanation string    `json:"explanation"`
	Primary     []string  `json:"primary"`
	Supporting  []string  `json:"supporting"`
	Mechanical  []string  `json:"mechanical"`
	Unresolved  []string  `json:"unresolved"`
	Citations   []string  `json:"citations"`
	Findings    []Finding `json:"findings"`
	Questions   []string  `json:"questions"`
}

type Review struct {
	Summary string  `json:"summary"`
	Groups  []Group `json:"groups"`
}

type Report struct {
	Input
	Review
	Excerpts map[string]string `json:"excerpts"`
	Clients  []Client          `json:"clients"`
	Duration string            `json:"duration"`
}

type Answer struct {
	Answer    string   `json:"answer"`
	Evidence  []string `json:"evidence"`
	Citations []string `json:"citations"`
}

var citePattern = regexp.MustCompile(`^(head|base)/(.+)#([1-9][0-9]*)-([1-9][0-9]*)$`)

func excerpt(dir, ref string) (string, error) {
	matches := citePattern.FindStringSubmatch(ref)
	bad := fmt.Errorf("invalid citation %q, use head/path#1-2 or base/path#1-1", ref)
	if matches == nil || !filepath.IsLocal(matches[2]) || filepath.Clean(matches[2]) != matches[2] {
		return "", bad
	}
	a, e1 := strconv.Atoi(matches[3])
	b, e2 := strconv.Atoi(matches[4])
	if e1 != nil || e2 != nil || b < a || b-a >= 40 {
		return "", bad
	}
	f, err := os.OpenInRoot(filepath.Join(dir, matches[1]), matches[2])
	if err != nil {
		return "", bad
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 8<<20+1))
	if err != nil || len(data) > 8<<20 || !utf8.Valid(data) || slices.Contains(data, byte(0)) {
		return "", bad
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if b > len(lines) || len(data) == 0 {
		return "", bad
	}
	return strings.Join(lines[a-1:b], "\n"), nil
}

func validate(r Review, hunks []Hunk, dir string) (map[string]string, error) {
	if strings.TrimSpace(r.Summary) == "" {
		return nil, errors.New("missing summary")
	}
	remaining := map[string]bool{}
	for _, h := range hunks {
		remaining[h.ID] = true
	}
	excerpts := map[string]string{}
	for _, g := range r.Groups {
		if strings.TrimSpace(g.Title) == "" || strings.TrimSpace(g.Explanation) == "" {
			return nil, errors.New("missing title or explanation")
		}
		ids := map[string]bool{}
		for _, list := range [][]string{g.Primary, g.Supporting, g.Mechanical, g.Unresolved} {
			for _, id := range list {
				if !remaining[id] {
					return nil, fmt.Errorf("duplicate or unknown hunk %q", id)
				}
				delete(remaining, id)
				ids[id] = true
			}
		}
		if len(ids) == 0 {
			return nil, fmt.Errorf("group %q has no hunks", g.Title)
		}
		for _, f := range g.Findings {
			if !slices.Contains([]string{"high", "medium", "low"}, f.Severity) || strings.TrimSpace(f.Concern) == "" || len(f.Evidence) == 0 {
				return nil, errors.New("finding needs severity, concern and evidence")
			}
			for _, id := range f.Evidence {
				if !ids[id] {
					return nil, fmt.Errorf("finding evidence %q outside group", id)
				}
			}
		}
		for _, c := range g.Citations {
			text, err := excerpt(dir, c)
			if err != nil {
				return nil, err
			}
			excerpts[c] = text
		}
	}
	if len(remaining) > 0 {
		var missing []string
		for _, h := range hunks {
			if remaining[h.ID] {
				missing = append(missing, h.ID)
			}
		}
		return nil, fmt.Errorf("unassigned hunks %s", strings.Join(missing, ", "))
	}
	return excerpts, nil
}

func batches(hunks []Hunk) [][]Hunk {
	var out [][]Hunk
	start, size := 0, 0
	for i, h := range hunks {
		if i > start && (i-start >= 100 || size+len(h.Text) > 160000 || (h.File != hunks[i-1].File && (size > 95000 || i-start >= 65))) {
			out = append(out, hunks[start:i])
			start = i
			size = 0
		}
		size += len(h.Text)
	}
	return append(out, hunks[start:])
}

func background(in Input) string {
	var b strings.Builder
	if in.Base == "" {
		b.WriteString("Piped input. No snapshots or history. Use no citations.\n")
	} else {
		fmt.Fprintf(&b, "Snapshots base/ %s and head/ %s. Commit subjects in history.txt.\n", in.Base, in.Head)
	}
	if in.Context != "" {
		b.WriteString("See context.txt for user-provided PR or issue context.\n")
	}
	if len(in.Tests) > 0 {
		b.WriteString("See tests.json for the two sandbox executions. Report discrepancies.\n")
	}
	return b.String()
}

func request(in Input, hs []Hunk) string {
	var ids, b strings.Builder
	for _, h := range hs {
		fmt.Fprintf(&ids, "%s ", h.ID)
		fmt.Fprintf(&b, "\n%s %s", h.ID, h.patch())
	}
	p := guide + "\n" + background(in) + "Your assigned IDs are " + ids.String() + "\n"
	if b.Len() < 45000 {
		p += "Patch data follows.\n" + b.String()
	} else {
		p += "Read the assigned changes/*.diff files in this folder."
	}
	return p
}

func analyze(ctx context.Context, c Client, dir string, step *activity, in Input, job investigation, prior *Review) (Review, error) {
	hs := job.hunks
	base := request(in, hs)
	if job.focus != "" {
		base += "\nYou see only part of this patch in your assignment. Consult catalog.txt before making claims about other areas. Investigate the assigned area and follow related changes as needed. Focus data: " + job.focus
	}
	p := base
	if prior != nil {
		p += "\nIndependently audit the patch against the draft below. Look especially for unsupported claims, hidden exceptions among mechanical or supporting changes, missed contracts, unmentioned behavior in multi-change hunks and false positives. Return a complete corrected review, retaining sound evidence. Draft data follows.\n" + string(encode(prior))
	}
	var err error
	for range maxAttempts {
		var result Review
		if err = c.infer(ctx, dir, step, p, &result, err); err != nil {
			return Review{}, err
		}
		if _, err = validate(result, hs, dir); err == nil {
			return result, nil
		}
		p = base + "\nRepair this review. Keep all valid assignments and claims. Validation failed with " + err.Error() + "\n" + string(encode(result))
	}
	return Review{}, fmt.Errorf("invalid review after repairs: %w", err)
}

// Synthesis can correct a claim after seeing all areas together. Only
// presentation and findings can change. Assignment and citations stay fixed.
type Correction struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Explanation string    `json:"explanation"`
	Findings    []Finding `json:"findings"`
	Questions   []string  `json:"questions"`
}

type Overview struct {
	Summary     string       `json:"summary"`
	Order       []string     `json:"order"`
	Corrections []Correction `json:"corrections"`
}

func synthesize(ctx context.Context, c Client, dir string, in Input, parts []Review) (result Review, err error) {
	if len(parts) == 1 {
		return parts[0], nil
	}
	index := map[string]Group{}
	for _, part := range parts {
		for _, g := range part.Groups {
			index[fmt.Sprintf("G%d", len(index)+1)] = g
		}
	}
	file := filepath.Join(dir, "groups.json")
	if err := os.WriteFile(file, encode(index), 0400); err != nil {
		return Review{}, err
	}
	p := guide + "\n" + background(in) + "Override the review output format for synthesis. Read groups.json and catalog.txt. Trace interactions across groups. Return a single headline under 30 words that names the most important behavior or concern. Supply every group ID (G1 etc.) exactly once in order of review priority. Cross-check claims against the entire change. Fix mistakes and conflicting or redundant statements in corrections. For each affected group give its ID and the complete replacement title, explanation, findings and questions. Preserve valid findings and use only that group's hunk IDs for finding evidence. Use [] for corrections if none. Do not use internal group IDs in prose or include a changelog. Avoid unnecessary questions."
	step := begin(ctx, "synthesis", c.Name+" · "+quantity(len(parts), "review"))
	defer func() { step.end(err) }()
	for range maxAttempts {
		var o Overview
		if err = c.infer(ctx, dir, step, p, &o, err); err != nil {
			return Review{}, err
		}
		if result, err = ordered(index, o); err == nil {
			if _, err = validate(result, in.Hunks, dir); err == nil {
				return result, nil
			}
		}
		p += "\nRepair this overview (" + err.Error() + "):\n" + string(encode(o))
	}
	return Review{}, err
}

func ordered(index map[string]Group, o Overview) (Review, error) {
	r := Review{Summary: o.Summary}
	if len(o.Order) == 0 || len(o.Order) != len(index) || strings.TrimSpace(o.Summary) == "" {
		return r, errors.New("incomplete synthesis")
	}
	changes := map[string]Correction{}
	for _, edit := range o.Corrections {
		_, exists := index[edit.ID]
		if !exists || changes[edit.ID].ID != "" {
			return r, fmt.Errorf("invalid correction %q", edit.ID)
		}
		changes[edit.ID] = edit
	}
	seen := map[string]bool{}
	for _, id := range o.Order {
		g, ok := index[id]
		if !ok || seen[id] {
			return r, fmt.Errorf("invalid synthesis group %s", id)
		}
		if edit, ok := changes[id]; ok {
			g.Title, g.Explanation, g.Findings, g.Questions = edit.Title, edit.Explanation, edit.Findings, edit.Questions
		}
		r.Groups = append(r.Groups, g)
		seen[id] = true
	}
	return r, nil
}

func review(ctx context.Context, o options, dir string, in Input, clients []Client) (Report, error) {
	start := time.Now()
	hs, err := planWork(ctx, clients[0], dir, in)
	if err != nil {
		return Report{}, err
	}
	parts := make([]Review, len(hs))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, o.jobs)
	var wg sync.WaitGroup
	var fail error
	var once sync.Once
	for i, group := range hs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			var draft *Review
			for _, c := range clients {
				stage := "review"
				if draft != nil {
					stage = "audit"
				}
				job := fmt.Sprintf("%d/%d", i+1, len(hs))
				step := begin(ctx, stage+" "+job, c.Name+" · "+quantity(len(group.hunks), "hunk"))
				res, err := analyze(ctx, c, dir, step, in, group, draft)
				step.end(err)
				if err != nil {
					once.Do(func() { fail = err; cancel() })
					return
				}
				draft = &res
			}
			parts[i] = *draft
		}()
	}
	wg.Wait()
	if fail != nil {
		return Report{}, fail
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	result, err := synthesize(ctx, clients[len(clients)-1], dir, in, parts)
	if err != nil {
		return Report{}, err
	}
	excerpts, err := validate(result, in.Hunks, dir)
	if err != nil {
		return Report{}, err
	}
	return Report{in, result, excerpts, clients, time.Since(start).Round(time.Second).String()}, nil
}

type exchange struct {
	Question string
	Response Answer
}

func ask(ctx context.Context, c Client, dir string, r Report, q string, history *[]exchange) (err error) {
	p := guide + "\n" + background(r.Input) + "Override the review format. Answer this follow-up using the snapshots, review.json and changes/. Give exact evidence hunk IDs and optional source citations. State uncertainty. Previous exchanges and question data follow.\n" + string(encode(*history)) + "\n" + q
	step := begin(ctx, "ask", c.Name)
	defer func() {
		if err != nil {
			step.end(err)
		}
	}()
	var a Answer
	if err := c.infer(ctx, dir, step, p, &a, nil); err != nil {
		return err
	}
	if len(a.Evidence)+len(a.Citations) == 0 || strings.TrimSpace(a.Answer) == "" {
		return errors.New("answer lacks evidence")
	}
	for _, id := range a.Evidence {
		if !slices.ContainsFunc(r.Hunks, func(h Hunk) bool { return h.ID == id }) {
			return fmt.Errorf("unknown evidence %q", id)
		}
	}
	var b strings.Builder
	out := output(os.Stdout)
	out.Writer = &b
	out.paragraph(out.paint("1;36", "Answer  "), clean(a.Answer))
	if len(a.Evidence) > 0 {
		fmt.Fprintln(out, out.paint("2", "Evidence  "+strings.Join(a.Evidence, "  ")))
	}
	for _, ref := range a.Citations {
		text, err := excerpt(dir, ref)
		if err != nil {
			return err
		}
		out.citation(ref, text)
	}
	*history = append(*history, exchange{q, a})
	if len(*history) > 4 {
		*history = (*history)[1:]
	}
	step.end(nil)
	fmt.Print(b.String())
	return nil
}
