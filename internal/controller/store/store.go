// Package store is the controller's SQLite database.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Mode is how much authority the controller has over an instance.
type Mode string

const (
	ModeMonitoring Mode = "monitoring"
	ModeManaged    Mode = "managed"
	ModeActive     Mode = "active"
)

// Instance is one zdapd instance the controller knows about.
type Instance struct {
	ID   int64
	Name string
	// APIAddr is the ip:port of the developer API. It identifies the instance,
	// since one host can run several, and it is how clients name a server.
	APIAddr string
	// ReplicationPort is where the instance's mTLS server listens, on the same
	// host as the API.
	ReplicationPort int
	Mode            Mode
	CreatedAt       time.Time
	// AddedBy is who added the instance; empty for one added before the
	// controller recorded it.
	AddedBy string
}

// Host is the host part of APIAddr.
func (i Instance) Host() string {
	h, _, _ := net.SplitHostPort(i.APIAddr)
	return h
}

// ReplicationAddr is host:port of the instance's mTLS server.
func (i Instance) ReplicationAddr() string {
	return net.JoinHostPort(i.Host(), strconv.Itoa(i.ReplicationPort))
}

var (
	ErrNotFound  = errors.New("not found")
	ErrDuplicate = errors.New("already exists")
)

// Store wraps the database.
type Store struct {
	db *sql.DB
}

// migrations are applied in order, once each. Append only: never edit one that
// has shipped.
var migrations = []string{
	`CREATE TABLE instances (
		id               INTEGER PRIMARY KEY,
		name             TEXT    NOT NULL,
		api_addr         TEXT    NOT NULL UNIQUE,
		replication_port INTEGER NOT NULL,
		mode             TEXT    NOT NULL DEFAULT 'monitoring' CHECK (mode IN ('monitoring', 'managed', 'active')),
		created_at       TEXT    NOT NULL
	)`,
	// 2: finished jobs and their logs, copied from the instances, which keep
	// only their last hundred and lose them on restart.
	`CREATE TABLE jobs (
		instance_id INTEGER NOT NULL REFERENCES instances(id) ON DELETE CASCADE,
		job_id      TEXT    NOT NULL,
		kind        TEXT    NOT NULL,
		resource    TEXT    NOT NULL DEFAULT '',
		trigger     TEXT    NOT NULL DEFAULT '',
		state       TEXT    NOT NULL,
		started     TEXT    NOT NULL,
		finished    TEXT,
		error       TEXT    NOT NULL DEFAULT '',
		dataset     TEXT    NOT NULL DEFAULT '',
		last_line   TEXT    NOT NULL DEFAULT '',
		stages      TEXT    NOT NULL DEFAULT '[]',
		progress    TEXT    NOT NULL DEFAULT '{}',
		log_total   INTEGER NOT NULL DEFAULT 0,
		log_dropped INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (instance_id, job_id)
	);
	CREATE INDEX jobs_by_start ON jobs (instance_id, started);
	CREATE INDEX jobs_by_resource ON jobs (resource, started);
	CREATE TABLE job_log (
		instance_id INTEGER NOT NULL,
		job_id      TEXT    NOT NULL,
		seq         INTEGER NOT NULL,
		t           TEXT    NOT NULL,
		stream      TEXT    NOT NULL,
		script      TEXT    NOT NULL DEFAULT '',
		text        TEXT    NOT NULL,
		PRIMARY KEY (instance_id, job_id, seq),
		FOREIGN KEY (instance_id, job_id) REFERENCES jobs (instance_id, job_id) ON DELETE CASCADE
	)`,
	// 3: the last error a job's scripts wrote to stderr. Jobs stored before
	// zdapd reported it get it from their stored log, with the same match
	// (SQLite's LIKE ignores ASCII case, as jobs.IsErrorLine does).
	`ALTER TABLE jobs ADD COLUMN error_line TEXT NOT NULL DEFAULT '';
	ALTER TABLE jobs ADD COLUMN error_seq INTEGER NOT NULL DEFAULT 0;
	UPDATE jobs SET
		error_seq = COALESCE((SELECT seq FROM job_log l
			WHERE l.instance_id = jobs.instance_id AND l.job_id = jobs.job_id
			AND l.stream = 'stderr' AND l.text LIKE '%error%' ORDER BY seq DESC LIMIT 1), 0),
		error_line = COALESCE((SELECT text FROM job_log l
			WHERE l.instance_id = jobs.instance_id AND l.job_id = jobs.job_id
			AND l.stream = 'stderr' AND l.text LIKE '%error%' ORDER BY seq DESC LIMIT 1), '')`,
	// 4: the resource file sets read from each instance. A set gets a new
	// version whenever its content changes, so what changed on a node, and
	// when, can be told afterwards. A set that disappears gets removed on its
	// last version.
	`CREATE TABLE config_versions (
		id          INTEGER PRIMARY KEY,
		instance_id INTEGER NOT NULL REFERENCES instances(id) ON DELETE CASCADE,
		path        TEXT    NOT NULL,
		resource    TEXT    NOT NULL DEFAULT '',
		hash        TEXT    NOT NULL,
		base_key    TEXT    NOT NULL DEFAULT '',
		files       TEXT    NOT NULL,
		error       TEXT    NOT NULL DEFAULT '',
		first_seen  TEXT    NOT NULL,
		last_seen   TEXT    NOT NULL,
		removed     TEXT
	);
	CREATE INDEX config_versions_by_path ON config_versions (instance_id, path, id);
	CREATE INDEX config_versions_by_resource ON config_versions (resource, id)`,

	// 5: who changed what. The audit log outlives what it is about, so it
	// names an instance rather than referencing its row.
	`ALTER TABLE instances ADD COLUMN added_by TEXT NOT NULL DEFAULT '';
	CREATE TABLE audit (
		id     INTEGER PRIMARY KEY,
		at     TEXT    NOT NULL,
		user   TEXT    NOT NULL,
		action TEXT    NOT NULL,
		detail TEXT    NOT NULL DEFAULT ''
	)`,

	// 6: the size of the base a build made. 0 for builds before zdapd
	// reported it.
	`ALTER TABLE jobs ADD COLUMN size INTEGER NOT NULL DEFAULT 0`,

	// 7: when a job's log was removed by retention; the job itself stays
	// longer, for the history. By finished time, which is what retention
	// goes by.
	`ALTER TABLE jobs ADD COLUMN log_pruned TEXT;
	CREATE INDEX jobs_by_finished ON jobs (finished)`,
}

// Open opens (creating if needed) the database at path and brings its schema
// up to date.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	// One connection: SQLite serializes writers anyway, and this keeps the
	// pragmas and any transaction on the same connection.
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("could not migrate %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM schema_version`).Scan(&version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := s.db.ExecContext(ctx, `INSERT INTO schema_version (version) VALUES (0)`); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("database is at schema version %d, newer than this controller knows (%d)", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schema_version SET version = ?`, i+1); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

const instanceCols = `id, name, api_addr, replication_port, mode, created_at, added_by`

func scanInstance(row interface{ Scan(...any) error }) (Instance, error) {
	var i Instance
	var mode, created string
	if err := row.Scan(&i.ID, &i.Name, &i.APIAddr, &i.ReplicationPort, &mode, &created, &i.AddedBy); err != nil {
		return i, err
	}
	i.Mode = Mode(mode)
	t, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return i, fmt.Errorf("instance %d: bad created_at %q: %w", i.ID, created, err)
	}
	i.CreatedAt = t
	return i, nil
}

// Instances returns every instance, ordered by name.
func (s *Store) Instances(ctx context.Context) ([]Instance, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+instanceCols+` FROM instances ORDER BY name, api_addr`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instance
	for rows.Next() {
		i, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Instance returns one instance by id.
func (s *Store) Instance(ctx context.Context, id int64) (Instance, error) {
	i, err := scanInstance(s.db.QueryRowContext(ctx, `SELECT `+instanceCols+` FROM instances WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return i, ErrNotFound
	}
	return i, err
}

// AddInstance adds an instance in monitoring mode, the default, so that adding
// one never changes anything on it. by is who added it, for the audit log.
func (s *Store) AddInstance(ctx context.Context, by, name, apiAddr string, replicationPort int) (Instance, error) {
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Instance{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO instances (name, api_addr, replication_port, mode, created_at, added_by) VALUES (?, ?, ?, ?, ?, ?)`,
		name, apiAddr, replicationPort, string(ModeMonitoring), now.Format(time.RFC3339Nano), by)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return Instance{}, fmt.Errorf("instance %s: %w", apiAddr, ErrDuplicate)
		}
		return Instance{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Instance{}, err
	}
	i := Instance{ID: id, Name: name, APIAddr: apiAddr, ReplicationPort: replicationPort, Mode: ModeMonitoring, CreatedAt: now, AddedBy: by}
	if err := audit(ctx, tx, now, by, ActionAddInstance, i.describe()); err != nil {
		return Instance{}, err
	}
	return i, tx.Commit()
}

// DeleteInstance forgets an instance. Nothing on the instance changes. by is
// who removed it, for the audit log.
func (s *Store) DeleteInstance(ctx context.Context, by string, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	i, err := scanInstance(tx.QueryRowContext(ctx, `SELECT `+instanceCols+` FROM instances WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM instances WHERE id = ?`, id); err != nil {
		return err
	}
	if err := audit(ctx, tx, time.Now().UTC(), by, ActionRemoveInstance, i.describe()); err != nil {
		return err
	}
	return tx.Commit()
}

func (i Instance) describe() string {
	return fmt.Sprintf("%s (API %s, replication port %d)", i.Name, i.APIAddr, i.ReplicationPort)
}
