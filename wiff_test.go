package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
}

func repoFixture(t *testing.T) func(...string) string {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) string {
		t.Helper()
		b, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.invalid")
	write(t, "app.py", "from legacy import parse\n")
	write(t, "other.txt", "A\n")
	if err := os.Symlink("/etc/passwd", "link"); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-qm", "first")
	write(t, "app.py", "from new import parse\n")
	git("commit", "-qam", "second")
	write(t, "app.py", "from staged import parse\n")
	git("add", "app.py")
	write(t, "app.py", "from work import parse\n")
	write(t, "private", "secret")
	return git
}

func TestTrees(t *testing.T) {
	git := repoFixture(t)
	before := git("status", "--porcelain")
	for _, tc := range []struct {
		o        options
		old, new string
	}{
		{options{rev: "HEAD"}, "legacy", "new"}, {options{rev: "HEAD~..HEAD"}, "legacy", "new"}, {options{rev: "HEAD~...HEAD"}, "legacy", "new"}, {options{staged: true}, "new", "staged"}, {options{work: true}, "staged", "work"},
	} {
		in, r, e := collect(t.Context(), tc.o, t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		dir := t.TempDir()
		if e = in.prepare(r, dir); e != nil {
			t.Fatal(e)
		}
		for name, value := range map[string]string{"base": tc.old, "head": tc.new} {
			text, e := excerpt(dir, name+"/app.py#1-1")
			if e != nil || text != "from "+value+" import parse" {
				t.Fatalf("%+v %s %q %v", tc.o, name, text, e)
			}
			for _, path := range []string{"link", "private", ".git"} {
				if _, e := os.Lstat(filepath.Join(dir, name, path)); !os.IsNotExist(e) {
					t.Fatal("unexpected file in snapshot", path)
				}
			}
		}
		if len(in.Hunks) != 1 || !strings.Contains(in.Hunks[0].Text, "+"+"from "+tc.new) {
			t.Fatal(in)
		}
	}
	if git("status", "--porcelain") != before {
		t.Fatal("status changed")
	}
	first, _, e := collect(t.Context(), options{rev: "HEAD~"}, t.TempDir())
	if e != nil || len(first.Hunks) != 3 {
		t.Fatal(first, e)
	}
}

func TestSnapshotReuse(t *testing.T) {
	git := repoFixture(t)
	git("restore", "--staged", "--", "app.py")
	git("update-index", "--chmod=+x", "app.py")
	in, r, err := collect(t.Context(), options{staged: true}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = in.prepare(r, dir); err != nil {
		t.Fatal(err)
	}
	stat := func(path ...string) os.FileInfo {
		t.Helper()
		info, err := os.Stat(filepath.Join(path...))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	base, head := stat(dir, "base", "other.txt"), stat(dir, "head", "other.txt")
	if !os.SameFile(base, head) || os.SameFile(head, stat("other.txt")) || head.Mode().Perm() != 0400 {
		t.Fatal("unchanged file must be shared only between private read-only snapshots")
	}
	base, head = stat(dir, "base", "app.py"), stat(dir, "head", "app.py")
	if os.SameFile(base, head) || base.Mode().Perm() != 0400 || head.Mode().Perm() != 0500 {
		t.Fatal("executable change lost")
	}
}

func TestPatchWaitRespectsDeadline(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	// Release even a broken, blocking reader so the test can report a failure.
	guard := time.AfterFunc(3*time.Second, func() { writer.Close() })
	defer guard.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := readPatch(ctx, reader); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("open pipe ignored review deadline: %v", err)
	}
}

func TestDiff(t *testing.T) {
	raw := "diff --git a/main.go b/main.go\nold mode 100644\nnew mode 100755\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n@@ -6 +6 @@\n-A\n+B\ndiff --git a/pic b/pic\nBinary files a/pic and b/pic differ\ndiff --git a/x b/y\nrename from x\nrename to y\n"
	hs, err := splitDiff(raw)
	if err != nil || len(hs) != 5 {
		t.Fatal(hs, err)
	}
	for i, want := range []string{"old mode", "-old", "-A", "Binary files", "rename from"} {
		if !strings.Contains(hs[i].Text, want) {
			t.Fatal(hs[i])
		}
	}
	if _, e := splitDiff("plain prose"); e == nil {
		t.Fatal("accepted non-diff")
	}
	if _, e := splitDiff("diff --cc a\n@@@"); e == nil {
		t.Fatal("accepted combined diff")
	}
}

func valid() Review {
	return Review{"Change parser", []Group{{Title: "Swap parser", Explanation: "Changes behavior.", Primary: []string{"H1"}, Supporting: []string{}, Mechanical: []string{}, Unresolved: []string{}, Citations: []string{}, Findings: []Finding{}, Questions: []string{}}}}
}

func TestValidate(t *testing.T) {
	hs := []Hunk{{ID: "H1"}, {ID: "H2"}}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "head"), 0700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "head", "file"), "alpha\nbeta\n")
	r := valid()
	if _, err := validate(r, hs, dir); err == nil {
		t.Fatal("missing ID")
	}
	g := &r.Groups[0]
	g.Unresolved = []string{"H2"}
	g.Citations = []string{"head/file#1-2"}
	x, err := validate(r, hs, dir)
	if err != nil || x[g.Citations[0]] != "alpha\nbeta" {
		t.Fatal(x, err)
	}
	g.Supporting = []string{"H1"}
	if _, err := validate(r, hs, dir); err == nil {
		t.Fatal("duplicate")
	}
	g.Supporting = nil
	g.Findings = []Finding{{"low", "Problem", []string{"H8"}}}
	if _, err := validate(r, hs, dir); err == nil {
		t.Fatal("unverified evidence")
	}
	for _, ref := range []string{"head/../file#1-1", "head/file#2-3", "head/file#2-1", "base/file#1-1", "head//etc/passwd#1-1"} {
		if _, e := excerpt(dir, ref); e == nil {
			t.Fatal(ref)
		}
	}
}

func TestClaudeFormats(t *testing.T) {
	for _, raw := range []string{`{"structured_output":{"ok":true}}`, `[{"type":"assistant"},{"type":"result","structured_output":{"ok":true}}]`, `{"result":"{\"ok\":true}"}`} {
		b, e := claudeResult([]byte(raw))
		if e != nil || string(b) != `{"ok":true}` {
			t.Fatal(string(b), e)
		}
	}
	for _, raw := range []string{`{"is_error":true,"result":"denied"}`, `[]`, `null`} {
		if _, e := claudeResult([]byte(raw)); e == nil {
			t.Fatal(raw)
		}
	}
}

func TestProviderEnvironment(t *testing.T) {
	for _, s := range os.Environ() {
		if k, _, _ := strings.Cut(s, "="); strings.HasPrefix(k, "CLAUDE_CODE_USE_") {
			t.Setenv(k, "") // Restore it after the test.
			os.Unsetenv(k)
		}
	}
	check := func(k string, codex, claude bool) {
		t.Helper()
		t.Setenv(k, "inherited")
		for name, want := range map[string]bool{"codex": codex, "claude": claude} {
			if slices.Contains(cleanEnv(name), k+"=inherited") != want {
				t.Fatalf("%s passed to %s: want %t", k, name, want)
			}
		}
	}
	for _, k := range []string{"OPENAI_API_KEY", "GIT_DIR", "GH_TOKEN", "AWS_SECRET_ACCESS_KEY", "ANTHROPIC_MODEL"} {
		check(k, false, false)
	}
	check("CODEX_API_KEY", true, false)
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK"} {
		check(k, false, true)
	}
	// Selecting a cloud provider above makes its credentials relevant.
	check("AWS_SECRET_ACCESS_KEY", false, true)
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "0")
	check("AWS_SECRET_ACCESS_KEY", false, false)
}

func TestSignIn(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("PATH", tmp+":"+os.Getenv("PATH"))
	t.Setenv("CODEX_API_KEY", "")
	t.Setenv("ANTHROPIC_BASE_URL", "")
	for _, tc := range []struct {
		name, status string
		exit         int
		want         string
	}{
		{"codex", "Logged in using ChatGPT", 0, "ChatGPT"},
		{"codex", "API key configured - sk-abc***xyz", 0, "API key"},
		{"codex", "Logged in using sk-abc***xyz", 0, "a saved login"},
		{"codex", "Not logged in", 1, ""},
		{"claude", `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}`, 0, "Claude.ai"},
		{"claude", `{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty"}`, 0, "API key"},
		{"claude", `{"loggedIn":true,"authMethod":"third_party","apiProvider":"bedrock"}`, 0, "bedrock"},
		{"claude", `{"loggedIn":true,"authMethod":"oauth_token","apiProvider":"firstParty"}`, 0, "oauth token"},
		{"claude", `{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty"}`, 1, ""},
	} {
		path := filepath.Join(tmp, tc.name)
		write(t, path, fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *--version*) echo test 1;; *) echo '%s'; exit %d;; esac\n", tc.status, tc.exit))
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
		c, err := checkClient(t.Context(), tmp, tc.name, "")
		if c.auth != tc.want || (err == nil) != (tc.want != "") {
			t.Fatalf("%s %q: %q %v", tc.name, tc.status, c.auth, err)
		}
	}
	write(t, filepath.Join(tmp, "claude"), "#!/bin/sh\necho '{\"loggedIn\":true,\"authMethod\":\"oauth_token\"}'\n")
	t.Setenv("ANTHROPIC_BASE_URL", "https://user:secret@gateway.example.com/v1")
	if c, err := checkClient(t.Context(), tmp, "claude", ""); err != nil || c.auth != "oauth token via gateway.example.com" {
		t.Fatal(c.auth, err)
	}
	t.Setenv("CODEX_API_KEY", "test")
	write(t, filepath.Join(tmp, "codex"), "#!/bin/sh\ncase \"$*\" in *--version*) echo test 1;; *) exit 1;; esac\n")
	if c, err := checkClient(t.Context(), tmp, "codex", ""); err != nil || c.auth != "API key" {
		t.Fatal(c.auth, err)
	}
}

func fakeProviders(t *testing.T) string {
	repoFixture(t)
	tmp := t.TempDir()
	t.Setenv("PATH", tmp+":"+os.Getenv("PATH"))
	t.Setenv("WIFF_CACHE", filepath.Join(tmp, "cache"))
	marker := filepath.Join(tmp, "calls")
	write(t, filepath.Join(tmp, "fake"), string(encode(valid())))
	for _, name := range []string{"codex", "claude"} {
		path := filepath.Join(tmp, name)
		write(t, path, `#!/bin/sh
set -eu
case "$*" in
 *--version*) echo "test 1";exit;;
 *login*status*) echo "Logged in using ChatGPT";exit;;
 *auth*status*) echo '{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty"}';exit;;
esac
cat > /dev/null
test -e base/app.py && test -e head/app.py && test -e changes/H1.diff || exit 2
echo "${0##*/}" >> "${0%/*}/calls"
FAKE=$(cat "${0%/*}/fake")
case "$0" in
 *codex)
 case " $* " in
  *" --json "*)
   echo '{"type":"item.completed","item":{"type":"agent_message","text":"Checking imports."}}'
   echo '{"type":"item.started","item":{"type":"command_execution","command":"cat head/app.py"}}'
   echo '{"type":"item.completed","item":{"type":"command_execution","aggregated_output":"private source","exit_code":0}}'
   if [ -e "${0%/*}/invalid-once" ]; then
     mv "${0%/*}/invalid-once" "${0%/*}/retried"
     FAKE='{"summary":"Incomplete","groups":[]}'
   fi;;
 esac
 while [ "$1" != "--output-last-message" ];do shift;done
 printf '%s' "$FAKE" > "$2";;
 *claude)
 case " $* " in
  *" --output-format stream-json --verbose "*)
   echo '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"head/app.py"}}]}}';;
  *" --output-format json "*) ;;
  *) exit 3;;
 esac
 printf '{"type":"result","structured_output":%s}' "$FAKE";;
esac
`)
		if e := os.Chmod(path, 0700); e != nil {
			t.Fatal(e)
		}
	}
	return marker
}

func TestCLI(t *testing.T) {
	marker := fakeProviders(t)
	o := options{rev: "HEAD", provider: "both", jobs: 1, timeout: time.Minute}
	for range 2 {
		if err := run(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(marker)
	if err != nil || string(b) != "codex\nclaude\n" {
		t.Fatal(string(b), err)
	}
	o.context = "issue.txt"
	write(t, o.context, "New context")
	if err = run(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(marker)
	if strings.Count(string(b), "codex") != 2 {
		t.Fatal("cached stale context")
	}
}

func TestRender(t *testing.T) {
	code := "+</pre><script>alert(1)</script>\n"
	r := Report{Input: Input{Diff: code, Hunks: []Hunk{{ID: "H1", Text: code}}}, Review: valid()}
	var b bytes.Buffer
	if e := htmlReport(&b, r, nil); e != nil {
		t.Fatal(e)
	}
	if strings.Contains(b.String(), "<script>") || !strings.Contains(b.String(), "&lt;script&gt;") {
		t.Fatal(b.String())
	}
	b.Reset()
	r.Summary = "hi\x1b[0m"
	console{Writer: &b}.review(r, nil, false)
	if strings.Contains(b.String(), "\x1b") || !strings.Contains(b.String(), code) {
		t.Fatal(b.String())
	}
}

func TestCache(t *testing.T) {
	t.Setenv("WIFF_CACHE", t.TempDir())
	a := Input{Base: "1", Head: "2"}
	b := a
	b.Base = "3"
	if cachePath(options{}, a, nil) == cachePath(options{}, b, nil) {
		t.Fatal("reused cache")
	}
	if cachePath(options{test: "run"}, a, nil) != "" {
		t.Fatal("cached a test")
	}
	claude := []Client{{Name: "claude"}}
	before := cachePath(options{}, a, claude)
	t.Setenv("ANTHROPIC_API_KEY", "rotated")
	if cachePath(options{}, a, claude) != before {
		t.Fatal("a new key discarded the cache")
	}
	for _, k := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "CLAUDE_CODE_USE_BEDROCK"} {
		t.Setenv(k, "changed")
		after := cachePath(options{}, a, claude)
		if after == before {
			t.Fatal("reused cache after changing", k)
		}
		before = after
	}
}

func TestBatches(t *testing.T) {
	var hs []Hunk
	for i := 0; i < 241; i++ {
		hs = append(hs, Hunk{ID: fmt.Sprint(i)})
	}
	if !reflect.DeepEqual(slices.Concat(batches(hs)...), hs) {
		t.Fatal("lost hunks")
	}
}

func TestSandbox(t *testing.T) {
	image := os.Getenv("WIFF_TEST_IMAGE")
	if image == "" {
		t.Skip("requires local Docker image")
	}
	dir := t.TempDir()
	if e := os.Mkdir(filepath.Join(dir, "base"), 0700); e != nil {
		t.Fatal(e)
	}
	write(t, filepath.Join(dir, "base", "file"), "original")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	res, e := sandbox(ctx, dir, "base", image, "cat file && echo changed > file && exit 3")
	if e != nil || res.Exit != 3 || !strings.Contains(res.Output, "original") {
		t.Fatal(res, e)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "base", "file"))
	if string(data) != "original" {
		t.Fatal("changed source")
	}
}

func TestReviewSchema(t *testing.T) {
	data := encode(schema(reflect.TypeOf(Review{})))
	if !json.Valid(data) || !bytes.Contains(data, []byte("properties")) {
		t.Fatal(string(data))
	}
}

func TestPlanning(t *testing.T) {
	hs := []Hunk{{ID: "H1"}, {ID: "H2"}, {ID: "H3"}, {ID: "H4"}}
	p := Plan{[]Area{{"cache", []string{"H1", "H4"}}, {"retries", []string{"H2-H3"}}}}
	jobs, err := partition(hs, p, 2)
	if err != nil || len(jobs) != 2 || jobs[0].hunks[1].ID != "H4" || jobs[1].hunks[1].ID != "H3" {
		t.Fatal(jobs, err)
	}
	for _, bad := range []string{"H2", "H2-H4", "H3-H2", "H2-H8", ""} {
		p.Areas[1].IDs = []string{bad}
		if _, e := partition(hs, p, 2); e == nil {
			t.Fatal("accepted", bad)
		}
	}
	groups := map[string]Group{"G1": {Title: "cache"}, "G2": {Title: "wrong", Primary: []string{"H3"}}}
	for _, order := range [][]string{nil, {"G1"}, {"G2", "G2"}, {"G1", "G4"}} {
		if _, err = ordered(groups, Overview{"test", order, nil}); err == nil {
			t.Fatal(order)
		}
	}
	result, err := ordered(groups, Overview{"test", []string{"G2", "G1"}, []Correction{{ID: "G2", Title: "retries", Explanation: "fixed", Questions: []string{"interaction?"}}}})
	if err != nil || result.Groups[0].Title != "retries" || !slices.Equal(result.Groups[0].Primary, []string{"H3"}) || len(result.Groups[0].Questions) != 1 {
		t.Fatal(result, err)
	}
}

func TestSparseCitations(t *testing.T) {
	repoFixture(t)
	in, r, err := collect(t.Context(), options{work: true}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	saved := valid()
	saved.Groups[0].Citations = []string{"head/app.py#1-1", "base/app.py#1-1"}
	if err = in.citedFiles(r, dir, saved); err != nil {
		t.Fatal(err)
	}
	excerpts, err := validate(saved, in.Hunks, dir)
	if err != nil || excerpts["head/app.py#1-1"] != "from work import parse" {
		t.Fatal(excerpts, err)
	}
	if _, err = os.Stat(filepath.Join(dir, "head", "other.txt")); !os.IsNotExist(err) {
		t.Fatal("unrelated blob extracted")
	}
}

func TestHeaders(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"diff --git a/a b/a\nnew file mode 100755\n--- /dev/null\n+++ b/a\n@@ -0,0 +1 @@\n+exec\n", "new file mode 100755"},
		{"--- old\n+++ new\n@@ -1 +1 @@\n-a\n+b\n", "+++ new"},
		{"diff --git a/a b/a\nBinary files a/a and b/a differ\n", "diff --git"},
	} {
		hs, e := splitDiff(tc.src)
		if e != nil || len(hs) != 1 || strings.Count(hs[0].patch(), tc.want) != 1 {
			t.Fatal(hs, e)
		}
	}
}
