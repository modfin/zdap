package jobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modfin/zdap/internal/replication"
)

// Tracker is a running job's handle, for the code doing the work. Every method
// is safe on a nil Tracker and then does nothing, so the same code runs with
// or without a job: from the CLI, and in tests.
type Tracker struct {
	r  *Registry
	e  *entry
	id string
}

type ctxKey struct{}

// WithTracker returns a context carrying t.
func WithTracker(ctx context.Context, t *Tracker) context.Context {
	return context.WithValue(ctx, ctxKey{}, t)
}

// FromContext returns the job a context belongs to, or nil.
func FromContext(ctx context.Context) *Tracker {
	t, _ := ctx.Value(ctxKey{}).(*Tracker)
	return t
}

// ID is the job's id, empty without a job.
func (t *Tracker) ID() string {
	if t == nil {
		return ""
	}
	return t.id
}

// Stage ends the current stage, if any, and starts the named one.
func (t *Tracker) Stage(name string) {
	if t == nil {
		return
	}
	now := time.Now()
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	t.closeStage(now)
	t.e.job.Stages = append(t.e.job.Stages, Stage{Name: name, Started: now})
}

// closeStage ends the open stage. Caller holds the lock.
func (t *Tracker) closeStage(now time.Time) {
	if n := len(t.e.job.Stages); n > 0 && t.e.job.Stages[n-1].Finished == nil {
		t.e.job.Stages[n-1].Finished = &now
	}
}

// SetDataset records the base the job builds or sends.
func (t *Tracker) SetDataset(name string) {
	if t == nil {
		return
	}
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	t.e.job.Dataset = name
}

// SetSize records the size of the base the job built.
func (t *Tracker) SetSize(n int64) {
	if t == nil {
		return
	}
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	t.e.job.Size = n
}

// Report records a send's progress. It has the shape replication.PushAll
// takes.
func (t *Tracker) Report(p replication.Progress) {
	if t == nil {
		return
	}
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	t.e.job.Progress[p.Peer] = p
}

// Note adds a line of zdapd's own to the job's log: what it is doing between
// scripts, such as waiting for the restore container to become healthy.
func (t *Tracker) Note(format string, args ...any) {
	if t == nil {
		return
	}
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	for _, l := range strings.Split(strings.TrimRight(fmt.Sprintf(format, args...), "\n"), "\n") {
		t.e.log.add(time.Now(), StreamZdapd, "", l)
	}
}

// Script marks a script as running and returns writers for its stdout and
// stderr that add each line to the job's log. Call done once the script has
// exited, to write out a last line without a newline and clear the running
// script. Without a job the writers discard everything.
func (t *Tracker) Script(path string) (stdout, stderr io.Writer, done func()) {
	if t == nil {
		return io.Discard, io.Discard, func() {}
	}
	name := filepath.Base(path)
	t.r.mu.Lock()
	t.e.job.Script = name
	t.r.mu.Unlock()

	out := &lineWriter{t: t, stream: StreamStdout, script: name}
	errw := &lineWriter{t: t, stream: StreamStderr, script: name}
	return out, errw, func() {
		out.flush()
		errw.flush()
		t.r.mu.Lock()
		defer t.r.mu.Unlock()
		t.e.job.Script = ""
	}
}

func (t *Tracker) end(err error) {
	now := time.Now()
	t.r.mu.Lock()
	defer t.r.mu.Unlock()
	t.closeStage(now)
	t.e.job.Finished = &now
	t.e.job.Script = ""
	if err != nil {
		t.e.job.State, t.e.job.Error = Failed, err.Error()
		t.e.log.add(now, StreamZdapd, "", "job failed: "+err.Error())
		return
	}
	t.e.job.State = Done
}

// lineWriter splits a script's output into lines for the log.
type lineWriter struct {
	t      *Tracker
	stream string
	script string

	mu  sync.Mutex
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.emit(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
	// A script that writes a long line with no newline -- a progress bar
	// redrawn with \r, say -- must not grow the buffer without bound.
	if len(w.buf) > maxLine {
		w.emit(string(w.buf))
		w.buf = w.buf[:0]
	}
	return len(p), nil
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.emit(string(w.buf))
		w.buf = nil
	}
}

// emit adds one line. Caller holds w.mu.
func (w *lineWriter) emit(line string) {
	// Of a line redrawn with \r, what was on screen last is what counts.
	if i := strings.LastIndexByte(strings.TrimRight(line, "\r"), '\r'); i >= 0 {
		line = line[i+1:]
	}
	line = strings.TrimRight(line, "\r")
	w.t.r.mu.Lock()
	defer w.t.r.mu.Unlock()
	seq := w.t.e.log.add(time.Now(), w.stream, w.script, line)
	if strings.TrimSpace(line) != "" {
		w.t.e.job.LastLine = truncate(line)
	}
	if w.stream == StreamStderr && IsErrorLine(line) {
		w.t.e.job.ErrorLine, w.t.e.job.ErrorSeq = truncate(line), seq
	}
}
