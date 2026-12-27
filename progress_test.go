package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestWaitingAndRecovery(t *testing.T) {
	var out bytes.Buffer
	log := &activityLog{out: console{Writer: &out}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	step := begin(context.WithValue(ctx, activityKey{}, log), "audit 1/1", "codex · 7 hunks")
	stream := transcript{provider: "codex", step: step}
	stream.event([]byte(`{"type":"turn.started"}`))
	log.refresh(step.last.Add(quietAfter))
	stream.event([]byte(`{"type":"error","message":"Reconnecting... private details"}`))
	stream.event([]byte(`{"type":"item.started","item":{"type":"command_execution","command":"private command"}}`))
	log.refresh(step.last.Add(time.Second))
	step.end(nil)
	got := strings.Join(strings.Fields(out.String()), " ")
	for _, want := range []string{"running audit 1/1", "waiting audit 1/1", "quiet for 15s", "left", "retry audit 1/1", "reconnecting", "done audit 1/1 codex · 7 hunks · 1 tool call"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	if strings.Contains(got, "private") || strings.ContainsAny(got, "\x1b\r") {
		t.Fatal(got)
	}
}

func TestLiveActivity(t *testing.T) {
	for _, width := range []int{36, 65, 80, 120} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			var out bytes.Buffer
			log := &activityLog{out: console{Writer: &out, color: true, width: width}}
			ctx := context.WithValue(t.Context(), activityKey{}, log)
			a := begin(ctx, "review 1/2", "codex · 7 hunks")
			b := begin(ctx, "review 2/2", "codex · 3 hunks")
			a.tool("running command")
			b.update("waiting for response")
			out.Reset()
			log.refresh(a.last.Add(2 * time.Second))
			got := ansi.Strip(out.String())
			if strings.Count(got, "●") != 2 || width >= 65 && !strings.Contains(got, "running command") {
				t.Fatal(got)
			}
			for _, row := range strings.Split(got, "\n") {
				if ansi.StringWidth(row) >= width {
					t.Fatalf("wrapped %q at %d", row, width)
				}
			}
			out.Reset()
			fmt.Fprintln(log, "verbose event")
			a.end(nil)
			b.end(context.DeadlineExceeded)
			got = ansi.Strip(out.String())
			if !strings.Contains(got, "verbose event\n") || !strings.Contains(got, "✓") || !strings.Contains(got, "×") || !strings.Contains(got, "timeout") || !strings.HasSuffix(got, "\n") {
				t.Fatal(got)
			}
			out.Reset()
			log.refresh(time.Now().Add(time.Minute))
			if out.Len() != 0 {
				t.Fatal("redrew a finished job")
			}
		})
	}
}

func TestConcurrentActivity(t *testing.T) {
	var out bytes.Buffer
	log := &activityLog{out: console{Writer: &out, color: true, width: 80}}
	ctx := context.WithValue(t.Context(), activityKey{}, log)
	var wg sync.WaitGroup
	for i, err := range []error{nil, context.Canceled, errors.New("unavailable")} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := begin(ctx, fmt.Sprintf("review %d/3", i+1), "claude")
			s := transcript{provider: "claude", step: a, out: console{Writer: log}}
			s.event([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"An intact message."}]}}`))
			log.refresh(time.Now())
			a.end(err)
		}()
	}
	wg.Wait()
	got := ansi.Strip(out.String())
	if strings.Count(got, "An intact message.\n") != 3 || strings.Count(got, "✓") != 1 || !strings.Contains(got, "canceled") || !strings.Contains(got, "failed") {
		t.Fatal(got)
	}
}
