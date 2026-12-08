package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/modfin/zdap/internal/fileset"
)

// ConfigVersion is one version of a resource file set as read from an
// instance.
type ConfigVersion struct {
	ID         int64
	InstanceID int64
	Path       string
	Resource   string
	Hash       string
	// BaseKey says which base the set builds; see sharing.BaseKey.
	BaseKey   string
	Set       fileset.Set
	Error     string
	FirstSeen time.Time
	LastSeen  time.Time
	// Removed is when the set was gone from the instance, nil while it is
	// there.
	Removed *time.Time
}

const configCols = `id, instance_id, path, resource, hash, base_key, files, error, first_seen, last_seen, removed`

func scanConfig(row interface{ Scan(...any) error }) (ConfigVersion, error) {
	var v ConfigVersion
	var files, first, last string
	var removed sql.NullString
	if err := row.Scan(&v.ID, &v.InstanceID, &v.Path, &v.Resource, &v.Hash, &v.BaseKey, &files, &v.Error, &first, &last, &removed); err != nil {
		return v, err
	}
	if err := json.Unmarshal([]byte(files), &v.Set); err != nil {
		return v, fmt.Errorf("config version %d: %w", v.ID, err)
	}
	var err error
	if v.FirstSeen, err = time.Parse(time.RFC3339Nano, first); err != nil {
		return v, err
	}
	if v.LastSeen, err = time.Parse(time.RFC3339Nano, last); err != nil {
		return v, err
	}
	if removed.Valid {
		t, err := time.Parse(time.RFC3339Nano, removed.String)
		if err != nil {
			return v, err
		}
		v.Removed = &t
	}
	return v, nil
}

// RecordConfig stores what an instance's configuration looks like now. A set
// whose content is unchanged only has its last_seen moved; a changed or new
// one gets a new version; one that is gone is marked removed. baseKey says
// which base a set builds. It returns how many versions it added or removed.
func (s *Store) RecordConfig(ctx context.Context, instanceID int64, sets []fileset.Set, baseKey func(fileset.Set) string, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	current, err := currentConfig(ctx, tx, instanceID)
	if err != nil {
		return 0, err
	}
	byPath := map[string]ConfigVersion{}
	for _, v := range current {
		byPath[v.Path] = v
	}

	changes := 0
	seen := map[string]bool{}
	for _, set := range sets {
		seen[set.Path] = true
		hash := set.Hash()
		if prev, ok := byPath[set.Path]; ok && prev.Hash == hash {
			if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET last_seen = ? WHERE id = ?`, ts(now), prev.ID); err != nil {
				return 0, err
			}
			continue
		}
		files, err := json.Marshal(set)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO config_versions
			(instance_id, path, resource, hash, base_key, files, error, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			instanceID, set.Path, set.Resource, hash, baseKey(set), string(files), set.Error, ts(now), ts(now)); err != nil {
			return 0, err
		}
		changes++
	}
	for path, v := range byPath {
		if seen[path] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE config_versions SET removed = ? WHERE id = ?`, ts(now), v.ID); err != nil {
			return 0, err
		}
		changes++
	}
	return changes, tx.Commit()
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// latest picks each set's newest version; a set whose newest version is
// removed is no longer on the instance.
const latest = `id IN (SELECT MAX(id) FROM config_versions GROUP BY instance_id, path) AND removed IS NULL`

func currentConfig(ctx context.Context, q queryer, instanceID int64) ([]ConfigVersion, error) {
	return queryConfig(ctx, q, `SELECT `+configCols+` FROM config_versions WHERE instance_id = ? AND `+latest+` ORDER BY path`, instanceID)
}

func queryConfig(ctx context.Context, q queryer, query string, args ...any) ([]ConfigVersion, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigVersion
	for rows.Next() {
		v, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CurrentConfigs returns the sets every instance has now.
func (s *Store) CurrentConfigs(ctx context.Context) ([]ConfigVersion, error) {
	return queryConfig(ctx, s.db, `SELECT `+configCols+` FROM config_versions WHERE `+latest+` ORDER BY resource, instance_id`)
}

// ConfigHistory returns every version of a resource's sets, on every
// instance, newest first.
func (s *Store) ConfigHistory(ctx context.Context, resource string, limit int) ([]ConfigVersion, error) {
	return queryConfig(ctx, s.db, `SELECT `+configCols+` FROM config_versions WHERE resource = ? ORDER BY id DESC LIMIT ?`, resource, limit)
}

// ConfigVersion returns one version.
func (s *Store) ConfigVersion(ctx context.Context, id int64) (ConfigVersion, error) {
	vs, err := queryConfig(ctx, s.db, `SELECT `+configCols+` FROM config_versions WHERE id = ?`, id)
	if err != nil {
		return ConfigVersion{}, err
	}
	if len(vs) == 0 {
		return ConfigVersion{}, ErrNotFound
	}
	return vs[0], nil
}

// PreviousConfig returns the version of the same set before v, if any.
func (s *Store) PreviousConfig(ctx context.Context, v ConfigVersion) (ConfigVersion, error) {
	vs, err := queryConfig(ctx, s.db, `SELECT `+configCols+` FROM config_versions
		WHERE instance_id = ? AND path = ? AND id < ? ORDER BY id DESC LIMIT 1`, v.InstanceID, v.Path, v.ID)
	if err != nil {
		return ConfigVersion{}, err
	}
	if len(vs) == 0 {
		return ConfigVersion{}, ErrNotFound
	}
	return vs[0], nil
}
