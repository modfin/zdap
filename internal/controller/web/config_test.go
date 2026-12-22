package web

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/modfin/zdap"
	"github.com/modfin/zdap/internal/controller/fleet"
	"github.com/modfin/zdap/internal/controller/sharing"
	"github.com/modfin/zdap/internal/controller/store"
	"github.com/modfin/zdap/internal/fileset"
)

func f(path, content string) fileset.File {
	sum := sha256.Sum256([]byte(content))
	return fileset.File{Path: path, Mode: 0o755, Content: []byte(content), SHA256: hex.EncodeToString(sum[:])}
}

const yml = "name: postgres-jamboree\nretrieval: ./j.retrieval.sh\ncreation: ./j.creation.sh\ndocker:\n  image: postgres:18\n"

func version(id, inst int64, ymlText, creation string) store.ConfigVersion {
	s := fileset.Set{Path: "j.resource.yml", Resource: "postgres-jamboree", Files: []fileset.File{
		f("j.resource.yml", ymlText), f("j.retrieval.sh", "echo /zdap/raw/backup.sql\n"), f("j.creation.sh", creation)}}
	return store.ConfigVersion{ID: id, InstanceID: inst, Path: s.Path, Resource: s.Resource, Hash: s.Hash(),
		BaseKey: sharing.BaseKey(s), Set: s, FirstSeen: time.Now().Add(time.Duration(id) * time.Second), LastSeen: time.Now()}
}

func insts() map[int64]store.Instance {
	m := map[int64]store.Instance{}
	for i := int64(1); i <= 4; i++ {
		m[i] = store.Instance{ID: i, Name: "zdapd-" + string(rune('0'+i))}
	}
	return m
}

const creation = "psql <<EOF\n--CREATE ROLE filedup;\nCREATE DATABASE jamboree;\nEOF\npsql jamboree < dump\n"
const fixed = "psql <<EOF\nCREATE ROLE filedup;\nCREATE DATABASE jamboree;\nEOF\npsql -v ON_ERROR_STOP=1 jamboree < dump\n"

func Test_group(t *testing.T) {
	vs := []store.ConfigVersion{
		version(1, 1, yml+"cron: 25 15 * * 1\n", fixed),
		version(2, 2, yml+"cron: 25 15 * * 1\n", creation),
		version(3, 3, yml, creation),                                  // receives: no cron, same base
		version(4, 4, yml+"clone_pool:\n  min_clones: 1\n", creation), // same base, other clone settings
	}
	g := group(vs, insts())
	if len(g) != 2 {
		t.Fatalf("%d variants, want 2", len(g))
	}
	a, b := g[0], g[1]
	if a.Letter != "A" || len(a.Members) != 3 || b.Letter != "B" || b.Members[0].Instance.ID != 1 {
		t.Fatalf("A = %s with %d, B = %s", a.Letter, len(a.Members), b.Letter)
	}
	for _, m := range a.Members {
		if m.Other != (m.Instance.ID == 4) {
			t.Errorf("%s Other = %v: only the clone pool should count, not cron", m.Instance.Name, m.Other)
		}
	}
	if len(b.Diffs) != 1 || b.Diffs[0].Role != "creation" {
		t.Fatalf("B's diffs = %+v", b.Diffs)
	}
	var lines []string
	for _, l := range b.Diffs[0].Lines {
		lines = append(lines, string(rune(l.Op))+l.Text)
	}
	got := strings.Join(lines, "|")
	if !strings.Contains(got, "---CREATE ROLE filedup;|+CREATE ROLE filedup;") || !strings.Contains(got, "+psql -v ON_ERROR_STOP=1 jamboree < dump") {
		t.Errorf("creation diff = %s", got)
	}
}

func Test_configPages(t *testing.T) {
	vs := []store.ConfigVersion{version(1, 1, yml+"cron: 25 15 * * 1\n", fixed), version(2, 2, yml, creation), version(3, 3, yml, creation)}
	in := insts()
	g := group(vs, in)
	var snaps []*fleet.Snapshot
	row := resourceRow{Resource: "postgres-jamboree", Variants: len(g)}
	for i := int64(1); i <= 4; i++ {
		snaps = append(snaps, &fleet.Snapshot{Instance: in[i], ConfigRead: time.Now()})
		var cell *member
		for _, vr := range g {
			for _, m := range vr.Members {
				if m.Instance.ID == i {
					cell = m
				}
			}
		}
		row.Cells = append(row.Cells, cell)
	}
	snaps[3].ConfigErr = "this zdapd does not serve its configuration yet"
	out := render(t, "resources", "layout", resourcesView{Snaps: snaps, Rows: []resourceRow{row}})
	wantIn(t, out, `href="/resources/postgres-jamboree"`, "2 variants", `<span class="var vA"`, `<span class="var vB"`, "config unreadable", "builds", "receives")

	snaps[0].Polled = time.Now()
	snaps[0].Resources = []zdap.PublicResource{{Name: "postgres-jamboree", Snaps: []zdap.PublicSnap{{CreatedAt: time.Now().Add(-3 * time.Hour)}}}}
	snaps[1].Polled = time.Now()
	snaps[1].Resources = []zdap.PublicResource{{Name: "postgres-jamboree"}}
	addBases(g, snaps, "postgres-jamboree", time.Now())
	out = render(t, "resource", "layout", resourceView{Resource: "postgres-jamboree", Variants: g, Missing: []store.Instance{in[4]},
		History: []historyRow{{Version: vs[0], Instance: in[1], Letter: "B"}}})
	wantIn(t, out, "Variant B", "How it differs from variant A", "ON_ERROR_STOP", "not on zdapd-4", `href="/config/1"`, "25 15 * * 1",
		"<th>Newest base</th>", `<span class="">3h 0m old</span>`, "due in ", "none yet", "not read yet")

	prev := vs[1]
	out = render(t, "version", "layout", versionView{Version: vs[0], Instance: in[1], Previous: &prev, Diffs: diffSets(prev.Set, vs[0].Set)})
	wantIn(t, out, "a different base", `class="op43"`, "CREATE ROLE filedup;")
}

func Test_flowOnPages(t *testing.T) {
	in := insts()
	for id, i := range in {
		i.APIAddr, i.ReplicationPort = "127.0.0.1:4321"+string(rune('0'+id)), 43219+int(id)
		in[id] = i
	}
	// zdapd-1 builds A and sends to zdapd-2 (A, receives) and zdapd-3 (B).
	// zdapd-4 is on A, builds nothing and nobody sends to it.
	vs := []store.ConfigVersion{
		version(1, 1, yml+"cron: 00 1 * * *\nreplicate_to: [\"127.0.0.1:43221\", \"127.0.0.1:43222\"]\n", creation),
		version(2, 2, yml, creation),
		version(3, 3, yml+"cron: 00 2 * * *\n", fixed),
		version(4, 4, yml, creation),
	}
	var snaps []*fleet.Snapshot
	for i := int64(1); i <= 4; i++ {
		snaps = append(snaps, &fleet.Snapshot{Instance: in[i]})
	}
	g := group(vs, in)
	checkFlow(t.Context(), g, snaps)
	flows := map[int64]member{}
	for _, vr := range g {
		for _, m := range vr.Members {
			flows[m.Instance.ID] = *m
		}
	}
	if !flows[1].Flow.Problems() || flows[2].Flow.Problems() || !flows[4].Flow.Starved || flows[3].Flow.Problems() {
		t.Fatalf("flows: 1 %v, 2 %v, 3 %v, 4 starved %v", flows[1].Flow.Problems(), flows[2].Flow.Problems(), flows[3].Flow.Problems(), flows[4].Flow.Starved)
	}

	out := render(t, "resource", "layout", resourceView{Resource: "postgres-jamboree", Variants: g})
	wantIn(t, out, "zdapd-3 builds a different base from this resource", "nobody: it builds nothing", "not to zdapd-4, on the same variant", "builds it")

	m1 := flows[1]
	row := resourceRow{Resource: "postgres-jamboree", Variants: len(g), Problems: 2, Cells: []*member{&m1}}
	out = render(t, "resources", "layout", resourcesView{Snaps: snaps[:1], Rows: []resourceRow{row}})
	wantIn(t, out, "replicate_to: 2 problems", `<span class="flowbad" title="replicate_to 127.0.0.1:43222: zdapd-3 builds a different base from this resource. ">!</span>`)
}
