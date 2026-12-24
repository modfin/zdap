package jobs

import "testing"

func Test_IsErrorLine(t *testing.T) {
	errorsSeen := []string{
		`psql:/zdap/raw/backup.sql:1234: ERROR:  relation "files" does not exist`,
		`ERROR:  syntax error at or near "x"`,
		`pg_restore: error: could not execute query: ERROR:  role "filedup" does not exist`,
		`pg_restore: warning: errors ignored on restore: 3`,
		`pg_restore: [archiver (db)] Error while PROCESSING TOC:`,
		`pg_restore: from TOC entry 3429; 0 0 ACL COLUMN error postgres`,
		`vacuumdb: error: processing of database "boris" failed: ERROR:  out of memory`,
		`psql: error: connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed`,
		`Error response from daemon: Conflict. The container name "/zdap-boris" is already in use`,
		`Error: No such container: zdap-boris`,
		`creation.sh: line 12: error`,
		`it failed with an error.`,
		`(error)`,
	}
	notErrors := []string{
		`pg_restore: finished item 3429 ACL COLUMN policy_usage.error`,
		`pg_restore: finished item 4023 ACL COLUMN run.error_code`,
		`pg_restore: creating TABLE "public.error_log"`,
		`pg_restore: processing data for table "public"."error"`,
		`pg_restore: creating INDEX "public.idx_errors_at"`,
		`pg_restore: creating FK CONSTRAINT "public.run run_last_error_fkey"`,
		`COPY 1056`,
		`real	0m12.345s`,
		`pg_restore: creating COMMENT "public.COLUMN run.errors"`,
		`terrors and mirrors`,
	}
	for _, l := range errorsSeen {
		if !IsErrorLine(l) {
			t.Errorf("not seen as an error: %s", l)
		}
	}
	for _, l := range notErrors {
		if IsErrorLine(l) {
			t.Errorf("seen as an error: %s", l)
		}
	}
}

func Test_RecheckErrorLine(t *testing.T) {
	j := Job{ErrorLine: `pg_restore: finished item 4023 ACL COLUMN run.error_code`, ErrorSeq: 812}
	j.RecheckErrorLine()
	if j.ErrorLine != "" || j.ErrorSeq != 0 {
		t.Errorf("kept %q at %d", j.ErrorLine, j.ErrorSeq)
	}
	j = Job{ErrorLine: `pg_restore: error: could not execute query`, ErrorSeq: 9}
	j.RecheckErrorLine()
	if j.ErrorLine == "" || j.ErrorSeq != 9 {
		t.Errorf("dropped a real error")
	}
}
