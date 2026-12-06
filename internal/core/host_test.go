package core

import (
	"strings"
	"testing"
)

func Test_parseMemInfo(t *testing.T) {
	const meminfo = `MemTotal:       32000000 kB
MemFree:         4000000 kB
MemAvailable:   20000000 kB
Buffers:          500000 kB
Cached:         10000000 kB
SwapCached:            0 kB
SReclaimable:    1500000 kB
HugePages_Total:       0
`
	m, err := parseMemInfo(strings.NewReader(meminfo))
	if err != nil {
		t.Fatal(err)
	}
	want := memInfo{
		Total:  32000000 * 1024,
		Free:   4000000 * 1024,
		Cached: 11500000 * 1024,                                 // Cached + SReclaimable
		Used:   (32000000 - 4000000 - 500000 - 11500000) * 1024, // Total - Free - Buffers - Cached
	}
	if m != want {
		t.Errorf("got %+v, want %+v", m, want)
	}
}

func Test_parseMemInfo_usedNeverUnderflows(t *testing.T) {
	m, err := parseMemInfo(strings.NewReader("MemTotal: 100 kB\nMemFree: 60 kB\nBuffers: 20 kB\nCached: 40 kB\n"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Used != 0 {
		t.Errorf("Used = %d, want 0 rather than a wrapped uint64", m.Used)
	}
}

func Test_parseMemInfo_missingField(t *testing.T) {
	if _, err := parseMemInfo(strings.NewReader("MemTotal: 100 kB\nMemFree: 60 kB\n")); err == nil {
		t.Error("meminfo without Buffers and Cached was accepted")
	}
}

func Test_parseLoadAvg(t *testing.T) {
	got, err := parseLoadAvg("0.42 1.37 12.31 2/1234 56789\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := [3]float64{0.42, 1.37, 12.31}; got != want {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, bad := range []string{"", "0.42 1.37", "a b c 1/2 3"} {
		if _, err := parseLoadAvg(bad); err == nil {
			t.Errorf("parseLoadAvg(%q) was accepted", bad)
		}
	}
}

// The real files, on a Linux host: whatever they hold has to parse.
func Test_readHostStats(t *testing.T) {
	m, err := readMemInfo()
	if err != nil {
		t.Skipf("no /proc/meminfo: %v", err)
	}
	if m.Total == 0 || m.Used > m.Total {
		t.Errorf("implausible memory figures %+v", m)
	}
	if _, err := readLoadAvg(); err != nil {
		t.Error(err)
	}
}

func Test_parseArcStats(t *testing.T) {
	const arcstats = `13 1 0x01 123 33456 8462874560 74984251188668
name                            type data
hits                            4    14022014
c                               4    436028672
c_min                           4    436028672
c_max                           4    12879175680
size                            4    44058984
compressed_size                 4    1459712
uncompressed_size               4    39238656
memory_throttle_count           4    3
memory_direct_count             4    5
memory_indirect_count           4    7
memory_available_bytes          3    -1909847296
`
	got, err := parseArcStats(strings.NewReader(arcstats))
	if err != nil {
		t.Fatal(err)
	}
	want := arcStats{
		Size:         44058984,
		Target:       436028672,
		Min:          436028672,
		Max:          12879175680,
		Compressed:   1459712,
		Uncompressed: 39238656,
		Reclaims:     12, // direct + indirect
		Throttles:    3,
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}

	if _, err := parseArcStats(strings.NewReader("name type data\nhits 4 1\n")); err == nil {
		t.Error("arcstats without size and targets was accepted")
	}
}

// The real file, on a host with ZFS loaded.
func Test_readArcStats(t *testing.T) {
	a, err := readArcStats()
	if err != nil {
		t.Fatal(err)
	}
	if a == (arcStats{}) {
		t.Skip("no ZFS module loaded")
	}
	if a.Max == 0 || a.Min > a.Max || a.Target > a.Max {
		t.Errorf("implausible ARC figures %+v", a)
	}
}
