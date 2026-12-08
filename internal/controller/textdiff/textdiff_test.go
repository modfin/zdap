package textdiff

import (
	"strings"
	"testing"
)

func render(ls []Line) string {
	var b strings.Builder
	for _, l := range ls {
		if l.Op == Skip {
			b.WriteString("@@\n")
			continue
		}
		b.WriteByte(byte(l.Op))
		b.WriteString(l.Text + "\n")
	}
	return b.String()
}

func Test_Diff(t *testing.T) {
	if Diff("a\nb\n", "a\nb\n", 3) != nil {
		t.Error("equal texts have a diff")
	}
	a := "1\n2\n3\n4\n5\n6\n7\n8\n--CREATE ROLE x;\n9\n"
	b := "1\n2\n3\n4\n5\n6\n7\n8\nCREATE ROLE x;\n9\n"
	got := render(Diff(a, b, 1))
	want := "@@\n 8\n---CREATE ROLE x;\n+CREATE ROLE x;\n 9\n"
	if got != want {
		t.Errorf("diff =\n%s\nwant\n%s", got, want)
	}
	if got := render(Diff("", "x\n", 3)); got != "+x\n" {
		t.Errorf("diff from empty = %q", got)
	}
}
