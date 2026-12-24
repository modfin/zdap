// Package fleet polls the zdapd instances the controller knows about and keeps
// the latest view of each in memory, for the overview.
package fleet

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modfin/zdap"
	"github.com/modfin/zdap/internal/controller/sharing"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/fileset"
	"github.com/modfin/zdap/internal/jobs"
)

// Job is a job as zdapd's mTLS server reports it (GET /replication/jobs).
type Job = jobs.Job

// Snapshot is what the controller last learned about one instance.
type Snapshot struct {
	Instance store.Instance

	Polled time.Time // last attempt
	Seen   time.Time // last time the developer API answered

	Status    *zdap.ServerStatus
	Resources []zdap.PublicResource
	StatusErr string

	Jobs []Job
	// JobsErr is why jobs could not be read; NoTLS says the controller has no
	// certificate, so it did not try.
	JobsErr string
	NoTLS   bool

	// ConfigTried is when the instance's resource configuration was last
	// asked for, ConfigRead when that last worked, and ConfigErr why it did
	// not. The configuration itself is in the store.
	ConfigTried time.Time
	ConfigRead  time.Time
	ConfigErr   string
}

// Up reports whether the developer API answered on the last poll.
func (s *Snapshot) Up() bool { return s.StatusErr == "" && s.Status != nil }

// Running returns the jobs zdapd reports as running, oldest first.
func (s *Snapshot) Running() []Job {
	var out []Job
	for _, j := range s.Jobs {
		if j.State == jobs.Running {
			out = append(out, j)
		}
	}
	sort.SliceStable(out, func(i, k int) bool { return out[i].Started.Before(out[k].Started) })
	return out
}

// Base is a resource's newest base on an instance.
type Base struct {
	Resource        string
	Newest          time.Time // zero when the resource has no base yet
	Snaps           int
	Clones          int
	ClonesKnown     bool // false when the instance does not report clones per resource
	PooledAvailable int
	ClonePoolMin    int
}

// Bases lists every configured resource with its newest base, oldest first,
// so the ones falling behind come first.
func (s *Snapshot) Bases() []Base {
	var out []Base
	for _, r := range s.Resources {
		b := Base{Resource: r.Name, Snaps: len(r.Snaps), ClonePoolMin: r.ClonePool.MinClones}
		for _, sn := range r.Snaps {
			if sn.CreatedAt.After(b.Newest) {
				b.Newest = sn.CreatedAt
			}
		}
		if s.Status != nil {
			d := s.Status.ResourceDetails[r.Name]
			b.PooledAvailable = d.PooledClonesAvailable
			b.Clones, b.ClonesKnown = d.CloneCount(), d.SnapClones != nil
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Newest.Equal(out[j].Newest) {
			return out[i].Resource < out[j].Resource
		}
		return out[i].Newest.Before(out[j].Newest)
	})
	return out
}

// SnapClones counts the resource's clones per base, keyed by the base's
// creation time in Unix seconds, whoever owns them. The listed resources only
// carry the controller's own clones, so this comes from the status. ok is
// false when the instance does not report it.
func (s *Snapshot) SnapClones(resource string) (counts map[int64]int, ok bool) {
	if s.Status == nil {
		return nil, false
	}
	d := s.Status.ResourceDetails[resource]
	if d.SnapClones == nil {
		return nil, false
	}
	counts = make(map[int64]int, len(d.SnapClones))
	for at, n := range d.SnapClones {
		counts[at.Unix()] += n
	}
	return counts, true
}

// Base is one resource's newest base on the instance; nil when the instance
// does not report the resource, or has not been read yet.
func (s *Snapshot) Base(resource string) *Base {
	for _, b := range s.Bases() {
		if b.Resource == resource {
			return &b
		}
	}
	return nil
}

// Fleet polls instances and holds their snapshots.
type Fleet struct {
	store          *store.Store
	interval       time.Duration
	configInterval time.Duration
	// configNow makes the next poll read every instance's configuration,
	// whenever it was last read.
	configNow atomic.Bool
	user      string
	api       *http.Client
	mtls      *http.Client // nil without a controller certificate

	mu    sync.RWMutex
	snaps map[int64]*Snapshot
	kick  chan struct{}
}

// New makes a Fleet. tlsCfg may be nil.
func New(st *store.Store, interval, configInterval time.Duration, user string, tlsCfg *tls.Config) *Fleet {
	f := &Fleet{
		store:          st,
		interval:       interval,
		configInterval: configInterval,
		user:           user,
		api:            &http.Client{Timeout: 5 * time.Second},
		snaps:          map[int64]*Snapshot{},
		kick:           make(chan struct{}, 1),
	}
	if tlsCfg != nil {
		f.mtls = &http.Client{
			Timeout:   5 * time.Second,
			Transport: &http.Transport{TLSClientConfig: tlsCfg, ForceAttemptHTTP2: false},
		}
	}
	return f
}

// Run polls until ctx is done.
func (f *Fleet) Run(ctx context.Context) {
	t := time.NewTicker(f.interval)
	defer t.Stop()
	for {
		f.pollAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-f.kick:
		}
	}
}

// RefreshConfig reads every instance's configuration on a poll right away.
func (f *Fleet) RefreshConfig() {
	f.configNow.Store(true)
	f.PollSoon()
}

// PollSoon asks for a poll now rather than at the next tick, for example after
// an instance was added.
func (f *Fleet) PollSoon() {
	select {
	case f.kick <- struct{}{}:
	default:
	}
}

// Snapshots returns the latest snapshot of every instance, in the store's
// order. An instance not polled yet has an empty snapshot.
func (f *Fleet) Snapshots(ctx context.Context) ([]*Snapshot, error) {
	insts, err := f.store.Instances(ctx)
	if err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]*Snapshot, 0, len(insts))
	for _, i := range insts {
		if s, ok := f.snaps[i.ID]; ok {
			c := *s
			c.Instance = i
			out = append(out, &c)
			continue
		}
		out = append(out, &Snapshot{Instance: i, NoTLS: f.mtls == nil})
	}
	return out, nil
}

// Snapshot returns one instance's latest snapshot.
func (f *Fleet) Snapshot(ctx context.Context, id int64) (*Snapshot, error) {
	i, err := f.store.Instance(ctx, id)
	if err != nil {
		return nil, err
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	if s, ok := f.snaps[id]; ok {
		c := *s
		c.Instance = i
		return &c, nil
	}
	return &Snapshot{Instance: i, NoTLS: f.mtls == nil}, nil
}

func (f *Fleet) pollAll(ctx context.Context) {
	insts, err := f.store.Instances(ctx)
	if err != nil {
		slog.Error("could not list instances", "err", err)
		return
	}
	readConfig := f.configNow.Swap(false)
	f.mu.RLock()
	prevs := make([]*Snapshot, len(insts))
	for n, i := range insts {
		prevs[n] = f.snaps[i.ID]
	}
	f.mu.RUnlock()

	var wg sync.WaitGroup
	results := make([]*Snapshot, len(insts))
	for n, i := range insts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[n] = f.poll(ctx, i, prevs[n], readConfig)
		}()
	}
	wg.Wait()

	f.mu.Lock()
	defer f.mu.Unlock()
	keep := map[int64]bool{}
	for _, s := range results {
		keep[s.Instance.ID] = true
		if prev, ok := f.snaps[s.Instance.ID]; ok && !s.Up() {
			// Keep the last known figures, marked as stale by StatusErr, so a
			// blip does not blank the overview.
			s.Status, s.Resources, s.Seen = prev.Status, prev.Resources, prev.Seen
		}
		f.snaps[s.Instance.ID] = s
	}
	for id := range f.snaps {
		if !keep[id] {
			delete(f.snaps, id)
		}
	}
}

func (f *Fleet) poll(ctx context.Context, i store.Instance, prev *Snapshot, readConfig bool) *Snapshot {
	s := &Snapshot{Instance: i, Polled: time.Now(), NoTLS: f.mtls == nil}
	if prev != nil {
		s.ConfigTried, s.ConfigRead, s.ConfigErr = prev.ConfigTried, prev.ConfigRead, prev.ConfigErr
	}
	// A read that failed is tried again on the next poll rather than after a
	// whole interval: it is usually an instance that was restarting.
	if f.mtls != nil && (readConfig || s.ConfigErr != "" || time.Since(s.ConfigTried) >= f.configInterval) {
		f.readConfig(ctx, i, s)
	}

	cli := zdap.NewClient(f.api, f.user, i.APIAddr)
	if st, err := cli.Status(); err != nil {
		s.StatusErr = err.Error()
	} else if res, err := cli.GetResources(); err != nil {
		s.StatusErr = err.Error()
	} else {
		s.Status, s.Resources, s.Seen = st, res, time.Now()
	}

	if f.mtls != nil {
		var list []Job
		if err := f.get(ctx, i, "/replication/jobs", &list); err != nil {
			s.JobsErr = err.Error()
		} else {
			for k := range list {
				list[k].RecheckErrorLine()
			}
			s.Jobs = list
			f.archive(ctx, i, list)
		}
	}
	return s
}

// readConfig reads the instance's resource configuration into the store.
func (f *Fleet) readConfig(ctx context.Context, i store.Instance, s *Snapshot) {
	s.ConfigTried = time.Now()
	var body struct {
		Sets []fileset.Set `json:"sets"`
	}
	if err := f.get(ctx, i, "/replication/config", &body); err != nil {
		if errors.Is(err, errGone) {
			err = errors.New("this zdapd does not serve its configuration yet (GET /replication/config)")
		}
		s.ConfigErr = err.Error()
		return
	}
	n, err := f.store.RecordConfig(ctx, i.ID, body.Sets, sharing.BaseKey, s.ConfigTried)
	if err != nil {
		slog.Error("could not store configuration", "instance", i.Name, "err", err)
		s.ConfigErr = "could not store: " + err.Error()
		return
	}
	if n > 0 {
		slog.Info("configuration changed", "instance", i.Name, "changes", n)
	}
	s.ConfigRead, s.ConfigErr = s.ConfigTried, ""
}

// archive copies the instance's finished jobs, with their logs, into the
// store, each once. zdapd keeps only its last hundred finished jobs and loses
// them all when it restarts, so this is where a job's history starts.
func (f *Fleet) archive(ctx context.Context, i store.Instance, list []Job) {
	stored, err := f.store.StoredFinished(ctx, i.ID)
	if err != nil {
		slog.Error("could not read stored jobs", "instance", i.Name, "err", err)
		return
	}
	for _, j := range list {
		if j.State == jobs.Running || stored[j.ID] {
			continue
		}
		log, err := f.Log(ctx, i, j.ID, 0)
		if err != nil {
			// Tried again on the next poll.
			slog.Warn("could not fetch job log", "instance", i.Name, "job", j.ID, "err", err)
			continue
		}
		if err := f.store.SaveJob(ctx, i.ID, j, log); err != nil {
			slog.Error("could not store job", "instance", i.Name, "job", j.ID, "err", err)
		}
	}
}

// Log fetches a job's log lines after sequence number after from the instance.
func (f *Fleet) Log(ctx context.Context, i store.Instance, jobID string, after int) (jobs.Log, error) {
	var l jobs.Log
	if f.mtls == nil {
		return l, errNoTLS
	}
	err := f.get(ctx, i, fmt.Sprintf("/replication/jobs/%s/log?after=%d", url.PathEscape(jobID), after), &l)
	return l, err
}

var errNoTLS = errors.New("the controller has no client certificate (CONTROLLER_TLS_*)")

// errGone is a job the instance no longer has.
var errGone = errors.New("job not found on the instance")

// get fetches a JSON document from the instance's mTLS server.
func (f *Fleet) get(ctx context.Context, i store.Instance, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+i.ReplicationAddr()+path, nil)
	if err != nil {
		return err
	}
	res, err := f.mtls.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return errGone
	}
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("GET %s: %s: %s", path, res.Status, body)
	}
	if err := json.NewDecoder(res.Body).Decode(v); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	return nil
}

// History is an instance's jobs, newest first: the ones the instance still
// reports, as it reports them now, and before them the ones only the store
// has.
func (f *Fleet) History(ctx context.Context, snap *Snapshot, limit int) ([]Job, error) {
	stored, err := f.store.Jobs(ctx, snap.Instance.ID, limit)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]Job, 0, len(snap.Jobs)+len(stored))
	for _, j := range snap.Jobs {
		seen[j.ID] = true
		out = append(out, j)
	}
	for _, j := range stored {
		if !seen[j.ID] {
			out = append(out, j)
		}
	}
	sort.SliceStable(out, func(i, k int) bool { return out[i].Started.After(out[k].Started) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Job finds one of an instance's jobs, live from the instance if it still has
// it, otherwise from the store. live says which.
func (f *Fleet) Job(ctx context.Context, snap *Snapshot, jobID string) (j Job, live bool, err error) {
	for _, j := range snap.Jobs {
		if j.ID == jobID {
			return j, true, nil
		}
	}
	j, err = f.store.Job(ctx, snap.Instance.ID, jobID)
	return j, false, err
}

// JobLog returns a job's log after sequence number after: from the instance
// while it has the job, otherwise from the store.
func (f *Fleet) JobLog(ctx context.Context, i store.Instance, jobID string, after int, live bool) (jobs.Log, error) {
	if live {
		l, err := f.Log(ctx, i, jobID, after)
		if !errors.Is(err, errGone) {
			return l, err
		}
	}
	return f.store.JobLog(ctx, i.ID, jobID, after)
}
