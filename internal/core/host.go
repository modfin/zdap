package core

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
)

// memInfo is the host's memory as ServerStatus reports it, in bytes.
type memInfo struct {
	Total, Free, Used, Cached uint64
}

func readMemInfo() (memInfo, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return memInfo{}, err
	}
	defer f.Close()
	return parseMemInfo(f)
}

// parseMemInfo reads /proc/meminfo. Cached counts reclaimable slab as well as
// the page cache, and Used is what is left once free memory, buffers and that
// cache are taken away: memory that cannot simply be handed back. The ZFS ARC
// is not part of the page cache, so it is counted as used.
func parseMemInfo(r io.Reader) (memInfo, error) {
	fields := map[string]uint64{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		// "MemTotal:       32765432 kB"
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		v, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return memInfo{}, fmt.Errorf("meminfo %s: %w", name, err)
		}
		if len(f) > 1 && f[1] == "kB" {
			v *= 1024
		}
		fields[name] = v
	}
	if err := sc.Err(); err != nil {
		return memInfo{}, err
	}
	for _, name := range []string{"MemTotal", "MemFree", "Buffers", "Cached"} {
		if _, ok := fields[name]; !ok {
			return memInfo{}, fmt.Errorf("meminfo has no %s", name)
		}
	}

	m := memInfo{
		Total:  fields["MemTotal"],
		Free:   fields["MemFree"],
		Cached: fields["Cached"] + fields["SReclaimable"],
	}
	if notUsed := m.Free + fields["Buffers"] + m.Cached; notUsed < m.Total {
		m.Used = m.Total - notUsed
	}
	return m, nil
}

func readLoadAvg() ([3]float64, error) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return [3]float64{}, err
	}
	return parseLoadAvg(string(b))
}

// parseLoadAvg reads the 1, 5 and 15 minute load averages from /proc/loadavg:
// "0.42 0.37 0.31 2/1234 56789".
func parseLoadAvg(s string) ([3]float64, error) {
	var load [3]float64
	f := strings.Fields(s)
	if len(f) < 3 {
		return load, fmt.Errorf("unexpected loadavg %q", s)
	}
	for i := range load {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return load, fmt.Errorf("unexpected loadavg %q: %w", s, err)
		}
		load[i] = v
	}
	return load, nil
}

// arcStats is the part of the ZFS ARC kstats ServerStatus reports, in bytes
// apart from the two counters.
type arcStats struct {
	Size, Target, Min, Max   uint64
	Compressed, Uncompressed uint64
	Reclaims, Throttles      uint64
}

// readArcStats reads the ARC kstats. A host without the ZFS module loaded has
// no ARC to report, which is not an error.
func readArcStats() (arcStats, error) {
	f, err := os.Open("/proc/spl/kstat/zfs/arcstats")
	if errors.Is(err, fs.ErrNotExist) {
		return arcStats{}, nil
	}
	if err != nil {
		return arcStats{}, err
	}
	defer f.Close()
	return parseArcStats(f)
}

// parseArcStats reads /proc/spl/kstat/zfs/arcstats: a kstat header line, a
// "name type data" line, then one statistic per line.
//
// size is what the ARC holds and c its current target, which the kernel pushes
// down towards c_min when it needs memory. compressed_size and
// uncompressed_size are the buffers the ARC keeps compressed, as stored and as
// decompressed. memory_direct_count and
// memory_indirect_count count those requests, made from an allocation and from
// kswapd respectively.
func parseArcStats(r io.Reader) (arcStats, error) {
	fields := map[string]uint64{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 {
			continue
		}
		v, err := strconv.ParseUint(f[2], 10, 64)
		if err != nil {
			continue // the header lines, and the few non-integer stats
		}
		fields[f[0]] = v
	}
	if err := sc.Err(); err != nil {
		return arcStats{}, err
	}
	for _, name := range []string{"size", "c", "c_min", "c_max"} {
		if _, ok := fields[name]; !ok {
			return arcStats{}, fmt.Errorf("arcstats has no %s", name)
		}
	}
	return arcStats{
		Size:         fields["size"],
		Target:       fields["c"],
		Min:          fields["c_min"],
		Max:          fields["c_max"],
		Compressed:   fields["compressed_size"],
		Uncompressed: fields["uncompressed_size"],
		Reclaims:     fields["memory_direct_count"] + fields["memory_indirect_count"],
		Throttles:    fields["memory_throttle_count"],
	}, nil
}
