package api

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_pickBase(t *testing.T) {
	bases := []string{
		"zdap-postgres-irma-base-2026-11-20T04.00.00",
		"zdap-postgres-irma-v3-base-2026-11-21T04.00.00",
		"zdap-postgres-irma-v3-base-2026-11-22T04.00.00",
		// newest, but its restore failed: no @snap
		"zdap-postgres-irma-v3-base-2026-11-23T04.00.00",
	}
	snaps := []string{
		"zdap-postgres-irma-base-2026-11-20T04.00.00@snap",
		"zdap-postgres-irma-v3-base-2026-11-21T04.00.00@snap",
		"zdap-postgres-irma-v3-base-2026-11-22T04.00.00@snap",
	}

	t.Run("newest finished base, not the newest base", func(t *testing.T) {
		got, err := pickBase(bases, snaps, "postgres-irma-v3", "")
		require.NoError(t, err)
		assert.Equal(t, "zdap-postgres-irma-v3-base-2026-11-22T04.00.00", got)
	})

	t.Run("a resource is matched exactly, not as a prefix", func(t *testing.T) {
		got, err := pickBase(bases, snaps, "postgres-irma", "")
		require.NoError(t, err)
		assert.Equal(t, "zdap-postgres-irma-base-2026-11-20T04.00.00", got,
			"postgres-irma must not pick up postgres-irma-v3's bases")
	})

	t.Run("a requested base is accepted when it is one of the resource's finished bases", func(t *testing.T) {
		got, err := pickBase(bases, snaps, "postgres-irma-v3", "zdap-postgres-irma-v3-base-2026-11-21T04.00.00")
		require.NoError(t, err)
		assert.Equal(t, "zdap-postgres-irma-v3-base-2026-11-21T04.00.00", got)
	})

	for name, req := range map[string]string{
		"another resource's base":    "zdap-postgres-irma-base-2026-11-20T04.00.00",
		"a base that never finished": "zdap-postgres-irma-v3-base-2026-11-23T04.00.00",
		"a base that does not exist": "zdap-postgres-irma-v3-base-2026-01-01T00.00.00",
		"not a base name at all":     "../../etc/passwd",
		"a nested path":              "zdap-postgres-irma-v3/x-base-2026-11-21T04.00.00",
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := pickBase(bases, snaps, "postgres-irma-v3", req)
			require.Error(t, err)
			assert.True(t, errors.Is(err, errNoBase), "should map to 404: %v", err)
		})
	}

	t.Run("nothing finished", func(t *testing.T) {
		_, err := pickBase(bases, nil, "postgres-irma-v3", "")
		assert.True(t, errors.Is(err, errNoBase))
	})
}
