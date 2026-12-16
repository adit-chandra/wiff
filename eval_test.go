package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Opt in explicitly. These cases use real provider accounts on synthetic code.
// Test observable evidence selection without depending on exact prose.
func TestLiveReview(t *testing.T) {
	provider := os.Getenv("WIFF_EVAL_PROVIDER")
	if provider == "" {
		t.Skip("set WIFF_EVAL_PROVIDER to enable subscription inference")
	}
	if !slices.Contains([]string{"claude", "codex", "both"}, provider) {
		t.Fatal("expected claude, codex or both")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	o := options{provider: provider, rev: "HEAD", jobs: 2, fast: provider != "both"}
	clients, err := providers(ctx, o, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := repoFixture(t)
	for _, after := range []bool{false, true} {
		ttl, retries := 300, 3
		if after {
			ttl, retries = 600, 5
		}
		for i := 1; i <= 32; i++ {
			write(t, fmt.Sprintf("cache%d.conf", i), fmt.Sprintf("cache_ttl = %d\n", ttl))
			write(t, fmt.Sprintf("worker%d.conf", i), fmt.Sprintf("max_retries = %d\n", retries))
		}
		if after {
			write(t, "cache19.conf", "cache_ttl = 6000\n")
		}
		write(t, "test_cache.py", fmt.Sprintf("assert cache_ttl == %d\n", ttl))
		write(t, "test_workers.py", fmt.Sprintf("assert max_retries == %d\n", retries))
		git("add", "--", "*.conf", "test_*.py")
		git("commit", "-qm", fmt.Sprintf("configuration update %t", after))
	}
	dir := t.TempDir()
	in, r, err := collect(ctx, o, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Hunks) != 66 {
		t.Fatal(len(in.Hunks))
	}
	if err = in.prepare(r, dir); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(dir+"/history.txt", []byte(in.History), 0400); err != nil {
		t.Fatal(err)
	}
	report, err := review(ctx, o, dir, in, clients)
	if err != nil {
		t.Fatal(err)
	}
	console{Writer: os.Stdout}.review(report, nil, false)
	idx := indexHunks(report)
	for _, g := range report.Groups {
		for _, f := range g.Findings {
			for _, id := range f.Evidence {
				if strings.Contains(idx[id].File, "cache19.conf") && (slices.Contains(g.Primary, id) || slices.Contains(g.Unresolved, id)) {
					return
				}
			}
		}
	}
	t.Error("outlier was not both visible and cited by a finding")
}

// Exercise an actual behavioral regression test on both snapshots.
func TestBehavior(t *testing.T) {
	image := os.Getenv("WIFF_TEST_IMAGE")
	if image == "" {
		t.Skip("requires local Docker image")
	}
	git := repoFixture(t)
	write(t, "vary.sh", "test \"$modified\" = yes\n")
	git("add", "vary.sh")
	git("commit", "-qm", "vary on write")
	write(t, "vary.sh", "test \"$accessed\" = yes\n")
	in, r, err := collect(t.Context(), options{work: true}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = in.prepare(r, dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for side, want := range map[string]int{"base": 1, "head": 0} {
		actual, e := sandbox(ctx, dir, side, image, "modified=no accessed=yes sh vary.sh")
		if e != nil || actual.Exit != want {
			t.Fatal(actual, e)
		}
	}
}
