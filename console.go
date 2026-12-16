package main

import (
	"flag"
	"fmt"
	"io"
	"os"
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
	text = ansi.Wordwrap(text, min(c.width, 100)-ansi.StringWidth(prefix), "")
	c.aligned(prefix, text)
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

func (c console) review(r Report, views diffViews, full bool) {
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
	for i, g := range r.Groups {
		fmt.Fprintln(c)
		c.paragraph(c.paint("36", fmt.Sprintf("%d.  ", i+1)), c.paint("1", g.Title))
		c.paragraph("", clean(g.Explanation))
		for _, f := range g.Findings {
			style := map[string]string{"high": "1;31", "medium": "1;33", "low": "1;36"}[f.Severity]
			c.paragraph("  "+c.paint(style, f.Severity)+"  ", clean(f.Concern)+"  "+c.paint("2", "["+strings.Join(f.Evidence, ", ")+"]"))
		}
		for _, q := range g.Questions {
			c.paragraph(c.paint("1;35", "  ?  "), clean(q))
		}
		for _, ref := range g.Citations {
			c.citation(ref, r.Excerpts[ref])
		}
		for _, id := range g.Unresolved {
			c.hunk(idx[id], views[id], "Unresolved")
		}
		for _, id := range g.Primary {
			c.hunk(idx[id], views[id], "Evidence")
		}
		if len(g.Supporting) > 0 {
			fmt.Fprintln(c, c.paint("2", "Supporting  "+strings.Join(g.Supporting, "  ")))
		}
		if len(g.Mechanical) > 0 {
			fmt.Fprintln(c, c.paint("2", "Mechanical  "+strings.Join(g.Mechanical, "  ")))
		}
	}
	if full {
		c.original(r.Input, views)
	}
}

func (c console) citation(ref, excerpt string) {
	fmt.Fprintln(c, c.paint("2", ref))
	fmt.Fprintln(c, clean(excerpt))
}

func (c console) hunk(h Hunk, v diffView, kind string) {
	if kind == "" && !c.color {
		fmt.Fprintln(c, clean(h.patch()))
		return
	}
	style := "36"
	if kind == "Unresolved" {
		style = "1;33"
	}
	label := c.paint(style, strings.TrimSpace(kind+" "+h.ID))
	if !c.color || len(v.Rows) == 0 {
		fmt.Fprintf(c, "\n%s  %s\n", label, c.paint("1", h.File))
		c.patch(strings.TrimPrefix(h.Text, h.File+"\n"))
		return
	}
	fmt.Fprintf(c, "\n%s  %s  %s %s\n", label, c.paint("1", v.Name),
		c.paint("92", fmt.Sprintf("+%d", v.Adds)), c.paint("91", fmt.Sprintf("-%d", v.Dels)))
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
			fmt.Fprintln(c, c.paint("2", row.Meta))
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
		line := ansi.Hardwrap(b.String(), c.width-len(g)-1, true)
		line = strings.ReplaceAll(line, "\n", "\n"+strings.Repeat(" ", len(g)))
		if bg != "" {
			line += "\033[48;2;" + bg + "m\033[K"
		}
		fmt.Fprintln(c, c.paint(gutter, g)+line+"\033[0m")
	}
}
