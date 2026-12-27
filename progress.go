package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/term"
)

// One writer owns the live rows, including when multiple investigations and
// their verbose transcripts are writing to the same terminal.
type activityLog struct {
	mu     sync.Mutex
	out    console
	active []*activity
	rows   int
}

type activity struct {
	log                  *activityLog
	stage, detail, note  string
	start, last, printed time.Time
	deadline             time.Time
	tools, repairs       int
}

type activityKey struct{}

func withActivity(ctx context.Context, out console) (context.Context, func()) {
	log := &activityLog{out: out}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				log.refresh(now)
			}
		}
	}()
	return context.WithValue(ctx, activityKey{}, log), func() {
		close(stop)
		<-stopped
	}
}

func begin(ctx context.Context, stage, detail string) *activity {
	log, _ := ctx.Value(activityKey{}).(*activityLog)
	now := time.Now()
	deadline, _ := ctx.Deadline()
	a := &activity{log: log, stage: stage, detail: detail, start: now, last: now, printed: now, deadline: deadline}
	if log != nil {
		log.mu.Lock()
		defer log.mu.Unlock()
		log.active = append(log.active, a)
		if log.live() {
			log.redraw(now, "")
		} else {
			log.line(a, "running", detail, now)
		}
	}
	return a
}

func (a *activity) update(note string) {
	if a == nil || a.log == nil {
		return
	}
	a.log.mu.Lock()
	defer a.log.mu.Unlock()
	a.note, a.last = note, time.Now()
}

func (a *activity) tool(note string) {
	if a == nil || a.log == nil {
		return
	}
	a.log.mu.Lock()
	defer a.log.mu.Unlock()
	a.tools++
	a.note, a.last = note, time.Now()
}

func (a *activity) retry(reason string, repair bool) {
	if a == nil || a.log == nil {
		return
	}
	a.log.mu.Lock()
	defer a.log.mu.Unlock()
	now := time.Now()
	a.note, a.last = reason, now
	if repair {
		a.repairs++
		a.note = fmt.Sprintf("repair %d/%d", a.repairs, maxAttempts-1)
		reason += " · " + a.note
	}
	a.log.line(a, "retry", a.detail+" · "+reason, now)
}

func (a *activity) end(err error) {
	switch {
	case errors.Is(err, context.Canceled):
		a.finish("canceled", "")
	case errors.Is(err, context.DeadlineExceeded):
		a.finish("timeout", "")
	case err != nil:
		a.finish("failed", "")
	default:
		a.finish("done", "")
	}
}

func (a *activity) finish(state, detail string) {
	if a == nil || a.log == nil {
		return
	}
	log := a.log
	log.mu.Lock()
	defer log.mu.Unlock()
	i := slices.Index(log.active, a)
	log.active = slices.Delete(log.active, i, i+1)
	if detail == "" {
		detail = a.detail
	}
	log.line(a, state, a.summary(detail), time.Now())
}

func (a *activity) summary(detail string) string {
	if a.tools > 0 {
		detail += " · " + quantity(a.tools, "tool call")
	}
	return detail
}

const quietAfter = 15 * time.Second

func (a *activity) current(now time.Time) (string, string) {
	detail := a.detail
	if quiet := now.Sub(a.last); quiet >= quietAfter {
		detail += " · quiet for " + quiet.Truncate(time.Second).String()
		if left := a.deadline.Sub(now); left > 0 {
			detail += " · " + left.Round(time.Second).String() + " left"
		}
		return "waiting", detail
	}
	if a.note != "" {
		detail += " · " + a.note
	}
	return "running", a.summary(detail)
}

func (log *activityLog) live() bool {
	return log.out.color && log.out.width > 0
}

func (log *activityLog) refresh(now time.Time) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.active) == 0 {
		return
	}
	if log.live() {
		log.redraw(now, "")
		return
	}
	for _, a := range log.active {
		if now.Sub(a.printed) >= quietAfter {
			state, detail := a.current(now)
			log.line(a, state, detail, now)
		}
	}
}

func (log *activityLog) line(a *activity, state, detail string, now time.Time) {
	a.printed = now
	log.redraw(now, log.format(a, state, detail, now, false)+"\n")
}

func (log *activityLog) format(a *activity, state, detail string, now time.Time, live bool) string {
	c := log.out
	duration := now.Sub(a.start)
	elapsed := duration.Round(time.Second).String()
	if !live && duration < time.Second {
		elapsed = duration.Round(time.Millisecond).String()
		if duration < time.Millisecond {
			elapsed = "<1ms"
		}
	}
	detail = strings.Join(strings.Fields(clean(detail)), " ")
	if !log.live() {
		line := fmt.Sprintf("wiff  %-8s  %-11s  %s", state, a.stage, detail)
		if now.Equal(a.start) {
			return line
		}
		return line + " · " + elapsed
	}
	mark, style := "●", "36"
	switch state {
	case "done":
		mark, style = "✓", "32"
	case "waiting":
		mark, style = "…", "33"
	case "retry":
		mark, style = "!", "33"
	case "warning", "skipped":
		mark, style = "!", "33"
		detail = state + " · " + detail
	case "failed", "timeout", "canceled":
		mark, style = "×", "1;31"
		detail = state + " · " + detail
	}
	prefix := c.paint("1", "wiff") + "  " + c.paint(style, mark+"  "+fmt.Sprintf("%-11s", a.stage)) + "  "
	if c.width < 76 {
		prefix = c.paint(style, mark+" "+fmt.Sprintf("%-10s", a.stage)) + " "
	}
	width := min(100, c.width-1)
	space := width - ansi.StringWidth(prefix) - len(elapsed) - 2
	if live {
		if space < 1 {
			return ansi.Truncate(prefix+detail, width, "…")
		}
		detail = ansi.Truncate(detail, space, "…")
	}
	return prefix + detail + strings.Repeat(" ", max(2, space-ansi.StringWidth(detail)+2)) + c.paint("2", elapsed)
}

// Drop just the transient rows, append any permanent output, then repaint
// the still-running jobs. Keep the cursor on the last row without wrapping.
func (log *activityLog) redraw(now time.Time, text string) {
	var b strings.Builder
	for i := 0; i < log.rows; i++ {
		if i > 0 {
			b.WriteString("\033[A")
		}
		b.WriteString("\r\033[2K")
	}
	log.rows = 0
	b.WriteString(text)
	if log.live() {
		if f, ok := log.out.Writer.(*os.File); ok {
			if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
				log.out.width = w
			}
		}
		for i, a := range log.active {
			if i > 0 {
				b.WriteByte('\n')
			}
			state, detail := a.current(now)
			b.WriteString(log.format(a, state, detail, now, true))
			log.rows++
		}
	}
	if b.Len() != 0 {
		io.WriteString(log.out, b.String())
	}
}

func (log *activityLog) Write(p []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.redraw(time.Now(), string(p))
	return len(p), nil
}
