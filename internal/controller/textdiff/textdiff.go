// Package textdiff makes line diffs of resource files for the controller's
// UI. The files are small, so a plain longest-common-subsequence diff is
// enough.
package textdiff

import "strings"

// Op is what a line is in a diff.
type Op byte

const (
	Same Op = ' '
	Del  Op = '-'
	Add  Op = '+'
	// Skip stands for unchanged lines left out between hunks.
	Skip Op = '@'
)

// Line is one line of a diff. For Skip, Text says how many lines were left
// out.
type Line struct {
	Op   Op
	Text string
	// A and B are the line's numbers in the old and new text, 0 when it is
	// not in that text.
	A, B int
}

// maxCells bounds the diff table. Past it, the diff is shown as the whole old
// text removed and the new one added, rather than spending memory on files
// that are not scripts.
const maxCells = 4_000_000

// Diff returns the lines of a and b with what changed, keeping context
// unchanged lines around each change and folding the rest into Skip lines.
// It returns nil when the texts are equal.
func Diff(a, b string, context int) []Line {
	if a == b {
		return nil
	}
	al, bl := split(a), split(b)
	all := lcs(al, bl)
	return fold(all, context)
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func lcs(a, b []string) []Line {
	n, m := len(a), len(b)
	if n*m > maxCells {
		out := make([]Line, 0, n+m)
		for i, l := range a {
			out = append(out, Line{Op: Del, Text: l, A: i + 1})
		}
		for j, l := range b {
			out = append(out, Line{Op: Add, Text: l, B: j + 1})
		}
		return out
	}
	// t[i][j] is the length of the LCS of a[i:] and b[j:].
	t := make([][]int32, n+1)
	for i := range t {
		t[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				t[i][j] = t[i+1][j+1] + 1
			} else {
				t[i][j] = max(t[i+1][j], t[i][j+1])
			}
		}
	}
	var out []Line
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[i] == b[j]:
			out = append(out, Line{Op: Same, Text: a[i], A: i + 1, B: j + 1})
			i++
			j++
		case i < n && (j == m || t[i+1][j] >= t[i][j+1]):
			// Deletions first on a tie, as unified diffs show them.
			out = append(out, Line{Op: Del, Text: a[i], A: i + 1})
			i++
		default:
			out = append(out, Line{Op: Add, Text: b[j], B: j + 1})
			j++
		}
	}
	return out
}

func fold(all []Line, context int) []Line {
	keep := make([]bool, len(all))
	for k, l := range all {
		if l.Op == Same {
			continue
		}
		for c := max(0, k-context); c <= min(len(all)-1, k+context); c++ {
			keep[c] = true
		}
	}
	var out []Line
	skipped := 0
	flush := func() {
		if skipped > 0 {
			out = append(out, Line{Op: Skip, A: skipped})
			skipped = 0
		}
	}
	for k, l := range all {
		if !keep[k] {
			skipped++
			continue
		}
		flush()
		out = append(out, l)
	}
	flush()
	return out
}
