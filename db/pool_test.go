package db

import (
	"context"
	"strings"
	"testing"
)

// A deferred foreign-key violation succeeds in the callback but fails COMMIT.
// Callers (including persisted disk-notice dismissal) must see that failure.
func TestPoolTxCommitError(t *testing.T) {
	t.Parallel()
	database := setupTestDB(t)
	p := database.Pool()
	ctx := context.Background()
	if err := p.Exec(ctx, `
		CREATE TABLE commit_parent (id INTEGER PRIMARY KEY);
		CREATE TABLE commit_child (parent_id INTEGER REFERENCES commit_parent(id) DEFERRABLE INITIALLY DEFERRED);
	`); err != nil {
		t.Fatal(err)
	}
	commits := 0
	p.OnCommit(func() { commits++ })
	err := p.Tx(ctx, func(ctx context.Context, tx *Tx) error {
		_, err := tx.Conn().ExecContext(ctx, "INSERT INTO commit_child VALUES (42)")
		if err != nil {
			t.Fatalf("insert should succeed until commit: %v", err)
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "commit") {
		t.Fatalf("Tx error = %v, want commit error", err)
	}
	if commits != 0 {
		t.Fatalf("failed commit fired %d hooks", commits)
	}
	var count int
	if err := p.Rx(ctx, func(ctx context.Context, rx *Rx) error {
		return rx.Conn().QueryRowContext(ctx, "SELECT count(*) FROM commit_child").Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("failed commit left %d rows", count)
	}
	if err := p.Tx(ctx, func(ctx context.Context, tx *Tx) error {
		_, err := tx.Conn().ExecContext(ctx, "INSERT INTO commit_parent VALUES (42); INSERT INTO commit_child VALUES (42)")
		return err
	}); err != nil {
		t.Fatalf("connection was not usable after rollback: %v", err)
	}
	if commits != 1 {
		t.Fatalf("successful commit fired %d hooks, want 1", commits)
	}
}

// A callback that panics after writing must not have its writes committed
// while the panic unwinds.
func TestPoolTxPanicRollsBack(t *testing.T) {
	t.Parallel()
	p := setupTestDB(t).Pool()
	ctx := context.Background()
	if err := p.Exec(ctx, "CREATE TABLE panic_t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	commits := 0
	p.OnCommit(func() { commits++ })
	insert := func(ctx context.Context, tx *Tx) error {
		_, err := tx.Conn().ExecContext(ctx, "INSERT INTO panic_t DEFAULT VALUES")
		return err
	}
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Fatalf("recovered %v, want boom", r)
			}
		}()
		p.Tx(ctx, func(ctx context.Context, tx *Tx) error {
			if err := insert(ctx, tx); err != nil {
				t.Fatal(err)
			}
			panic("boom")
		})
	}()
	if commits != 0 {
		t.Fatalf("panicking callback fired %d commit hooks", commits)
	}
	if err := p.Tx(ctx, insert); err != nil {
		t.Fatalf("connection was not usable after panic: %v", err)
	}
	var count int
	if err := p.Rx(ctx, func(ctx context.Context, rx *Rx) error {
		return rx.Conn().QueryRowContext(ctx, "SELECT count(*) FROM panic_t").Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 || commits != 1 {
		t.Fatalf("got %d rows and %d commit hooks, want 1 and 1", count, commits)
	}
}

// A callback that returned nil has done its work: Tx commits it and says so,
// even if the context was canceled by then.
func TestPoolTxCommitsAfterCancel(t *testing.T) {
	t.Parallel()
	p := setupTestDB(t).Pool()
	if err := p.Exec(context.Background(), "CREATE TABLE cancel_t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	commits := 0
	p.OnCommit(func() { commits++ })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := p.Tx(ctx, func(ctx context.Context, tx *Tx) error {
		_, err := tx.Conn().ExecContext(ctx, "INSERT INTO cancel_t DEFAULT VALUES")
		cancel()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := p.Rx(context.Background(), func(ctx context.Context, rx *Rx) error {
		return rx.Conn().QueryRowContext(ctx, "SELECT count(*) FROM cancel_t").Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 || commits != 1 {
		t.Fatalf("got %d rows and %d commit hooks, want 1 and 1", count, commits)
	}
}
