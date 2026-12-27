package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

type console struct {
	io.Writer
	width int
	color bool
	light bool
	brief bool // Fold long evidence and clip unchanged lines.
}

func output(file *os.File) console {
	c := console{Writer: file}
	fd := int(file.Fd())
	if !term.IsTerminal(fd) || os.Getenv("TERM") == "dumb" {
		return c
	}
	c.width, _, _ = term.GetSize(fd)
	c.color = os.Getenv("NO_COLOR") == ""
	bg := os.Getenv("COLORFGBG")
	c.light = strings.HasSuffix(bg, ";15") || strings.HasSuffix(bg, ";7")
	return c
}

func (c console) paint(code, text string) string {
	text = clean(text)
	if !c.color || code == "" {
		return text
	}
	return "\033[" + code + "m" + text + "\033[0m"
}

// Keep wrapped text aligned with the first word, even with styled labels.
func (c console) paragraph(prefix, text string) {
	// Wordwrap always breaks after a hyphen, which splits flags and paths.
	text = ansi.Wordwrap(strings.ReplaceAll(text, "-", "\u2011"), min(c.width, 100)-ansi.StringWidth(prefix), "")
	c.aligned(prefix, strings.ReplaceAll(text, "\u2011", "-"))
}

func (c console) aligned(prefix, text string) {
	indent := ansi.StringWidth(prefix)
	fmt.Fprintln(c, prefix+strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", indent)))
}

func (c console) usage(f *flag.FlagSet) {
	fmt.Fprintln(c, c.paint("1", "wiff"), "[flags] [revision | base..head | main...HEAD]")
	fmt.Fprintln(c, "\n"+c.paint("1", "Examples"))
	example := func(command, help string) {
		c.paragraph("  "+c.paint("36", fmt.Sprintf("%-32s", command)), help)
	}
	example("wiff", "Review the latest commit")
	example("wiff --provider both --staged", "Review with Codex, audit with Claude")
	example("git diff | wiff", "Review a patch without repository access")
	fmt.Fprintln(c, "\n"+c.paint("1", "Options"))
	f.VisitAll(func(opt *flag.Flag) {
		key := "--" + opt.Name
		if len(opt.Name) == 1 {
			key = "-" + opt.Name
		}
		arg, help := flag.UnquoteUsage(opt)
		if arg != "" {
			key += " " + arg
		}
		if opt.DefValue != "" && opt.DefValue != "false" {
			help += " (default " + opt.DefValue + ")"
		}
		c.paragraph("  "+c.paint("36", fmt.Sprintf("%-23s", key)), clean(help))
	})
}

func (c console) status(stage, message string) {
	style := "36"
	switch stage {
	case "warning":
		style = "33"
	case "error":
		style = "1;31"
	case "saved", "cached", "ready":
		style = "32"
	}
	// Format a whole event before writing so concurrent jobs stay legible.
	label := c.paint("1", "wiff") + "  " + c.paint(style, fmt.Sprintf("%-9s", stage))
	c.paragraph(label+"  ", clean(message))
}

func progress(stage, message string) {
	output(os.Stderr).status(stage, message)
}

func quantity(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return fmt.Sprintf("%d %s", n, word)
}

// Limits on the diff rows a brief review shows, per hunk and in total.
const (
	hunkRows   = 24
	reviewRows = 60
)

// A terminal gets concerns first, then a short walkthrough with small hunks
// inline. Full and redirected reviews keep every primary hunk and excerpt.
// It reports the first hunk it folded, if any.
func (c console) review(r Report, views diffViews, full bool) (folded string) {
	c.brief = c.width > 0 && !full
	idx := indexHunks(r)
	findings, unresolved := count(r)
	if c.color {
		fmt.Fprintln(c)
	}
	c.paragraph("", c.paint("1", r.Summary))
	fmt.Fprintln(c, c.paint("2", fmt.Sprintf("%s · %s · %d unresolved · %s",
		quantity(len(idx), "hunk"), quantity(findings, "concern"), unresolved, identity(r))))
	for _, t := range r.Tests {
		style := "32"
		if t.Exit != 0 {
			style = "31"
		}
		fmt.Fprintf(c, "%s  %s\n", c.paint(style, fmt.Sprintf("%s test · exit %d", t.Side, t.Exit)), clean(t.Command))
	}
	c.concerns(r.Groups, idx)
	room := reviewRows
	for i, g := range r.Groups {
		fmt.Fprintln(c)
		number := fmt.Sprintf("%d.  ", i+1)
		indent := strings.Repeat(" ", len(number))
		c.paragraph(c.paint("36", number), c.paint("1", g.Title))
		c.paragraph(indent, clean(g.Explanation))
		for _, q := range g.Questions {
			c.paragraph(indent+c.paint("1;35", "?")+"  ", clean(q))
		}
		if len(g.Citations) > 0 && c.brief {
			c.paragraph(indent, c.paint("2", "See "+sources(g.Citations)))
		}
		for _, ref := range g.Citations {
			if !c.brief {
				c.citation(ref, r.Excerpts[ref])
			}
		}
		for _, id := range g.Unresolved {
			c.hunk(idx[id], views[id], "Unresolved")
		}
		listing := false
		for _, id := range g.Primary {
			var b strings.Builder
			block := c
			block.Writer = &b
			block.hunk(idx[id], views[id], "Evidence")
			rows := strings.Count(ansi.Hardwrap(b.String(), c.width, true), "\n")
			if c.brief && rows > min(hunkRows, room) {
				if !listing {
					fmt.Fprintln(c)
				}
				fmt.Fprintln(c, c.title(idx[id], views[id], ""))
				listing = true
				if folded == "" {
					folded = id
				}
				continue
			}
			listing = false
			room -= rows
			io.WriteString(c, b.String())
		}
		if len(g.Supporting)+len(g.Mechanical) > 0 && !listing {
			fmt.Fprintln(c)
		}
		if len(g.Supporting) > 0 {
			c.paragraph(c.paint("2", "Supporting  "), c.paint("2", located(g.Supporting, idx)))
		}
		if len(g.Mechanical) > 0 {
			c.paragraph(c.paint("2", "Mechanical  "), c.paint("2", strings.Join(g.Mechanical, "  ")))
		}
	}
	if full {
		c.original(r.Input, views)
	}
	return folded
}

func (c console) concerns(groups []Group, idx map[string]Hunk) {
	var all []Finding
	for _, g := range groups {
		all = append(all, g.Findings...)
	}
	rank := []string{"high", "medium", "low"}
	slices.SortStableFunc(all, func(a, b Finding) int {
		return slices.Index(rank, a.Severity) - slices.Index(rank, b.Severity)
	})
	for _, f := range all {
		style := map[string]string{"high": "1;31", "medium": "1;33", "low": "1;36"}[f.Severity]
		fmt.Fprintln(c)
		c.paragraph(c.paint(style, f.Severity)+"  ", c.paint("2", located(f.Evidence, idx)))
		c.paragraph("  ", clean(f.Concern))
	}
}

// Name the file beside each ID so a reader needn't look the ID up.
func located(ids []string, idx map[string]Hunk) string {
	var names []string
	for _, id := range ids {
		names = append(names, id+" "+path.Base(idx[id].name()))
	}
	return strings.Join(names, " · ")
}

// Shorten head/file.go#1-9 and head/file.go#20-30 to file.go:1-9, 20-30.
func sources(refs []string) string {
	var b strings.Builder
	last := ""
	for _, ref := range refs {
		i := strings.LastIndex(ref, "#")
		file, lines := strings.TrimPrefix(ref[:i], "head/"), ref[i+1:]
		switch {
		case file == last:
			b.WriteString(", " + lines)
		case last == "":
			b.WriteString(file + ":" + lines)
		default:
			b.WriteString(" · " + file + ":" + lines)
		}
		last = file
	}
	return b.String()
}

func (c console) citation(ref, excerpt string) {
	fmt.Fprintln(c, "\n"+c.paint("2", ref))
	m := citePattern.FindStringSubmatch(ref)
	if c.width == 0 || m == nil {
		fmt.Fprintln(c, clean(excerpt))
		return
	}
	first, _ := strconv.Atoi(m[3])
	for i, line := range strings.Split(clean(excerpt), "\n") {
		gutter := fmt.Sprintf(" %*d  ", len(m[4]), first+i)
		line = strings.ReplaceAll(line, "\t", "    ")
		c.aligned(c.paint("2", gutter), ansi.Wrap(line, c.width-len(gutter)-1, ""))
	}
}

func (c console) title(h Hunk, v diffView, kind string) string {
	style := "36"
	if kind == "Unresolved" {
		style = "1;33"
	}
	if c.brief && kind == "Evidence" {
		kind = ""
	}
	label := c.paint(style, strings.TrimSpace(kind+" "+h.ID))
	if len(v.Rows) == 0 {
		return label + "  " + c.paint("1", h.name())
	}
	return fmt.Sprintf("%s  %s  %s %s", label, c.paint("1", v.Name),
		c.paint("92", fmt.Sprintf("+%d", v.Adds)), c.paint("91", fmt.Sprintf("-%d", v.Dels)))
}

func (c console) hunk(h Hunk, v diffView, kind string) {
	if kind == "" && !c.color {
		fmt.Fprintln(c, clean(h.patch()))
		return
	}
	if !c.color {
		v = diffView{}
	}
	fmt.Fprintln(c, "\n"+c.title(h, v, kind))
	if len(v.Rows) == 0 {
		c.patch(strings.TrimPrefix(h.Text, h.File+"\n"))
		return
	}
	c.rows(v)
}

func (c console) patch(text string) {
	for _, s := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fmt.Fprintln(c, c.paint(map[string]string{"add": "32", "del": "31", "meta": "36"}[lineType(s)], s))
	}
}

func (c console) original(in Input, views diffViews) {
	if !c.color {
		fmt.Fprintln(c, clean(in.Diff))
		return
	}
	for _, block := range views.original(in) {
		if block.Raw != "" {
			c.patch(block.Raw)
		}
		c.rows(block.View)
	}
}

func lineNumber(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func (c console) rows(v diffView) {
	for _, row := range v.Rows {
		if row.Sign == "" {
			meta := c.paint("2", row.Meta)
			if c.brief {
				meta = ansi.Truncate(meta, c.width-1, "…")
			}
			fmt.Fprintln(c, meta)
			continue
		}
		var b strings.Builder
		gutter, bg, mark := "2", "", ""
		switch row.Sign {
		case "+":
			gutter, bg, mark = "92", "16;43;34", "26;85;56"
			if c.light {
				gutter, bg, mark = "32", "228;249;235", "171;235;193"
			}
		case "-":
			gutter, bg, mark = "91", "57;27;33", "106;40;51"
			if c.light {
				gutter, bg, mark = "31", "255;235;233", "255;194;190"
			}
		}
		g := fmt.Sprintf(" %*s %*s  %s ", v.Width, lineNumber(row.Old), v.Width, lineNumber(row.New), row.Sign)
		lastBG := ""
		for _, t := range row.Tokens {
			background, fg := bg, t.Dark
			if t.Changed {
				background = mark
			}
			if c.light {
				fg = t.Light
			}
			if background != lastBG {
				fmt.Fprintf(&b, "\033[48;2;%sm", background)
				lastBG = background
			}
			if rgb, err := strconv.ParseUint(fg, 16, 24); err == nil {
				fmt.Fprintf(&b, "\033[38;2;%d;%d;%dm", rgb>>16, rgb>>8&255, rgb&255)
			}
			b.WriteString(strings.ReplaceAll(t.Text, "\t", "    "))
		}
		width, fill := c.width-len(g)-1, ""
		if bg != "" {
			fill = "\033[48;2;" + bg + "m\033[K"
		}
		text := ansi.Wrap(b.String(), width, "")
		if c.brief && bg == "" {
			text = ansi.Truncate(b.String(), max(1, width), "…")
		}
		fmt.Fprint(c, c.paint(gutter, g))
		mark = ""
		for i, line := range strings.Split(text, "\n") {
			if i > 0 {
				// The fill replaced any changed-word background still open.
				fmt.Fprint(c, "\n"+strings.Repeat(" ", len(g))+mark)
			}
			fmt.Fprint(c, line+fill)
			if j := strings.LastIndex(line, "\033[48;2;"); j >= 0 {
				mark = line[j : j+strings.IndexByte(line[j:], 'm')+1]
			}
		}
		fmt.Fprintln(c, "\033[0m")
	}
}
