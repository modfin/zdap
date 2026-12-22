package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/sharing"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/controller/textdiff"
	"github.com/modfin/zdap/internal/fileset"
)

// variant is the instances whose sets for a resource build the same base.
type variant struct {
	// Letter names the variant within its resource: A for the one most
	// instances have. "?" is the sets whose base cannot be told, because
	// they are incomplete.
	Letter  string
	BaseKey string
	Members []*member
	// Rep is the set the variant is shown by: the definition most of its
	// members have.
	Rep store.ConfigVersion
	// Diffs is how Rep differs from variant A's, for every variant but A.
	Diffs []fileDiff
}

type member struct {
	Instance store.Instance
	Version  store.ConfigVersion
	Letter   string
	// Other says the member's definition differs from its variant's Rep in
	// what does not shape the base, such as its clone pool; Diffs shows how.
	Other       bool
	Diffs       []fileDiff
	Cron        string
	ReplicateTo []string
	// Flow is how the member's bases come and go, checked against the
	// sharing rule.
	Flow sharing.Flow
	// Due is the member's newest base of the resource against its
	// schedule, nil when its instance has not reported the resource (Read
	// says whether it has been read at all).
	Due  *due
	Read bool
}

type fileDiff struct {
	Role         string
	PathA, PathB string
	Lines        []textdiff.Line
	// Note says what the lines do not: a file only one side has, or one
	// that is the same under another name.
	Note string
}

// diffSets compares two sets file by file, by what each file is rather than
// its name.
func diffSets(a, b fileset.Set) []fileDiff {
	ra, rb := sharing.Roles(a), sharing.Roles(b)
	var out []fileDiff
	for _, role := range sharing.RoleOrder {
		fa, okA := ra[role]
		fb, okB := rb[role]
		switch {
		case !okA && !okB:
			continue
		case !okA:
			out = append(out, fileDiff{Role: role, PathB: fb.Path, Note: "only on this side", Lines: textdiff.Diff("", string(fb.Content), 3)})
		case !okB:
			out = append(out, fileDiff{Role: role, PathA: fa.Path, Note: "missing on this side", Lines: textdiff.Diff(string(fa.Content), "", 3)})
		case fa.SHA256 == fb.SHA256 && fa.Mode == fb.Mode:
			if fa.Path != fb.Path {
				out = append(out, fileDiff{Role: role, PathA: fa.Path, PathB: fb.Path, Note: "same content, different name"})
			}
		default:
			d := fileDiff{Role: role, PathA: fa.Path, PathB: fb.Path, Lines: textdiff.Diff(string(fa.Content), string(fb.Content), 3)}
			if fa.Mode != fb.Mode {
				d.Note = "mode " + strconv.FormatUint(uint64(fa.Mode), 8) + " → " + strconv.FormatUint(uint64(fb.Mode), 8)
			}
			out = append(out, d)
		}
	}
	return out
}

// group sorts one resource's current sets into variants.
func group(vs []store.ConfigVersion, insts map[int64]store.Instance) []*variant {
	byKey := map[string]*variant{}
	var out []*variant
	for _, v := range vs {
		vr, ok := byKey[v.BaseKey]
		if !ok {
			vr = &variant{BaseKey: v.BaseKey}
			byKey[v.BaseKey] = vr
			out = append(out, vr)
		}
		m := &member{Instance: insts[v.InstanceID], Version: v}
		if r, ok := sharing.Parse(v.Set); ok {
			m.Cron, m.ReplicateTo = r.Cron, r.ReplicateTo
		}
		vr.Members = append(vr.Members, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.BaseKey == "") != (b.BaseKey == "") {
			return b.BaseKey == ""
		}
		if len(a.Members) != len(b.Members) {
			return len(a.Members) > len(b.Members)
		}
		return firstSeen(a).Before(firstSeen(b))
	})
	for n, vr := range out {
		vr.Letter = string(rune('A' + n))
		if vr.BaseKey == "" {
			vr.Letter = "?"
		}
		// The representative is the definition most members share.
		count := map[string]int{}
		defs := map[*member]string{}
		for _, m := range vr.Members {
			d := sharing.DefinitionKey(m.Version.Set)
			defs[m] = d
			count[d]++
		}
		rep := vr.Members[0]
		for _, m := range vr.Members {
			if count[defs[m]] > count[defs[rep]] {
				rep = m
			}
		}
		vr.Rep = rep.Version
		for _, m := range vr.Members {
			m.Letter = vr.Letter
			if defs[m] != defs[rep] {
				m.Other = true
				m.Diffs = diffSets(vr.Rep.Set, m.Version.Set)
			}
		}
		if n > 0 {
			vr.Diffs = diffSets(out[0].Rep.Set, vr.Rep.Set)
		}
	}
	return out
}

// checkFlow fills in every member's Flow for one resource.
func checkFlow(ctx context.Context, variants []*variant, snaps []*fleet.Snapshot) {
	all := make([]sharing.Peer, 0, len(snaps))
	for _, sn := range snaps {
		all = append(all, peer(sn.Instance))
	}
	var members []sharing.Member
	for _, vr := range variants {
		for _, m := range vr.Members {
			members = append(members, sharing.Member{Peer: peer(m.Instance), BaseKey: vr.BaseKey, Cron: m.Cron, ReplicateTo: m.ReplicateTo})
		}
	}
	// A replicate_to entry can name a host where the instance was added by
	// address. Looked up once per name per page.
	cache := map[string][]string{}
	lookup := func(host string) []string {
		if ips, ok := cache[host]; ok {
			return ips
		}
		lctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		ips, _ := net.DefaultResolver.LookupHost(lctx, host)
		cache[host] = ips
		return ips
	}
	flows := sharing.CheckFlow(members, all, lookup)
	for _, vr := range variants {
		for _, m := range vr.Members {
			m.Flow = flows[m.Instance.ID]
		}
	}
}

func peer(i store.Instance) sharing.Peer {
	return sharing.Peer{ID: i.ID, Name: i.Name, Host: i.Host(), ReplicationPort: i.ReplicationPort}
}

func firstSeen(v *variant) time.Time {
	t := v.Members[0].Version.FirstSeen
	for _, m := range v.Members {
		if m.Version.FirstSeen.Before(t) {
			t = m.Version.FirstSeen
		}
	}
	return t
}

// resourcesView is the matrix of resources by instance.
type resourcesView struct {
	Snaps []*fleet.Snapshot
	Rows  []resourceRow
}

type resourceRow struct {
	Resource string
	// Cells line up with Snaps; nil where the instance does not have the
	// resource.
	Cells    []*member
	Variants int
	// Problems counts the instances whose bases of this resource do not
	// flow as the sharing rule says.
	Problems int
}

func (s *Server) loadConfig(c *echo.Context) ([]*fleet.Snapshot, map[string][]store.ConfigVersion, map[int64]store.Instance, error) {
	ctx := c.Request().Context()
	snaps, err := s.fleet.Snapshots(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	cur, err := s.store.CurrentConfigs(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	insts := map[int64]store.Instance{}
	for _, sn := range snaps {
		insts[sn.Instance.ID] = sn.Instance
	}
	byRes := map[string][]store.ConfigVersion{}
	for _, v := range cur {
		name := v.Resource
		if name == "" {
			name = v.Path // a yml that does not parse is shown under its file
		}
		byRes[name] = append(byRes[name], v)
	}
	return snaps, byRes, insts, nil
}

func (s *Server) resources(c *echo.Context) error {
	snaps, byRes, insts, err := s.loadConfig(c)
	if err != nil {
		return err
	}
	v := resourcesView{Snaps: snaps}
	for name, vs := range byRes {
		row := resourceRow{Resource: name, Cells: make([]*member, len(snaps))}
		variants := group(vs, insts)
		checkFlow(c.Request().Context(), variants, snaps)
		for _, vr := range variants {
			for _, m := range vr.Members {
				if m.Flow.Problems() {
					row.Problems++
				}
				for n, sn := range snaps {
					if sn.Instance.ID == m.Instance.ID {
						row.Cells[n] = m
					}
				}
			}
		}
		row.Variants = len(variants)
		v.Rows = append(v.Rows, row)
	}
	sort.Slice(v.Rows, func(i, j int) bool { return v.Rows[i].Resource < v.Rows[j].Resource })
	return s.render(c, http.StatusOK, "resources", "layout", v)
}

// addBases gives every member its newest base of resource, against the
// schedule that renews it. The members' Flow must be filled in.
func addBases(variants []*variant, snaps []*fleet.Snapshot, resource string, now time.Time) {
	crons := cronsOf(variants)
	byID := map[int64]*fleet.Snapshot{}
	for _, sn := range snaps {
		byID[sn.Instance.ID] = sn
	}
	for _, vr := range variants {
		for _, m := range vr.Members {
			sn := byID[m.Instance.ID]
			if sn == nil || sn.Polled.IsZero() {
				continue
			}
			m.Read = true
			if b := sn.Base(resource); b != nil {
				m.Due = dueOf(*b, crons[m.Instance.ID], now)
			}
		}
	}
}

// resourceView is one resource across the fleet.
type resourceView struct {
	Resource string
	Variants []*variant
	Missing  []store.Instance
	History  []historyRow
	// Builds and Transfers are the resource's jobs across the fleet, newest
	// first.
	Builds    []buildRow
	Transfers []transferRow
	// BuildStages are the stage columns of Builds, in order.
	BuildStages []string
	// JobsErr is why the jobs could not be read.
	JobsErr string
}

type historyRow struct {
	Version  store.ConfigVersion
	Instance store.Instance
	Letter   string
}

// historyLimit for a resource's configuration changes.
const configHistoryLimit = 100

func (s *Server) resource(c *echo.Context) error {
	name, err := url.PathUnescape(c.Param("name"))
	if err != nil {
		return c.String(http.StatusNotFound, "no such resource")
	}
	snaps, byRes, insts, err := s.loadConfig(c)
	if err != nil {
		return err
	}
	vs, ok := byRes[name]
	if !ok {
		return c.String(http.StatusNotFound, "no instance has a resource "+name)
	}
	v := resourceView{Resource: name, Variants: group(vs, insts)}
	checkFlow(c.Request().Context(), v.Variants, snaps)
	addBases(v.Variants, snaps, name, time.Now())
	has := map[int64]bool{}
	letters := map[string]string{}
	for _, vr := range v.Variants {
		letters[vr.BaseKey] = vr.Letter
		for _, m := range vr.Members {
			has[m.Instance.ID] = true
		}
	}
	for _, sn := range snaps {
		if !has[sn.Instance.ID] {
			v.Missing = append(v.Missing, sn.Instance)
		}
	}
	hist, err := s.store.ConfigHistory(c.Request().Context(), name, configHistoryLimit)
	if err != nil {
		return err
	}
	for _, h := range hist {
		v.History = append(v.History, historyRow{Version: h, Instance: insts[h.InstanceID], Letter: letters[h.BaseKey]})
	}
	v.BuildStages = buildStages
	if stored, err := s.store.ResourceJobs(c.Request().Context(), name, resourceJobLimit); err != nil {
		v.JobsErr = err.Error()
	} else {
		v.Builds, v.Transfers = resourceHistory(name, stored, snaps, insts, time.Now())
	}
	return s.render(c, http.StatusOK, "resource", "layout", v)
}

// versionView is one version of a set and what changed from the one before.
type versionView struct {
	Version  store.ConfigVersion
	Instance store.Instance
	Previous *store.ConfigVersion
	Diffs    []fileDiff
}

func (s *Server) configVersion(c *echo.Context) error {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		return c.String(http.StatusNotFound, "no such version")
	}
	ctx := c.Request().Context()
	ver, err := s.store.ConfigVersion(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return c.String(http.StatusNotFound, "no such version")
	}
	if err != nil {
		return err
	}
	inst, err := s.store.Instance(ctx, ver.InstanceID)
	if err != nil {
		return err
	}
	v := versionView{Version: ver, Instance: inst}
	prev, err := s.store.PreviousConfig(ctx, ver)
	switch {
	case err == nil:
		v.Previous = &prev
		v.Diffs = diffSets(prev.Set, ver.Set)
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	return s.render(c, http.StatusOK, "version", "layout", v)
}

func (s *Server) refreshConfig(c *echo.Context) error {
	s.fleet.RefreshConfig()
	return c.Redirect(http.StatusSeeOther, "/resources")
}
