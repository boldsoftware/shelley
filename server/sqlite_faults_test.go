package server

import (
	"fmt"
	"testing"

	"shelley.exe.dev/db"
)

// failCommitAfter makes every transaction that fires the trigger event on,
// such as "UPDATE OF exited ON background_jobs", fail at COMMIT rather than
// in its statement: the trigger breaks a deferred foreign key. It returns a
// func that lifts the fault.
//
//rawsql:exempt fault injection: no product write fails a commit on demand
func failCommitAfter(t *testing.T, database *db.DB, on string) (lift func()) {
	t.Helper()
	if err := database.Pool().Exec(t.Context(), fmt.Sprintf(`
		CREATE TABLE fault_parent (id INTEGER PRIMARY KEY);
		CREATE TABLE fault_child (id INTEGER REFERENCES fault_parent(id) DEFERRABLE INITIALLY DEFERRED);
		CREATE TRIGGER fail_commit AFTER %s BEGIN INSERT INTO fault_child VALUES (1); END;
	`, on)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := database.Pool().Exec(t.Context(), "DROP TRIGGER fail_commit"); err != nil {
			t.Fatal(err)
		}
	}
}

// growOnUpdate makes every update of table write a page's worth of data
// too, so that on a full database (see fillTestDB) it fails with
// SQLITE_FULL; an in-place update needs no new page.
//
//rawsql:exempt fault injection: no product write makes an in-place update need a page
func growOnUpdate(t *testing.T, database *db.DB, table string) {
	t.Helper()
	if err := database.Pool().Exec(t.Context(), fmt.Sprintf(`CREATE TRIGGER grow_on_update AFTER UPDATE ON %s BEGIN
		INSERT OR REPLACE INTO settings (key, value) VALUES ('test.grow', hex(zeroblob(4096)));
	END`, table)); err != nil {
		t.Fatal(err)
	}
}
