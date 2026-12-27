package main

import (
	"bytes"
	"encoding/json"
	"html"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestPierre(t *testing.T) {
	if _, err := fs.Stat(renderer, "renderer/bundle.mjs"); os.IsNotExist(err) {
		t.Skip("run go generate to test the bundled renderer")
	}
	raw := `diff --git i/client.go w/client.go
--- i/client.go
+++ w/client.go
@@ -48,3 +51,3 @@ func send() {
     if ready {
-        send(12)
+        send(24)
     }
@@ -97 +100 @@
-old
\ No newline at end of file
+new
diff --git a/index.html b/index.html
new file mode 100644
index 0000000..1a2b3c4
--- /dev/null
+++ b/index.html
@@ -0,0 +1,2 @@
+<script>alert("oops")</script>
+
diff --git a/logo.png b/logo.png
Binary files a/logo.png and b/logo.png differ
diff --git a/x b/x
@@ -1,2 +1,2 @@
-missing line
+still visible
`
	hs, err := splitDiff(raw)
	if err != nil || len(hs) != 5 {
		t.Fatal(hs, err)
	}
	views, err := highlight(t.Context(), t.TempDir(), hs)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 3 || views["H1"].Name != "client.go" || views["H2"].Width != 3 || views["H3"].Adds != 2 {
		t.Fatalf("unexpected hunk rendering: %+v", views)
	}
	first := views["H1"].Rows
	if len(first) != 5 || first[1].Old != 48 || first[1].New != 51 || first[2].Old != 49 || first[3].New != 52 {
		t.Fatalf("wrong line numbers: %+v", first)
	}
	r := Report{Input: Input{Hunks: hs, Diff: raw}, Review: valid()}
	r.Groups[0].Supporting = []string{"H2", "H3"}
	r.Groups[0].Mechanical = []string{"H4"}
	r.Groups[0].Unresolved = []string{"H5"}
	var b bytes.Buffer
	if err := htmlReport(&b, r, views); err != nil {
		t.Fatal(err)
	}
	page := b.String()
	if strings.Contains(page, "<script") || strings.Contains(page, "ZgotmplZ") ||
		strings.Count(page, `class="code"`) != 3 || !strings.Contains(page, `class="edit" style="color:#`) {
		t.Fatal("unsafe or missing highlighted HTML")
	}
	_, patch, ok := strings.Cut(page, `id="original"`)
	_, patch, _ = strings.Cut(patch, `<pre class="patch">`)
	patch, _, _ = strings.Cut(patch, "</pre>")
	if got := html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(patch, "")); !ok || got != raw {
		t.Fatalf("original patch changed: %q", got)
	}
	b.Reset()
	c := console{Writer: &b, width: 90, color: true}
	c.original(r.Input, views)
	got := ansi.Strip(b.String())
	for _, want := range []string{"send(24)", "No newline at end of file", "new file mode 100644", "Binary files", "+still visible"} {
		if strings.Count(got, want) != 1 {
			t.Fatalf("lost or duplicated %q in %s", want, got)
		}
	}
	if !strings.Contains(b.String(), "\x1b[38;2;") || !strings.Contains(b.String(), "\x1b[48;2;") {
		t.Fatal("missing terminal highlighting")
	}
}

func TestUnifiedPierre(t *testing.T) {
	if _, err := fs.Stat(renderer, "renderer/bundle.mjs"); os.IsNotExist(err) {
		t.Skip("run go generate to test the bundled renderer")
	}
	raw := "--- old.py\n+++ new.py\n@@ -1 +2 @@\n-old\n+print('\\n')\x1b]52;c;foo\a\u202e\n"
	hs, err := splitDiff(raw)
	if err != nil {
		t.Fatal(err)
	}
	v, err := highlight(t.Context(), t.TempDir(), hs)
	if err != nil || v["H1"].Name != "old.py → new.py" {
		t.Fatal(v, err)
	}
	var b bytes.Buffer
	console{Writer: &b, color: true}.hunk(hs[0], v["H1"], "")
	if strings.Contains(b.String(), "\x1b]") || strings.ContainsAny(b.String(), "\u202e\a") || !strings.Contains(ansi.Strip(b.String()), "print(") {
		t.Fatal(b.String())
	}
	b.Reset()
	console{Writer: &b}.hunk(hs[0], v["H1"], "")
	if b.String() != clean(hs[0].patch())+"\n" {
		t.Fatal("redirected --show changed", b.String())
	}
}

func TestHunkMismatch(t *testing.T) {
	for _, s := range []string{"-abc\n+def\n", "+def\n", "+abc\n"} {
		v := diffView{Rows: []diffRow{{Sign: "-", Tokens: []diffToken{{Text: "abc"}}}}}
		if v.match(s) {
			t.Fatalf("accepted %q", s)
		}
	}
}

func TestConsole(t *testing.T) {
	var b bytes.Buffer
	out := console{Writer: &b, color: true, width: 38}
	out.status("review", "1/2 · codex · 1 hunk\ncontinuation\x1b[2J")
	got := ansi.Strip(b.String())
	if got != "wiff  review     1/2 · codex · 1 hunk\n                 continuation�[2J\n" {
		t.Fatalf("misaligned or unsafe event: %q", got)
	}
	b.Reset()
	out.paragraph(out.paint("33", "  high  "), "A long explanation for review with an inline finding")
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if ansi.StringWidth(line) > out.width {
			t.Fatalf("overflow: %q", line)
		}
	}
	b.Reset()
	out.color = false
	out.status("saved", "report.html")
	if strings.Contains(b.String(), "\x1b") {
		t.Fatal(b.String())
	}
}

func TestPrettyJSON(t *testing.T) {
	var b bytes.Buffer
	if err := jsonReport(&b, Report{Review: valid()}); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b.Bytes()) || !strings.Contains(b.String(), "\n  \"groups\": [\n    {") {
		t.Fatal(b.String())
	}
}

func TestBriefReview(t *testing.T) {
	view := func(name string, rows int) (Hunk, diffView) {
		v := diffView{Name: name, Adds: rows, Width: 2}
		h := Hunk{File: "diff --git a/" + name + " b/" + name}
		for i := range rows {
			text := strings.TrimSuffix(name, ".go") + " line"
			h.Text += "+" + text + "\n"
			v.Rows = append(v.Rows, diffRow{New: i + 1, Sign: "+", Tokens: []diffToken{{Text: text}}})
		}
		return h, v
	}
	r := Report{Review: Review{Summary: "Headline", Groups: []Group{
		{Title: "First", Explanation: "One.", Primary: []string{"H1", "H2"}, Citations: []string{"head/x.go#1-2", "head/x.go#4-4", "base/y.go#3-3"},
			Findings: []Finding{{"low", "Minor", []string{"H1"}}}},
		{Title: "Second", Explanation: "Two.", Primary: []string{"H4"}, Unresolved: []string{"H3"},
			Findings: []Finding{{"high", "Pass coverage -draft", []string{"H3", "H4"}}}},
	}}, Excerpts: map[string]string{"head/x.go#1-2": "excerpt one", "head/x.go#4-4": "excerpt two", "base/y.go#3-3": "excerpt three"}}
	views := diffViews{}
	for i, size := range []int{hunkRows * 2, 3, hunkRows * 2, 2} {
		id := "H" + string(rune('1'+i))
		h, v := view([]string{"long.go", "short.go", "unsure.go", "last.go"}[i], size)
		h.ID = id
		r.Hunks, views[id] = append(r.Hunks, h), v
	}
	var b bytes.Buffer
	folded := console{Writer: &b, color: true, width: 62}.review(r, views, false)
	got := ansi.Strip(b.String())
	if folded != "H1" || strings.Contains(got, "long line") || !strings.Contains(got, "H1  long.go  +48 -0\n") {
		t.Fatal("long hunk not folded", folded, got)
	}
	if strings.Count(got, "short line") != 3 || strings.Count(got, "unsure line") != hunkRows*2 || strings.Count(got, "last line") != 2 {
		t.Fatal("hid a short or unresolved hunk", got)
	}
	last := -1
	for _, want := range []string{"high  H3 unsure.go · H4 last.go\n", "Pass coverage -draft", "low  H1 long.go\n", "1.  First", "x.go:1-2, 4-4 · base/y.go:3-3", "2.  Second"} {
		i := strings.Index(got, want)
		if i <= last {
			t.Fatalf("missing or misplaced %q in %s", want, got)
		}
		last = i
	}
	if strings.Contains(got, "excerpt") {
		t.Fatal("dumped excerpts", got)
	}
	for _, c := range []struct {
		console
		full bool
	}{{console{width: 62, color: true}, true}, {console{}, false}} {
		b.Reset()
		c.Writer = &b
		folded := c.review(r, views, c.full)
		got := ansi.Strip(b.String())
		if folded != "" || strings.Count(got, "long line") < hunkRows*2 || strings.Count(got, "excerpt ") != 3 {
			t.Fatal("full or redirected review lost evidence", got)
		}
	}
}

func TestReviewRowBudget(t *testing.T) {
	r, views := Report{Review: Review{Summary: "Many", Groups: []Group{{Title: "All", Explanation: "Repeated."}}}}, diffViews{}
	for i := range 40 {
		id := "H" + lineNumber(i+1)
		r.Hunks = append(r.Hunks, Hunk{ID: id, File: "f", Text: "+x\n"})
		r.Groups[0].Primary = append(r.Groups[0].Primary, id)
		views[id] = diffView{Name: "f", Adds: 1, Width: 1, Rows: []diffRow{{New: 1, Sign: "+", Tokens: []diffToken{{Text: "x"}}}}}
	}
	var b bytes.Buffer
	console{Writer: &b, color: true, width: 80}.review(r, views, false)
	if n := strings.Count(b.String(), "\n"); n > reviewRows+40 {
		t.Fatalf("%d lines for forty tiny hunks", n)
	}
}

func TestWrappedRows(t *testing.T) {
	long := "        indented " + strings.Repeat("several words ", 12) + strings.Repeat("x", 90)
	v := diffView{Width: 2, Rows: []diffRow{
		{Old: 1, New: 1, Sign: " ", Tokens: []diffToken{{Text: long}}},
		{New: 2, Sign: "+", Tokens: []diffToken{{Text: "a "}, {Text: long, Changed: true}}},
	}}
	var b bytes.Buffer
	c := console{Writer: &b, color: true, width: 40}
	c.rows(v)
	got := ansi.Strip(b.String())
	if strings.Count(strings.Join(strings.Fields(got), ""), strings.Join(strings.Fields(long), "")) != 2 {
		t.Fatal("wrapping changed the code", got)
	}
	if strings.Contains(got, "sever\n") || !strings.Contains(got, "         indented") {
		t.Fatal("split a word or lost indentation", got)
	}
	for line := range strings.SplitSeq(got, "\n") {
		if ansi.StringWidth(line) >= c.width {
			t.Fatalf("overflow %q", line)
		}
	}
	b.Reset()
	c.brief = true
	c.rows(v)
	if got := ansi.Strip(b.String()); strings.Count(got, "…") != 1 || strings.Count(got, strings.Repeat("x", 20)) == 0 {
		t.Fatal("clipped a changed line or kept a long unchanged one", got)
	}
}

func TestHunkName(t *testing.T) {
	for file, want := range map[string]string{
		"diff --git a/a b/a.go b/a b/a.go": "a b/a.go",
		"diff --git i/x.go w/x.go":         "x.go",
		"diff --git src/x.go src/x.go":     "src/x.go",
		"diff --git a/old.go b/new.go":     "a/old.go b/new.go",
		"--- old.py → +++ new.py":          "--- old.py → +++ new.py",
		"":                                 "",
	} {
		if got := (Hunk{File: file}).name(); got != want {
			t.Errorf("%q became %q", file, got)
		}
	}
}
