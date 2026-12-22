package web

import (
	"context"
	"sort"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/robfig/cron/v3"
)

// staleGrace is how far past its due build a base may be before it is flagged:
// a build takes hours, and a base sent from another instance arrives after it.
const staleGrace = 12 * time.Hour

// unscheduledEvery is how often a base is assumed to be renewed when no
// schedule for it is known: built by hand, or by an instance the controller
// does not know.
const unscheduledEvery = 24 * time.Hour

// due is how a base stands against the schedule that renews it.
type due struct {
	fleet.Base
	// Scheduled says the base has a known schedule: the instance's own cron,
	// or the crons of the builders that send it the base.
	Scheduled bool
	// Late is how long ago the base should have been replaced: the time since
	// the first scheduled build after it. Negative while it is not due yet.
	Late time.Duration
}

// Stale reports whether the base is overdue by more than the grace.
func (d *due) Stale() bool { return d != nil && !d.Newest.IsZero() && d.Late > staleGrace }

// Overdue reports whether a newer base should exist by now.
func (d *due) Overdue() bool { return d != nil && !d.Newest.IsZero() && d.Late > 0 }

// dueOf places b against crons, the cron expressions that renew it.
func dueOf(b fleet.Base, crons []string, now time.Time) *due {
	d := &due{Base: b}
	if b.Newest.IsZero() {
		return d
	}
	var next time.Time
	for _, c := range crons {
		s, err := cron.ParseStandard(c) // as zdapd parses it
		if err != nil {
			continue
		}
		// zdapd runs its cron in the node's time zone, which the controller
		// does not know: it takes its own, and the grace covers a difference.
		// Base times arrive in UTC, which would put "0 1 * * *" at 01:00 UTC.
		if n := s.Next(b.Newest.In(time.Local)); next.IsZero() || n.Before(next) {
			next = n
		}
	}
	if next.IsZero() {
		next = b.Newest.Add(unscheduledEvery)
	} else {
		d.Scheduled = true
	}
	d.Late = now.Sub(next)
	return d
}

// schedules returns, by instance and resource, the crons that renew the
// instance's base of the resource: its own cron if it builds the resource,
// otherwise those of the builders that send it the base.
func (s *Server) schedules(c *echo.Context) (map[int64]map[string][]string, error) {
	snaps, byRes, insts, err := s.loadConfig(c)
	if err != nil {
		return nil, err
	}
	return schedulesOf(c.Request().Context(), snaps, byRes, insts), nil
}

func schedulesOf(ctx context.Context, snaps []*fleet.Snapshot, byRes map[string][]store.ConfigVersion, insts map[int64]store.Instance) map[int64]map[string][]string {
	out := map[int64]map[string][]string{}
	for name, vs := range byRes {
		variants := group(vs, insts)
		checkFlow(ctx, variants, snaps)
		for id, crons := range cronsOf(variants) {
			if out[id] == nil {
				out[id] = map[string][]string{}
			}
			out[id][name] = crons
		}
	}
	return out
}

// cronsOf returns, for one resource, the crons that renew each member's base.
func cronsOf(variants []*variant) map[int64][]string {
	own := map[int64]string{}
	for _, vr := range variants {
		for _, m := range vr.Members {
			own[m.Instance.ID] = m.Cron
		}
	}
	out := map[int64][]string{}
	for _, vr := range variants {
		for _, m := range vr.Members {
			if m.Cron != "" {
				out[m.Instance.ID] = []string{m.Cron}
				continue
			}
			for _, f := range m.Flow.Feeders {
				if c := own[f.ID]; c != "" {
					out[m.Instance.ID] = append(out[m.Instance.ID], c)
				}
			}
		}
	}
	return out
}

// dues places every base on an instance against its schedule, the most
// overdue first.
func dues(sn *fleet.Snapshot, crons map[string][]string, now time.Time) []*due {
	var out []*due
	for _, b := range sn.Bases() {
		out = append(out, dueOf(b, crons[b.Resource], now))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Late > out[j].Late })
	return out
}

// mostOverdue is the base on an instance that is furthest past its due
// build, or closest to it; nil when the instance has no bases.
func mostOverdue(sn *fleet.Snapshot, crons map[string][]string, now time.Time) *due {
	for _, d := range dues(sn, crons, now) {
		if !d.Newest.IsZero() {
			return d
		}
	}
	return nil
}
