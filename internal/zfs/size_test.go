package zfs

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestSizeReadsUsedInBytes(t *testing.T) {
	var got []string
	prev := execZfs
	execZfs = func(_ context.Context, args ...string) ([]byte, []byte, error) {
		got = args
		return []byte("10804248\n"), nil, nil
	}
	t.Cleanup(func() { execZfs = prev })

	z := NewZFS("zdap/1/databases")
	n, err := z.Size(context.Background(), "zdap-postgres-trade-base-2026-12-08T20.02.35")
	if err != nil || n != 10804248 {
		t.Fatalf("Size = %d, %v", n, err)
	}
	want := []string{"get", "-Hp", "-o", "value", "used", "zdap/1/databases/zdap-postgres-trade-base-2026-12-08T20.02.35"}
	if !slices.Equal(got, want) {
		t.Errorf("ran zfs %q, want %q", got, want)
	}

	if _, err := z.Size(context.Background(), "not-a-base"); err == nil {
		t.Error("want an error for a name that is not a base")
	}
	execZfs = func(context.Context, ...string) ([]byte, []byte, error) {
		return nil, []byte("dataset does not exist"), errors.New("exit status 1")
	}
	if _, err := z.Size(context.Background(), "zdap-postgres-trade-base-2026-12-08T20.02.35"); err == nil {
		t.Error("want an error when zfs fails")
	}
}
