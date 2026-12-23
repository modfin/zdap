package web

import (
	"testing"
	"time"

	"github.com/modfin/zdap"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/sharing"
	"github.com/modfin/zdap/internal/controller/store"
)

// Monday 2026-12-21 12:00 UTC, the zone crons run in.
var monday = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func base(age time.Duration) fleet.Base {
	return fleet.Base{Resource: "r", Newest: monday.Add(-age)}
}

func Test_dueOf(t *testing.T) {
	cases := []struct {
		name  string
		age   time.Duration
		crons []string
		late  time.Duration
		sched bool
		stale bool
	}{
		// Built Saturday 01:00, nightly: Sunday's build is 35h ago.
		{"nightly, two days old", 59 * time.Hour, []string{"0 1 * * *"}, 35 * time.Hour, true, true},
		// Built last night: tonight's is due in 13h.
		{"nightly, built last night", 11 * time.Hour, []string{"0 1 * * *"}, -13 * time.Hour, true, false},
		// Built Thursday 01:00, weekly on Thursdays: not due for four days.
		{"weekly, three days old", 107 * time.Hour, []string{"0 1 * * 4"}, -61 * time.Hour, true, false},
		// Overdue, but within the grace a build and a transfer take.
		{"nightly, a few hours late", 35 * time.Hour, []string{"0 1 * * *"}, 11 * time.Hour, true, false},
		// Two builders: the earlier one is due first.
		{"two feeders", 59 * time.Hour, []string{"0 1 * * 4", "0 1 * * *"}, 35 * time.Hour, true, true},
		{"no schedule, daily assumed", 30 * time.Hour, nil, 6 * time.Hour, false, false},
		{"unparseable cron, daily assumed", 40 * time.Hour, []string{"nonsense"}, 16 * time.Hour, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := dueOf(base(c.age), c.crons, monday)
			if d.Late != c.late || d.Scheduled != c.sched || d.Stale() != c.stale {
				t.Errorf("late %v scheduled %v stale %v, want %v %v %v", d.Late, d.Scheduled, d.Stale(), c.late, c.sched, c.stale)
			}
		})
	}
	// The cron is UTC, whatever zone a time is given in: built at 01:00 UTC,
	// given as 02:00 CET, next due at 01:00 UTC tomorrow.
	built := time.Date(2026, 12, 21, 2, 0, 0, 0, time.FixedZone("CET", 3600))
	if d := dueOf(fleet.Base{Resource: "r", Newest: built}, []string{"0 1 * * *"}, monday); d.Late != -13*time.Hour {
		t.Errorf("built at 01:00 UTC, given in CET: late %v, want -13h", d.Late)
	}
	if d := dueOf(fleet.Base{Resource: "r"}, []string{"0 1 * * *"}, monday); d.Stale() || d.Overdue() {
		t.Error("a resource without a base is neither stale nor overdue")
	}
}

// The weekly base three days old is less outdated than the nightly one two
// days old, though it is older.
func Test_mostOverdue_weighsTheSchedule(t *testing.T) {
	sn := &fleet.Snapshot{Resources: []zdap.PublicResource{
		{Name: "weekly", Snaps: []zdap.PublicSnap{{CreatedAt: monday.Add(-107 * time.Hour)}}},
		{Name: "nightly", Snaps: []zdap.PublicSnap{{CreatedAt: monday.Add(-59 * time.Hour)}}},
		{Name: "none"},
	}}
	d := mostOverdue(sn, map[string][]string{"weekly": {"0 1 * * 4"}, "nightly": {"0 1 * * *"}}, monday)
	if d == nil || d.Resource != "nightly" {
		t.Fatalf("most overdue %+v, want nightly", d)
	}
	if mostOverdue(&fleet.Snapshot{Resources: []zdap.PublicResource{{Name: "none"}}}, nil, monday) != nil {
		t.Error("an instance without bases has no most overdue base")
	}
}

// A receiver is renewed on its feeders' schedule.
func Test_cronsOf_receiverTakesItsFeedersCron(t *testing.T) {
	builder := &member{Instance: store.Instance{ID: 1}, Cron: "0 1 * * *"}
	receiver := &member{Instance: store.Instance{ID: 2}, Flow: sharing.Flow{Feeders: []sharing.Peer{{ID: 1}}}}
	starved := &member{Instance: store.Instance{ID: 3}}
	got := cronsOf([]*variant{{Members: []*member{builder, receiver, starved}}})
	if len(got[1]) != 1 || got[1][0] != "0 1 * * *" || len(got[2]) != 1 || got[2][0] != "0 1 * * *" || len(got[3]) != 0 {
		t.Errorf("crons %v", got)
	}
}
