package main

import (
	_ "embed"
	"fmt"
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

func show(in Input, id string) error {
	for _, h := range in.Hunks {
		if h.ID == id {
			fmt.Println(clean(h.patch()))
			return nil
		}
	}
	return fmt.Errorf("unknown hunk %s", id)
}

func indexHunks(r Report) map[string]Hunk {
	idx := map[string]Hunk{}
	for _, h := range r.Hunks {
		idx[h.ID] = h
	}
	return idx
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

func render(r Report, full bool) {
	st, _ := os.Stdout.Stat()
	color := st != nil && st.Mode()&os.ModeCharDevice != 0 && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	terminal(os.Stdout, r, full, color)
}

func terminal(w io.Writer, r Report, full, color bool) {
	paint := func(code, s string) string {
		s = clean(s)
		if !color || code == "" {
			return s
		}
		return "\033[" + code + "m" + s + "\033[0m"
	}
	idx := indexHunks(r)
	findings, unresolved := count(r)
	fmt.Fprintln(w, paint("1", r.Summary))
	fmt.Fprintf(w, "%d hunks · %d concerns · %d unresolved · %s\n", len(idx), findings, unresolved, identity(r))
	for _, t := range r.Tests {
		fmt.Fprintf(w, "%s test exit %d  %s\n", t.Side, t.Exit, clean(t.Command))
	}
	for i, g := range r.Groups {
		fmt.Fprintf(w, "\n%s\n%s\n", paint("1;36", fmt.Sprintf("%d. %s", i+1, g.Title)), clean(g.Explanation))
		for _, f := range g.Findings {
			fmt.Fprintln(w, paint("33", f.Severity+" ["+strings.Join(f.Evidence, ", ")+"] "+f.Concern))
		}
		for _, q := range g.Questions {
			fmt.Fprintln(w, paint("35", "? "+q))
		}
		for _, ref := range g.Citations {
			fmt.Fprintln(w, paint("2", ref))
			fmt.Fprintln(w, clean(r.Excerpts[ref]))
		}
		for _, list := range []struct {
			kind   string
			ids    []string
			expand bool
		}{
			{"Unresolved", g.Unresolved, true}, {"Evidence", g.Primary, true}, {"Supporting", g.Supporting, false}, {"Mechanical", g.Mechanical, false},
		} {
			if len(list.ids) == 0 {
				continue
			}
			if !list.expand {
				fmt.Fprintf(w, "%s  %s\n", list.kind, strings.Join(list.ids, " "))
				continue
			}
			for _, id := range list.ids {
				h := idx[id]
				fmt.Fprintln(w, paint("1", list.kind+" · "+id+" · "+h.File))
				for _, s := range strings.Split(strings.TrimSuffix(h.Text, "\n"), "\n") {
					fmt.Fprintln(w, paint(map[string]string{"add": "32", "del": "31", "meta": "36"}[lineType(s)], s))
				}
			}
		}
	}
	if full {
		fmt.Fprintln(w, clean(r.Diff))
	}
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

func htmlReport(w io.Writer, r Report) error {
	idx := indexHunks(r)
	t, err := template.New("report").Funcs(template.FuncMap{
		"get":  func(id string) Hunk { return idx[id] },
		"inc":  func(i int) int { return i + 1 },
		"join": strings.Join, "clean": clean, "kind": lineType,
		"lines": func(s string) []string { return strings.Split(strings.TrimSuffix(clean(s), "\n"), "\n") },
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

func writeHTML(path string, r Report) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = htmlReport(file, r)
	closeErr := file.Close()
	if err != nil {
		os.Remove(path)
		return err
	}
	if closeErr == nil {
		fmt.Fprintln(os.Stderr, "wiff  saved", path)
	}
	return closeErr
}
