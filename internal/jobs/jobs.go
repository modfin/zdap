// Package jobs tracks the long-running work a zdapd node does -- building a
// base and sending one to peers -- whoever started it: the node's own cron, a
// peer or controller on the mTLS server, or the CLI. Each job records its
// stages, the progress of its sends, and the output of the scripts it ran, so
// that the controller can show what a node is doing and keep the history.
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/modfin/zdap/internal/replication"
)

// Kinds of job.
const (
	Build     = "build"
	Replicate = "replicate"
	// Receive is a base pushed here by another node. It takes no build lock,
	// so it is disk load that a scheduler does not otherwise see.
	Receive = "receive"
)

// Who started a job.
const (
	ByCron = "cron"
	ByAPI  = "api"
	ByCLI  = "cli"
	// ByPeer is a receive: another node started it by pushing.
	ByPeer = "peer"
)

// States of a job.
const (
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

// Stage is one step of a job. Stages follow each other: starting one ends the
// one before, and the job finishing ends the last.
type Stage struct {
	Name     string     `json:"name"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
}

// Job is a job as the mTLS server reports it.
type Job struct {
	ID       string     `json:"id"`
	Kind     string     `json:"kind"`
	Resource string     `json:"resource,omitempty"`
	Trigger  string     `json:"trigger"`
	State    string     `json:"state"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	Error    string     `json:"error,omitempty"`

	// Dataset is the base the job built or sent, once it is known.
	Dataset string `json:"dataset,omitempty"`
	// Size is the base's size in bytes, for a build once it has its
	// snapshot: what a copy of it takes on each node that keeps one.
	Size int64 `json:"size,omitempty"`

	Stages []Stage `json:"stages,omitempty"`

	// Script is the script running right now, empty between scripts.
	// LastLine is the last line any of the job's scripts wrote.
	Script   string `json:"script,omitempty"`
	LastLine string `json:"last_line,omitempty"`

	// ErrorLine is the last line a script wrote to stderr that mentions an
	// error, and ErrorSeq its place in the log. When a restore fails, that is
	// usually the reason, where the last line is often just a timing or a
	// cleanup message. Kept even when the log drops it from the middle.
	ErrorLine string `json:"error_line,omitempty"`
	ErrorSeq  int    `json:"error_seq,omitempty"`

	// LogLines counts the lines written to the job's log so far, so a caller
	// can tell whether there is anything new to fetch.
	LogLines int `json:"log_lines"`

	// Progress per peer, so a scheduler can tell a slow transfer from a stuck
	// one rather than only seeing "running".
	Progress map[string]replication.Progress `json:"progress,omitempty"`
}

// keepFinished caps how many completed jobs are remembered, so a daemon
// building nightly does not accumulate them, and their logs, for its whole
// lifetime. Running jobs are never pruned. The controller copies a finished
// job and its log into its own history, so this only has to outlast the gap
// between two of its polls.
const keepFinished = 100

// Registry holds the node's jobs.
type Registry struct {
	mu   sync.Mutex
	jobs map[string]*entry
}

type entry struct {
	job Job
	log *logBuffer
}

// NewRegistry makes an empty registry.
func NewRegistry() *Registry { return &Registry{jobs: map[string]*entry{}} }

// Start runs fn in the background as a new job and returns its id at once.
// The work gets a context of its own rather than the caller's: a restore
// outlives the request that asked for it, and a poll-and-disconnect must not
// cancel it.
func (r *Registry) Start(kind, resource, trigger string, fn func(context.Context) error) string {
	t := r.begin(kind, resource, trigger)
	go func() { t.end(fn(WithTracker(context.Background(), t))) }()
	return t.id
}

// Run runs fn as a new job and waits for it, for callers that already run in
// a goroutine of their own, such as a cron entry.
func (r *Registry) Run(ctx context.Context, kind, resource, trigger string, fn func(context.Context) error) error {
	t := r.begin(kind, resource, trigger)
	err := fn(WithTracker(ctx, t))
	t.end(err)
	return err
}

func (r *Registry) begin(kind, resource, trigger string) *Tracker {
	e := &entry{
		job: Job{
			ID: newID(), Kind: kind, Resource: resource, Trigger: trigger,
			State: Running, Started: time.Now(),
			Progress: map[string]replication.Progress{},
		},
		log: newLogBuffer(),
	}
	r.mu.Lock()
	r.jobs[e.job.ID] = e
	r.prune()
	r.mu.Unlock()
	return &Tracker{r: r, e: e, id: e.job.ID}
}

// prune drops the oldest finished jobs once there are more than keepFinished.
// Caller holds the lock.
func (r *Registry) prune() {
	var finished []*entry
	for _, e := range r.jobs {
		if e.job.State != Running {
			finished = append(finished, e)
		}
	}
	if len(finished) <= keepFinished {
		return
	}
	sort.Slice(finished, func(i, k int) bool { return finished[i].job.Started.After(finished[k].job.Started) })
	for _, e := range finished[keepFinished:] {
		delete(r.jobs, e.job.ID)
	}
}

// List returns jobs newest first, optionally only those in one state.
func (r *Registry) List(state string) []Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Job, 0, len(r.jobs))
	for _, e := range r.jobs {
		if state != "" && e.job.State != state {
			continue
		}
		out = append(out, e.copyJob())
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Started.After(out[k].Started) })
	return out
}

// Get returns one job.
func (r *Registry) Get(id string) (Job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.jobs[id]
	if !ok {
		return Job{}, false
	}
	return e.copyJob(), true
}

// Log returns a job's log lines with a sequence number above after (0 for
// all of them).
func (r *Registry) Log(id string, after int) (Log, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.jobs[id]
	if !ok {
		return Log{}, false
	}
	return e.log.since(after), true
}

// Running reports whether any job is running. A controller moving the node
// to active waits for this to be false.
func (r *Registry) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.jobs {
		if e.job.State == Running {
			return true
		}
	}
	return false
}

// copyJob detaches a job from the registry. Caller holds the lock.
func (e *entry) copyJob() Job {
	out := e.job
	out.Progress = make(map[string]replication.Progress, len(e.job.Progress))
	for k, v := range e.job.Progress {
		out.Progress[k] = v
	}
	out.Stages = append([]Stage(nil), e.job.Stages...)
	out.LogLines = e.log.seq
	return out
}

// newID uses crypto/rand: job ids are handed out over the network, and a
// guessable id lets a peer poll jobs it did not start.
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("could not generate job id: %v", err))
	}
	return hex.EncodeToString(b[:])
}
