package replication

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Rejected means a request was refused before any zfs command ran, because the
// dataset name did not parse or named a resource this node does not serve.
// Callers map it to a 4xx; anything else is a 5xx.
type Rejected struct{ Reason string }

func (e *Rejected) Error() string { return e.Reason }

// Receiver accepts base datasets pushed by peers.
type Receiver struct {
	pool string
	// serves reports whether this node is configured for a resource. A peer
	// certificate proves who is pushing, not what: without this check any peer
	// could create arbitrary datasets in the pool.
	serves func(resource string) bool
	// received is told the resource of each base that is in place after a
	// receive, so the node can start using it without waiting for something
	// else to notice. May be nil.
	received func(resource string)
}

// Watcher is told how a receive goes; jobs.Tracker is one.
type Watcher interface {
	// Report is called about once a second with the bytes received so far.
	// Total stays 0: the sender's estimate does not travel with the stream.
	Report(Progress)
	// Note adds a line to the receive's log.
	Note(format string, args ...any)
}

type nopWatcher struct{}

func (nopWatcher) Report(Progress)     {}
func (nopWatcher) Note(string, ...any) {}

func NewReceiver(pool string, serves func(resource string) bool, received func(resource string)) *Receiver {
	return &Receiver{pool: pool, serves: serves, received: received}
}

// zfsCommand builds the zfs invocations a receive runs. A variable so that
// tests can stand in for zfs without a pool.
var zfsCommand = func(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "zfs", args...)
}

// done reports a base as in place.
func (r *Receiver) done(dataset string) {
	if r.received == nil {
		return
	}
	if resource, ok := ParseBaseName(dataset); ok {
		r.received(resource)
	}
}

// authorize is the only gate between a peer and `zfs recv`.
func (r *Receiver) authorize(dataset string) error {
	resource, ok := ParseBaseName(dataset)
	if !ok {
		return &Rejected{Reason: fmt.Sprintf("%q is not a base dataset name", dataset)}
	}
	if !r.serves(resource) {
		return &Rejected{Reason: fmt.Sprintf("resource %q is not configured on this node", resource)}
	}
	return nil
}

// Recv streams a zfs send into the pool. -s keeps a resume token on failure, so
// an interrupted transfer of a large base continues instead of restarting.
//
// Receiving a base this node already holds is a success, not an error. A
// transient failure after the data landed -- a recovered panic, a dropped
// response -- leaves the sender believing the push failed, and because a
// complete dataset has no resume token the next attempt is a full send. Without
// this check that send would hit "destination already exists" and keep failing
// for as long as the base lives.
//
// A base that is in place when Recv returns nil is reported to received, the
// one that was already here included, since the failure that made the sender
// retry may have come before it was reported.
//
// from names the sender, for w; w may be nil.
func (r *Receiver) Recv(ctx context.Context, dataset, from string, body io.Reader, w Watcher) error {
	if w == nil {
		w = nopWatcher{}
	}
	if err := r.authorize(dataset); err != nil {
		return err
	}
	target := Path(r.pool, dataset)

	complete, err := r.alreadyComplete(ctx, dataset)
	if err != nil {
		return err
	}
	if complete {
		w.Note("%s is already here, complete: discarding the stream", dataset)
		// Drain so the sender sees the stream consumed rather than a reset.
		_, _ = io.Copy(io.Discard, body)
		r.done(dataset)
		return nil
	}

	// Counter below the buffer: see countingReader.
	counted := &countingReader{r: body}
	started := time.Now()
	emit := func() {
		n := counted.n.Load()
		var rate int64
		if s := time.Since(started).Seconds(); s > 0 {
			rate = int64(float64(n) / s)
		}
		w.Report(Progress{Peer: from, Dataset: dataset, Sent: n, Rate: rate, Updated: time.Now()})
	}
	defer emit() // one final reading after the stream ends
	defer reportEvery(time.Second, emit)()

	cmd := zfsCommand(ctx, "recv", "-s", target)
	// exec copies a non-*os.File stdin with its own 32 KB io.Copy; buffering
	// here gives that the WriteTo path instead. See streamBuffer.
	cmd.Stdin = bufio.NewReaderSize(counted, streamBuffer)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("zfs recv %s: %w: %s", target, err, strings.TrimSpace(stderr.String()))
	}
	r.done(dataset)
	return nil
}

// ResumeToken returns the token for a partially received dataset, or "" when
// there is nothing to resume.
func (r *Receiver) ResumeToken(ctx context.Context, dataset string) (string, error) {
	if err := r.authorize(dataset); err != nil {
		return "", err
	}
	target := Path(r.pool, dataset)

	cmd := zfsCommand(ctx, "get", "-H", "-o", "value", "receive_resume_token", target)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		// A dataset that does not exist yet is the normal first-send case, not
		// an error: there is simply nothing to resume.
		if strings.Contains(stderr.String(), "does not exist") {
			return "", nil
		}
		return "", fmt.Errorf("zfs get receive_resume_token %s: %w: %s", target, err, strings.TrimSpace(stderr.String()))
	}
	token := strings.TrimSpace(stdout.String())
	if token == "-" {
		return "", nil
	}
	return token, nil
}

// alreadyComplete reports whether the dataset is present and not mid-transfer.
// A dataset holding a resume token is a partial receive and must be resumed,
// not skipped.
func (r *Receiver) alreadyComplete(ctx context.Context, dataset string) (bool, error) {
	target := Path(r.pool, dataset)

	cmd := zfsCommand(ctx, "list", "-H", "-o", "name", target)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(stderr.String(), "does not exist") {
			return false, nil
		}
		return false, fmt.Errorf("zfs list %s: %w: %s", target, err, strings.TrimSpace(stderr.String()))
	}

	token, err := r.ResumeToken(ctx, dataset)
	if err != nil {
		return false, err
	}
	return token == "", nil
}
