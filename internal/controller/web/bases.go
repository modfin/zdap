package web

import (
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/utils"
)

// The bases page is for developers rather than for those running zdap: which
// databases are fresh, which nodes have them, and the command that attaches
// one.

// resourceBases is one resource on the bases page.
type resourceBases struct {
	Resource string
	// Bases are the resource's bases across the fleet, newest first.
	Bases []fleetBase
	// Due is the freshest node's newest base against its schedule: a
	// developer can attach to any node, so the resource is as fresh as its
	// best one. Nil when no node has a base.
	Due *due
	// Nodes is how many instances serve the resource.
	Nodes int
	// Building is the builds of the resource running now.
	Building []nodeJob
	// Failed is the resource's latest build, when it failed after the
	// newest base was made: the base is older than it should be.
	Failed *nodeJob
}

// fleetBase is one base, as every node that has it reports it.
type fleetBase struct {
	Name    string
	Created time.Time
	Nodes   []baseNode
}

// baseNode is one node's copy of a base.
type baseNode struct {
	Instance store.Instance
	Up       bool
	Clones   int
	// Command attaches a new clone of exactly this base, on this node.
	Command string
}

type nodeJob struct {
	Instance store.Instance
	Job      fleet.Job
}

// Health is how a developer should read the resource: "ok", "overdue",
// "stale" (overdue past the grace) or "none" (no base anywhere).
func (r resourceBases) Health() string {
	switch {
	case r.Due == nil:
		return "none"
	case r.Due.Stale():
		return "stale"
	case r.Due.Overdue():
		return "overdue"
	}
	return "ok"
}

// Default is the base and node the page offers first: the newest base, on
// the first node that answers.
func (r resourceBases) Default() *baseNode {
	for _, b := range r.Bases {
		for i := range b.Nodes {
			if b.Nodes[i].Up {
				return &b.Nodes[i]
			}
		}
	}
	if len(r.Bases) > 0 && len(r.Bases[0].Nodes) > 0 {
		return &r.Bases[0].Nodes[0]
	}
	return nil
}

// attachCommand is the zdap command that clones the base created at created
// on the node at apiAddr and attaches it to the project.
func attachCommand(apiAddr, resource string, created time.Time) string {
	return fmt.Sprintf("zdap attach @%s %s %s", apiAddr, resource, created.UTC().Format(utils.TimestampFormat))
}

// fleetBases gathers every resource's bases from the snapshots, by resource
// name. crons are the schedules by instance and resource, as schedulesOf
// returns them.
func fleetBases(snaps []*fleet.Snapshot, crons map[int64]map[string][]string, now time.Time) []resourceBases {
	byRes := map[string]*resourceBases{}
	get := func(name string) *resourceBases {
		r, ok := byRes[name]
		if !ok {
			r = &resourceBases{Resource: name}
			byRes[name] = r
		}
		return r
	}
	type key struct {
		res string
		at  int64
	}
	bases := map[key]*fleetBase{}
	for _, sn := range snaps {
		up := sn.Up()
		for _, res := range sn.Resources {
			r := get(res.Name)
			r.Nodes++
			clones, _ := sn.SnapClones(res.Name)
			for _, s := range res.Snaps {
				k := key{res.Name, s.CreatedAt.Unix()}
				b, ok := bases[k]
				if !ok {
					b = &fleetBase{Name: s.Name, Created: s.CreatedAt}
					bases[k] = b
				}
				b.Nodes = append(b.Nodes, baseNode{
					Instance: sn.Instance, Up: up, Clones: clones[s.CreatedAt.Unix()],
					Command: attachCommand(sn.Instance.APIAddr, res.Name, s.CreatedAt),
				})
			}
		}
		for _, b := range sn.Bases() {
			if b.Newest.IsZero() {
				continue
			}
			d := dueOf(b, crons[sn.Instance.ID][b.Resource], now)
			r := get(b.Resource)
			if r.Due == nil || d.Late < r.Due.Late {
				r.Due = d
			}
		}
		for _, j := range sn.Jobs {
			if j.Kind != jobs.Build || j.Resource == "" {
				continue
			}
			r := get(j.Resource)
			switch {
			case j.State == jobs.Running:
				r.Building = append(r.Building, nodeJob{sn.Instance, j})
			case r.Failed == nil || j.Started.After(r.Failed.Job.Started):
				nj := nodeJob{sn.Instance, j}
				r.Failed = &nj // the latest finished build; kept below only if it failed
			}
		}
	}
	for k, b := range bases {
		byRes[k.res].Bases = append(byRes[k.res].Bases, *b)
	}
	out := make([]resourceBases, 0, len(byRes))
	for _, r := range byRes {
		sort.Slice(r.Bases, func(i, j int) bool { return r.Bases[i].Created.After(r.Bases[j].Created) })
		if f := r.Failed; f != nil && (f.Job.State != jobs.Failed || len(r.Bases) > 0 && !f.Job.Started.After(r.Bases[0].Created)) {
			r.Failed = nil
		}
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Resource < out[j].Resource })
	return out
}

type basesView struct {
	Resources []resourceBases
	// Down is the instances that did not answer the last poll: their bases
	// are as last seen.
	Down []store.Instance
}

func (s *Server) bases(c *echo.Context) error {
	snaps, byRes, insts, err := s.loadConfig(c)
	if err != nil {
		return err
	}
	crons := schedulesOf(c.Request().Context(), snaps, byRes, insts)
	v := basesView{Resources: fleetBases(snaps, crons, time.Now())}
	for _, sn := range snaps {
		if !sn.Up() {
			v.Down = append(v.Down, sn.Instance)
		}
	}
	return s.render(c, http.StatusOK, "bases", "layout", v)
}
