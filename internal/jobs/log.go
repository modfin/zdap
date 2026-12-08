package jobs

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Streams a log line can come from.
const (
	StreamStdout = "stdout"
	StreamStderr = "stderr"
	// StreamZdapd is zdapd's own account of the job.
	StreamZdapd = "zdapd"
)

// Line is one line of a job's log.
type Line struct {
	Seq    int       `json:"seq"`
	Time   time.Time `json:"t"`
	Stream string    `json:"stream"`
	Script string    `json:"script,omitempty"`
	Text   string    `json:"text"`
}

// Log is part of a job's log, as served on the mTLS server.
type Log struct {
	Lines []Line `json:"lines"`
	// Total is the number of lines written so far, the Seq of the last one.
	Total int `json:"total"`
	// Dropped counts lines dropped from the middle of the log to keep it
	// within its bounds. They are the lines between the head and the tail;
	// Lines skips their sequence numbers.
	Dropped int `json:"dropped,omitempty"`
}

// A job's log keeps its first headLines lines and its last tailLines, each cut
// to maxLine bytes. The start of a restore says what it was asked to do and
// the end says how it went; a verbose pg_restore in between can write
// millions of lines that nobody will read, and the registry keeps up to
// keepFinished jobs in memory.
const (
	headLines = 200
	tailLines = 2000
	maxLine   = 1024
)

type logBuffer struct {
	head    []Line
	tail    []Line
	seq     int
	dropped int
}

func newLogBuffer() *logBuffer { return &logBuffer{} }

// add appends a line and returns its sequence number. Caller holds the
// registry lock.
func (b *logBuffer) add(t time.Time, stream, script, text string) int {
	b.seq++
	l := Line{Seq: b.seq, Time: t, Stream: stream, Script: script, Text: truncate(text)}
	if len(b.head) < headLines {
		b.head = append(b.head, l)
		return l.Seq
	}
	if len(b.tail) == tailLines {
		// Shift rather than ring: tailLines is small, and copying keeps the
		// slice from growing past its bound when the backing array is reused.
		copy(b.tail, b.tail[1:])
		b.tail = b.tail[:tailLines-1]
		b.dropped++
	}
	b.tail = append(b.tail, l)
	return l.Seq
}

// IsErrorLine reports whether a line of stderr reports an error: psql's
// "ERROR:", pg_restore's "error:", a shell's "...: error ...".
func IsErrorLine(text string) bool {
	return strings.Contains(strings.ToLower(text), "error")
}

// since returns the lines after sequence number after. Caller holds the lock.
func (b *logBuffer) since(after int) Log {
	out := Log{Total: b.seq, Dropped: b.dropped, Lines: []Line{}}
	for _, part := range [][]Line{b.head, b.tail} {
		for _, l := range part {
			if l.Seq > after {
				out.Lines = append(out.Lines, l)
			}
		}
	}
	return out
}

// truncate cuts s to maxLine bytes without splitting a UTF-8 sequence.
func truncate(s string) string {
	if len(s) <= maxLine {
		return s
	}
	cut := maxLine
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + " …"
}
