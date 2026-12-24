package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/modfin/zdap/internal/jobs"
	"github.com/modfin/zdap/internal/replication"
)

const jobCols = `job_id, kind, resource, trigger, state, started, finished, error, dataset, last_line, stages, progress, log_total, error_line, error_seq, size`

func scanJob(row interface{ Scan(...any) error }) (jobs.Job, error) {
	var j jobs.Job
	var started string
	var finished sql.NullString
	var stages, progress string
	if err := row.Scan(&j.ID, &j.Kind, &j.Resource, &j.Trigger, &j.State, &started, &finished, &j.Error,
		&j.Dataset, &j.LastLine, &stages, &progress, &j.LogLines, &j.ErrorLine, &j.ErrorSeq, &j.Size); err != nil {
		return j, err
	}
	j.RecheckErrorLine()
	var err error
	if j.Started, err = time.Parse(time.RFC3339Nano, started); err != nil {
		return j, fmt.Errorf("job %s: bad started %q: %w", j.ID, started, err)
	}
	if finished.Valid {
		t, err := time.Parse(time.RFC3339Nano, finished.String)
		if err != nil {
			return j, fmt.Errorf("job %s: bad finished %q: %w", j.ID, finished.String, err)
		}
		j.Finished = &t
	}
	if err := json.Unmarshal([]byte(stages), &j.Stages); err != nil {
		return j, fmt.Errorf("job %s: bad stages: %w", j.ID, err)
	}
	if err := json.Unmarshal([]byte(progress), &j.Progress); err != nil {
		return j, fmt.Errorf("job %s: bad progress: %w", j.ID, err)
	}
	return j, nil
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// StoredFinished returns the ids of an instance's jobs whose finished state is
// already stored, so the poller fetches each finished job's log once.
func (s *Store) StoredFinished(ctx context.Context, instanceID int64) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT job_id FROM jobs WHERE instance_id = ? AND state != 'running'`, instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SaveJob stores a job and its log, replacing what was stored for it before.
func (s *Store) SaveJob(ctx context.Context, instanceID int64, j jobs.Job, log jobs.Log) error {
	stages, err := json.Marshal(j.Stages)
	if err != nil {
		return err
	}
	if j.Progress == nil {
		j.Progress = map[string]replication.Progress{}
	}
	progress, err := json.Marshal(j.Progress)
	if err != nil {
		return err
	}
	var finished any
	if j.Finished != nil {
		finished = ts(*j.Finished)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO jobs (instance_id, `+jobCols+`, log_dropped)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (instance_id, job_id) DO UPDATE SET
			kind = excluded.kind, resource = excluded.resource, trigger = excluded.trigger,
			state = excluded.state, started = excluded.started, finished = excluded.finished,
			error = excluded.error, dataset = excluded.dataset, last_line = excluded.last_line,
			stages = excluded.stages, progress = excluded.progress,
			log_total = excluded.log_total, log_dropped = excluded.log_dropped,
			error_line = excluded.error_line, error_seq = excluded.error_seq, size = excluded.size`,
		instanceID, j.ID, j.Kind, j.Resource, j.Trigger, j.State, ts(j.Started), finished, j.Error,
		j.Dataset, j.LastLine, string(stages), string(progress), log.Total, j.ErrorLine, j.ErrorSeq, j.Size, log.Dropped)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM job_log WHERE instance_id = ? AND job_id = ?`, instanceID, j.ID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO job_log (instance_id, job_id, seq, t, stream, script, text) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, l := range log.Lines {
		if _, err := stmt.ExecContext(ctx, instanceID, j.ID, l.Seq, ts(l.Time), l.Stream, l.Script, l.Text); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Jobs returns an instance's stored jobs, newest first.
func (s *Store) Jobs(ctx context.Context, instanceID int64, limit int) ([]jobs.Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE instance_id = ? ORDER BY started DESC LIMIT ?`, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []jobs.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// InstanceJob is a stored job and the instance it ran on.
type InstanceJob struct {
	InstanceID int64
	jobs.Job
}

// ResourceJobs returns a resource's stored jobs on every instance, newest
// first: its builds, sends and receives, for its history.
func (s *Store) ResourceJobs(ctx context.Context, resource string, limit int) ([]InstanceJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT instance_id, `+jobCols+` FROM jobs WHERE resource = ? ORDER BY started DESC LIMIT ?`, resource, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InstanceJob
	for rows.Next() {
		var id int64
		j, err := scanJob(prefixed{rows, &id})
		if err != nil {
			return nil, err
		}
		out = append(out, InstanceJob{InstanceID: id, Job: j})
	}
	return out, rows.Err()
}

// prefixed scans a leading column into id, then the rest as row would.
type prefixed struct {
	row interface{ Scan(...any) error }
	id  *int64
}

func (p prefixed) Scan(dest ...any) error { return p.row.Scan(append([]any{p.id}, dest...)...) }

// Job returns one stored job.
func (s *Store) Job(ctx context.Context, instanceID int64, jobID string) (jobs.Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE instance_id = ? AND job_id = ?`, instanceID, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrNotFound
	}
	return j, err
}

// ErrLogPruned is a stored job whose log retention has removed.
var ErrLogPruned = errors.New("log removed by retention")

// JobLog returns a stored job's log lines after sequence number after. For a
// job whose log has been pruned it returns ErrLogPruned, with the log's total.
func (s *Store) JobLog(ctx context.Context, instanceID int64, jobID string, after int) (jobs.Log, error) {
	var out jobs.Log
	var pruned sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT log_total, log_dropped, log_pruned FROM jobs WHERE instance_id = ? AND job_id = ?`, instanceID, jobID).
		Scan(&out.Total, &out.Dropped, &pruned)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	if pruned.Valid {
		out.Lines = []jobs.Line{}
		return out, ErrLogPruned
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, t, stream, script, text FROM job_log
		WHERE instance_id = ? AND job_id = ? AND seq > ? ORDER BY seq`, instanceID, jobID, after)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out.Lines = []jobs.Line{}
	for rows.Next() {
		var l jobs.Line
		var t string
		if err := rows.Scan(&l.Seq, &t, &l.Stream, &l.Script, &l.Text); err != nil {
			return out, err
		}
		if l.Time, err = time.Parse(time.RFC3339Nano, t); err != nil {
			return out, err
		}
		out.Lines = append(out.Lines, l)
	}
	return out, rows.Err()
}

// Pruned is what a prune removed.
type Pruned struct {
	Logs     int64 // jobs whose log was removed
	LogLines int64
	Jobs     int64 // jobs removed, with whatever log they still had
}

// PruneJobs removes the logs of jobs that finished before logsBefore, and the
// jobs themselves that finished before jobsBefore. A zero time keeps that
// part. Running jobs are never stored, so never pruned.
func (s *Store) PruneJobs(ctx context.Context, logsBefore, jobsBefore time.Time) (Pruned, error) {
	var p Pruned
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	if !jobsBefore.IsZero() {
		// job_log goes with its job, by the foreign key.
		res, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE finished IS NOT NULL AND finished < ?`, ts(jobsBefore))
		if err != nil {
			return p, err
		}
		p.Jobs, _ = res.RowsAffected()
	}
	if !logsBefore.IsZero() {
		cut := ts(logsBefore)
		res, err := tx.ExecContext(ctx, `DELETE FROM job_log WHERE (instance_id, job_id) IN
			(SELECT instance_id, job_id FROM jobs WHERE finished IS NOT NULL AND finished < ? AND log_pruned IS NULL)`, cut)
		if err != nil {
			return p, err
		}
		p.LogLines, _ = res.RowsAffected()
		res, err = tx.ExecContext(ctx, `UPDATE jobs SET log_pruned = ? WHERE finished IS NOT NULL AND finished < ? AND log_pruned IS NULL`,
			ts(time.Now()), cut)
		if err != nil {
			return p, err
		}
		p.Logs, _ = res.RowsAffected()
	}
	return p, tx.Commit()
}
