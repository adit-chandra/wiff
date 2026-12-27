package main

import (
	_ "embed"
	"encoding/json"
	"html/template"
	"io"
	"os"
	"strings"
	"unicode"
)

func clean(v string) string {
	return strings.Map(func(c rune) rune {
		if c != '\n' && c != '\t' && (unicode.IsControl(c) || unicode.Is(unicode.Bidi_Control, c)) {
			return '�'
		}
		return c
	}, v)
}

func indexHunks(r Report) map[string]Hunk {
	idx := map[string]Hunk{}
	for _, h := range r.Hunks {
		idx[h.ID] = h
	}
	return idx
}

// A normal terminal review only lists the other hunks by ID. Avoid sending
// potentially large generated changes to the highlighter in that case.
func inlineEvidence(r Report) []Hunk {
	idx := indexHunks(r)
	var hunks []Hunk
	for _, g := range r.Groups {
		for _, ids := range [][]string{g.Unresolved, g.Primary} {
			for _, id := range ids {
				hunks = append(hunks, idx[id])
			}
		}
	}
	return hunks
}

func jsonReport(w io.Writer, r Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func lineType(s string) string {
	switch {
	case strings.HasPrefix(s, "+"):
		return "add"
	case strings.HasPrefix(s, "-"):
		return "del"
	case strings.HasPrefix(s, "@@"), strings.HasPrefix(s, "diff --"):
		return "meta"
	}
	return ""
}

func count(r Report) (int, int) {
	var findings, unresolved int
	for _, g := range r.Groups {
		findings += len(g.Findings)
		unresolved += len(g.Unresolved)
	}
	return findings, unresolved
}

func identity(r Report) string {
	var names []string
	for _, c := range r.Clients {
		names = append(names, c.Name)
	}
	return strings.Join(names, " → ") + " · " + r.Duration
}

//go:embed review.html
var markup string

// Preserve long summaries in an expandable section without letting them
// push the first decision off the screen.
func headline(s string) (string, string) {
	s = strings.TrimSpace(clean(s))
	words := 0
	start := true
	for i, r := range s {
		if unicode.IsSpace(r) {
			if words >= 30 || r == '\n' || (i > 0 && s[i-1] == '.' && words >= 5) {
				return s[:i], strings.TrimSpace(s[i:])
			}
			start = true
		} else if start {
			words++
			start = false
		}
	}
	return s, ""
}

func htmlReport(w io.Writer, r Report, views diffViews) error {
	idx := indexHunks(r)
	t, err := template.New("report").Funcs(template.FuncMap{
		"original": views.original,
		"view":     func(id string) diffView { return views[id] },
		"number":   lineNumber,
		"quantity": quantity,
		"get":      func(id string) Hunk { return idx[id] },
		"inc":      func(i int) int { return i + 1 },
		"join":     strings.Join,
		"clean":    clean,
		"kind":     lineType,
		"lines":    func(s string) []string { return strings.Split(strings.TrimSuffix(clean(s), "\n"), "\n") },
	}).Parse(markup)
	if err != nil {
		return err
	}
	f, u := count(r)
	headline, more := headline(r.Summary)
	return t.Execute(w, struct {
		Report
		Findings, Unresolved int
		By, Headline, More   string
	}{r, f, u, identity(r), headline, more})
}

func writeHTML(path string, r Report, views diffViews) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = htmlReport(file, r, views)
	closeErr := file.Close()
	if err != nil {
		os.Remove(path)
		return err
	}
	if closeErr == nil {
		progress("saved", path)
	}
	return closeErr
}
