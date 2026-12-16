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
