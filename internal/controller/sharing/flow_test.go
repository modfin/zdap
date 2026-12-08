package sharing

import (
	"strings"
	"testing"
)

var peers = []Peer{
	{ID: 1, Name: "zdapd-1", Host: "127.0.0.1", ReplicationPort: 43220},
	{ID: 2, Name: "zdapd-2", Host: "127.0.0.1", ReplicationPort: 43221},
	{ID: 3, Name: "zdapd-3", Host: "127.0.0.1", ReplicationPort: 43222},
	{ID: 4, Name: "zdapd-4", Host: "10.0.0.4", ReplicationPort: 43220},
	{ID: 5, Name: "nvme", Host: "10.0.0.5", ReplicationPort: 43220},
}

func Test_CheckFlow(t *testing.T) {
	members := []Member{
		// Builds A, sends to 2 (a receiver on A) and to 3 (on B).
		{Peer: peers[0], BaseKey: "A", Cron: "00 1 * * *", ReplicateTo: []string{"127.0.0.1:43221", "127.0.0.1:43222"}},
		{Peer: peers[1], BaseKey: "A"},
		{Peer: peers[2], BaseKey: "B", Cron: "00 2 * * *"},
		// On A, builds nothing, and nobody sends to it.
		{Peer: peers[3], BaseKey: "A"},
		// A builder that sends to: itself, a host by name and without a port,
		// an instance without the resource, and nobody known.
		{Peer: Peer{ID: 6, Name: "zdapd-6", Host: "10.0.0.6", ReplicationPort: 43220}, BaseKey: "A", Cron: "00 3 * * *",
			ReplicateTo: []string{"10.0.0.6", "node4", "10.0.0.5", "10.9.9.9", "not a host!"}},
	}
	all := append(append([]Peer{}, peers...), members[4].Peer)
	lookup := func(h string) []string {
		if h == "node4" {
			return []string{"10.0.0.4"}
		}
		return nil
	}
	fl := CheckFlow(members, all, lookup)

	one := fl[1]
	if one.Targets[0].Problem != "" || !strings.Contains(one.Targets[1].Problem, "different base") {
		t.Errorf("zdapd-1 targets = %+v", one.Targets)
	}
	if one.Starved || !one.Problems() {
		t.Errorf("zdapd-1: starved %v, problems %v", one.Starved, one.Problems())
	}
	if len(fl[2].Feeders) != 1 || fl[2].Feeders[0].ID != 1 || fl[2].Starved {
		t.Errorf("zdapd-2 = %+v, want fed by zdapd-1", fl[2])
	}
	if fl[3].Starved || len(fl[3].Feeders) != 0 {
		t.Errorf("zdapd-3 builds its own: %+v", fl[3])
	}
	// node4 resolves to zdapd-4, which zdapd-6 does feed.
	if fl[4].Starved || len(fl[4].Feeders) != 1 || fl[4].Feeders[0].ID != 6 {
		t.Errorf("zdapd-4 = %+v", fl[4])
	}

	six := fl[6]
	want := []string{"the instance itself", "", "does not have this resource", "not an instance the controller knows", "invalid peer address"}
	for i, w := range want {
		got := six.Targets[i].Problem
		if (w == "") != (got == "") || !strings.Contains(got, w) {
			t.Errorf("target %q: problem %q, want %q", six.Targets[i].Entry, got, w)
		}
	}
	// zdapd-6 does not send to 1 or 2, which share A; that is noted, not a problem.
	var names []string
	for _, p := range six.NotSentTo {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "zdapd-1,zdapd-2" {
		t.Errorf("zdapd-6 not sent to %v", names)
	}
}

func Test_CheckFlow_starved(t *testing.T) {
	fl := CheckFlow([]Member{
		{Peer: peers[0], BaseKey: "A", Cron: "00 1 * * *"},
		{Peer: peers[1], BaseKey: "A"},
	}, peers, nil)
	if !fl[2].Starved || !fl[2].Problems() {
		t.Error("a receiver nobody sends to is not starved")
	}
	if fl[1].Problems() {
		t.Error("a builder that sends nowhere has a problem")
	}
}
