package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// ftsSegmentPlans says how each of db's connections would run the statement
// FTS5 deletes a merged segment with (fts5DataDelete), every few writes.
func ftsSegmentPlans(t *testing.T, db *DB) []string {
	t.Helper()
	ctx := t.Context()
	conns := []*sql.Conn{<-db.pool.writer}
	defer func() { db.pool.writer <- conns[0] }()
	for range cap(db.pool.readers) {
		c := <-db.pool.readers
		defer func() { db.pool.readers <- c }()
		conns = append(conns, c)
	}
	var plans []string
	for _, c := range conns {
		// EXPLAIN alone doesn't notice a changed schema; a statement does.
		if _, err := c.ExecContext(ctx, "SELECT 1 FROM sqlite_schema LIMIT 1"); err != nil {
			t.Fatal(err)
		}
		rows, err := c.QueryContext(ctx, "EXPLAIN QUERY PLAN SELECT * FROM messages_fts_data WHERE id>=? AND id<=?", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notUsed int
			var detail string
			if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, strings.Join(plan, "; "))
	}
	return plans
}

func staleStatistics(t *testing.T, db *DB) []string {
	t.Helper()
	var rows []string
	err := db.Pool().Rx(t.Context(), func(ctx context.Context, rx *Rx) error {
		r, err := rx.Conn().QueryContext(ctx, `SELECT tbl || '|' || COALESCE(idx, '') || '|' || stat FROM sqlite_stat1
			WHERE tbl LIKE 'messages\_fts\_%' ESCAPE '\' OR stat = '0' OR stat LIKE '0 %'`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var row string
			if err := r.Scan(&row); err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return r.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// Statistics taken while a table was empty (migration 029's ANALYZE, on a
// new database) made FTS5 scan its whole index to delete each segment it
// merged, once the index had grown: importing 5,000 messages took minutes.
func TestMigrate_NoStatisticsOfEmptyTables(t *testing.T) {
	path := t.TempDir() + "/test.db"
	db, err := New(Config{DSN: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := staleStatistics(t, db); len(rows) > 0 {
		t.Errorf("statistics of empty tables after migrating a new database: %v", rows)
	}
	for _, plan := range ftsSegmentPlans(t, db) {
		if !strings.Contains(plan, "SEARCH") {
			t.Errorf("FTS5 segment delete plan on a new database = %q, want a rowid range SEARCH", plan)
		}
	}

	// An older database, whose connections have all loaded its statistics
	// when the migration runs.
	err = db.Pool().Tx(ctx, func(ctx context.Context, tx *Tx) error {
		_, err := tx.Conn().ExecContext(ctx, `INSERT INTO sqlite_stat1 (tbl, idx, stat) VALUES ('messages_fts_data', NULL, '2');
			DELETE FROM migrations WHERE migration_name = '097-drop-empty-table-statistics.sql'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = New(Config{DSN: path}); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, plan := range ftsSegmentPlans(t, db) {
		if strings.Contains(plan, "SEARCH") {
			t.Fatalf("stale statistics did not take: plan %q", plan)
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := staleStatistics(t, db); len(rows) > 0 {
		t.Errorf("statistics of empty tables after migrating: %v", rows)
	}
	for i, plan := range ftsSegmentPlans(t, db) {
		if !strings.Contains(plan, "SEARCH") {
			t.Errorf("connection %d: FTS5 segment delete plan after migrating = %q, want a rowid range SEARCH", i, plan)
		}
	}
}
