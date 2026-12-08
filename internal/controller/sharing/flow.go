package sharing

import (
	"net"
	"strconv"
	"strings"

	"github.com/modfin/zdap/internal/replication"
)

// Peer is an instance as a replicate_to entry can name it.
type Peer struct {
	ID              int64
	Name            string
	Host            string
	ReplicationPort int
}

func (p Peer) addr() string {
	return net.JoinHostPort(strings.ToLower(p.Host), strconv.Itoa(p.ReplicationPort))
}

// Member is one instance's configuration of a resource, as far as the flow
// of its bases goes.
type Member struct {
	Peer    Peer
	BaseKey string
	// Cron is set on an instance that builds the resource itself.
	Cron        string
	ReplicateTo []string
}

// Target is one replicate_to entry and what it reaches.
type Target struct {
	Entry string
	// Peer is the instance the entry names, nil when it names none the
	// controller knows.
	Peer *Peer
	// Problem says why a base sent there is wasted or refused, empty when
	// the target shares the sender's base.
	Problem string
}

// Flow is how one instance's bases of a resource come and go.
type Flow struct {
	Targets []Target
	// Feeders are the builders that send this instance their base: on its
	// variant, with a cron, and naming it in replicate_to.
	Feeders []Peer
	// Starved is an instance that does not build the resource and that no
	// builder sends it to, so its base never gets newer.
	Starved bool
	// NotSentTo are the instances on this builder's variant that it does not
	// send to. Not a problem on its own: they may build for themselves.
	NotSentTo []Peer
}

// Problems reports whether the flow has anything wrong in it.
func (f Flow) Problems() bool {
	if f.Starved {
		return true
	}
	for _, t := range f.Targets {
		if t.Problem != "" {
			return true
		}
	}
	return false
}

// CheckFlow checks every instance's replicate_to for one resource against the
// sharing rule: bases go to the instances that build the same base. members
// are the instances that have the resource, all every instance the controller
// knows. lookup resolves a host name to addresses, for an entry that names an
// instance by name rather than by the address it was added with; it may be
// nil.
func CheckFlow(members []Member, all []Peer, lookup func(host string) []string) map[int64]Flow {
	byAddr := map[string]*Peer{}
	for i := range all {
		byAddr[all[i].addr()] = &all[i]
	}
	has := map[int64]Member{}
	for _, m := range members {
		has[m.Peer.ID] = m
	}

	resolve := func(entry string, sender Peer) (*Peer, string) {
		// As zdapd reads it: an entry without a port uses the sender's own.
		addr, err := replication.ParsePeer(entry, sender.ReplicationPort)
		if err != nil {
			return nil, err.Error()
		}
		if p, ok := byAddr[addr]; ok {
			return p, ""
		}
		host, port, _ := net.SplitHostPort(addr)
		if net.ParseIP(host) == nil && lookup != nil {
			for _, ip := range lookup(host) {
				if p, ok := byAddr[net.JoinHostPort(ip, port)]; ok {
					return p, ""
				}
			}
		}
		return nil, "not an instance the controller knows"
	}

	out := map[int64]Flow{}
	feeders := map[int64][]Peer{}
	for _, m := range members {
		var f Flow
		targeted := map[int64]bool{}
		for _, e := range m.ReplicateTo {
			t := Target{Entry: e}
			p, problem := resolve(e, m.Peer)
			t.Peer, t.Problem = p, problem
			if p != nil {
				to, ok := has[p.ID]
				switch {
				case p.ID == m.Peer.ID:
					t.Problem = "the instance itself"
				case targeted[p.ID]:
					t.Problem = "listed twice"
				case !ok:
					t.Problem = p.Name + " does not have this resource, and refuses its bases"
				case m.BaseKey == "" || to.BaseKey == "":
					t.Problem = "cannot tell whether " + p.Name + " builds the same base: a configuration is incomplete"
				case to.BaseKey != m.BaseKey:
					t.Problem = p.Name + " builds a different base from this resource"
				}
				targeted[p.ID] = true
				if t.Problem == "" && m.Cron != "" {
					feeders[p.ID] = append(feeders[p.ID], m.Peer)
				}
			}
			f.Targets = append(f.Targets, t)
		}
		if m.Cron != "" && m.BaseKey != "" {
			for _, o := range members {
				if o.Peer.ID != m.Peer.ID && o.BaseKey == m.BaseKey && !targeted[o.Peer.ID] {
					f.NotSentTo = append(f.NotSentTo, o.Peer)
				}
			}
		}
		out[m.Peer.ID] = f
	}
	for _, m := range members {
		f := out[m.Peer.ID]
		f.Feeders = feeders[m.Peer.ID]
		f.Starved = m.Cron == "" && len(f.Feeders) == 0
		out[m.Peer.ID] = f
	}
	return out
}
