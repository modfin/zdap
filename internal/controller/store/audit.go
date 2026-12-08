package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Actions recorded in the audit log.
const (
	ActionAddInstance    = "add instance"
	ActionRemoveInstance = "remove instance"
)

// AuditEntry is one change someone made through the controller.
type AuditEntry struct {
	ID     int64
	At     time.Time
	User   string
	Action string
	Detail string
}

// audit records a change, in the transaction that makes it, so that one is
// never made without the other.
func audit(ctx context.Context, tx *sql.Tx, at time.Time, user, action, detail string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit (at, user, action, detail) VALUES (?, ?, ?, ?)`,
		at.Format(time.RFC3339Nano), user, action, detail)
	return err
}

// Audit returns the latest limit changes, newest first.
func (s *Store) Audit(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, at, user, action, detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.User, &e.Action, &e.Detail); err != nil {
			return nil, err
		}
		if e.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("audit %d: bad time %q: %w", e.ID, at, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
