package timeline_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/radiergummi/cetacean/internal/cache"
	"github.com/radiergummi/cetacean/internal/timeline"
	"github.com/radiergummi/cetacean/internal/timeline/storetest"
)

func TestSQLite(t *testing.T) {
	storetest.Run(t, func(t *testing.T) func() timeline.Store {
		path := filepath.Join(t.TempDir(), "cetacean.db")

		return func() timeline.Store { return openSQLite(t, path) }
	})
}

// Opened once before, so the second open finds nothing to migrate and must
// take the lock all the same.
func TestSQLite_SecondProcessIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")

	if err := openSQLite(t, path).Close(); err != nil {
		t.Fatal(err)
	}

	first := openSQLite(t, path)
	defer first.Close() //nolint:errcheck // test cleanup

	second, err := timeline.OpenSQLite(context.Background(), path)
	if err == nil {
		_ = second.Close()
		t.Fatal("a second open of a held database succeeded")
	}

	// Startup waits on this error alone, for a process that is letting go.
	if !errors.Is(err, timeline.ErrHeld) {
		t.Fatalf("second open: %v, want ErrHeld", err)
	}

	if err := first.Commit(context.Background(), timeline.Batch{SeenAt: time.Now()}); err != nil {
		t.Fatalf("the first holder cannot commit after the refused open: %v", err)
	}
}

func TestSQLite_FilesAreOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")

	store := openSQLite(t, path)
	defer store.Close() //nolint:errcheck // test cleanup

	err := store.Commit(context.Background(), timeline.Batch{
		Entries: []cache.HistoryEntry{{ID: 1, Timestamp: time.Now(), Type: cache.EventService}},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{path, path + "-wal"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}

		if mode := info.Mode().Perm(); mode != 0600 {
			t.Errorf("%s: mode %o, want 600", filepath.Base(name), mode)
		}
	}
}

// What a newer binary may have done: added a column and a migration this one
// does not know. Naming every column keeps this one reading and writing.
func TestSQLite_OpensANewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")
	ctx := context.Background()

	store := openSQLite(t, path)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	newer := timeline.OpenRaw(t, path)
	for _, stmt := range []string{
		`ALTER TABLE timeline ADD COLUMN later TEXT`,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (9999, 0)`,
		`INSERT INTO timeline (id, kind, at, later) VALUES (1, 'later-kind', 0, 'x')`,
	} {
		if _, err := newer.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	if err := newer.Close(); err != nil {
		t.Fatal(err)
	}

	store = openSQLite(t, path)

	err := store.Commit(ctx, timeline.Batch{
		Entries: []cache.HistoryEntry{
			{ID: 2, Kind: cache.KindChange, Timestamp: time.Now(), Type: cache.EventService},
			{ID: 3, Kind: cache.KindChange, Timestamp: time.Now(), Type: cache.EventService},
		},
		Keep: 1,
	})
	if err != nil {
		t.Fatalf("Commit against a newer schema: %v", err)
	}

	entries, _, err := store.Restore(ctx, 10)
	if err != nil || len(entries) != 1 || entries[0].ID != 3 {
		t.Fatalf("Restore = %+v, err=%v; want only the change 3", entries, err)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	raw := timeline.OpenRaw(t, path)
	defer raw.Close() //nolint:errcheck // test cleanup

	var kept int
	if err := raw.QueryRowContext(
		ctx, `SELECT count(*) FROM timeline WHERE kind = 'later-kind'`,
	).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("rows of the unknown kind = %d, err=%v; want it left alone", kept, err)
	}
}

func TestSQLite_RestoresATaskRecordedBeforeItsReplicaWas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")
	ctx := context.Background()

	store := openSQLite(t, path)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Back to the schema before migration 3, as an older release left it.
	raw := timeline.OpenRaw(t, path)
	for _, stmt := range []string{
		`ALTER TABLE timeline DROP COLUMN slot`,
		`ALTER TABLE timeline DROP COLUMN node_id`,
		`ALTER TABLE timeline DROP COLUMN service_name`,
		`DELETE FROM schema_migrations WHERE version = 3`,
		`INSERT INTO timeline (id, kind, at, type, action, resource_id, name, service_id)
			VALUES (1, 'change', 0, 'task', 'update', 'task1', 'task1', 'svc1')`,
	} {
		if _, err := raw.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store = openSQLite(t, path)
	defer store.Close() //nolint:errcheck // test cleanup

	entries, _, err := store.Restore(ctx, 10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("Restore = %+v, err=%v; want the one task entry", entries, err)
	}

	if e := entries[0]; e.Slot != 0 || e.NodeID != "" || e.ServiceID != "svc1" {
		t.Errorf("entry = %+v, want no replica and its service kept", e)
	}
}

func TestSQLite_MigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")

	for range 2 {
		if err := openSQLite(t, path).Close(); err != nil {
			t.Fatal(err)
		}
	}

	db := timeline.OpenRaw(t, path)
	defer db.Close() //nolint:errcheck // test cleanup

	var versions []int64

	rows, err := db.QueryContext(context.Background(), `SELECT version FROM schema_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck // test cleanup

	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}

		versions = append(versions, v)
	}

	if !slices.Equal(versions, []int64{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("schema_migrations = %v, want [1 2 3 4 5 6]", versions)
	}
}

// A database from before the sequence was stored starts it from what its rows hold.
func TestSQLite_SeedsTheSequenceFromAnOlderDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")
	ctx := context.Background()

	store := openSQLite(t, path)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	older := timeline.OpenRaw(t, path)
	for _, stmt := range []string{
		`DROP TABLE sequence`,
		`DELETE FROM schema_migrations WHERE version = 5`,
		`INSERT INTO timeline (id, kind, at) VALUES (5, 'change', 0)`,
		`INSERT INTO annotations (id, version, at, text, created_at) VALUES (6, 8, 0, 'x', 0)`,
	} {
		if _, err := older.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	if err := older.Close(); err != nil {
		t.Fatal(err)
	}

	store = openSQLite(t, path)
	defer store.Close() //nolint:errcheck // test cleanup

	if _, err := store.Annotations(ctx); err != nil {
		t.Fatal(err)
	}

	write, err := store.BeginAnnotation(ctx)
	if err != nil {
		t.Fatal(err)
	}

	err = write.Delete(ctx, 6)
	write.Release()

	if err != nil {
		t.Fatal(err)
	}

	if _, last, err := store.Restore(ctx, 10); err != nil || last != 8 {
		t.Fatalf("Restore last = %d, err=%v; want 8, the deleted annotation's version", last, err)
	}

	if store.Instance() == "" {
		t.Fatal("no instance after the migration")
	}
}

func TestSQLite_AnnotationWaitEndsWithItsContext(t *testing.T) {
	store := openSQLite(t, filepath.Join(t.TempDir(), "cetacean.db"))
	defer store.Close() //nolint:errcheck // test cleanup

	held, err := store.BeginAnnotation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := store.BeginAnnotation(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("BeginAnnotation while held = %v, want the deadline", err)
	}
}

func openSQLite(t *testing.T, path string) *timeline.SQLite {
	t.Helper()

	store, err := timeline.OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}

	return store
}

func TestSQLite_NoDetailIsNull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")
	store := openSQLite(t, path)

	err := store.Commit(context.Background(), timeline.Batch{
		Entries: []cache.HistoryEntry{{
			ID: 1, Kind: cache.KindChange, Timestamp: time.Now(), Type: cache.EventService,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	raw := timeline.OpenRaw(t, path)
	defer raw.Close() //nolint:errcheck // test cleanup

	var null bool
	if err := raw.QueryRow(`SELECT detail IS NULL FROM timeline WHERE id = 1`).
		Scan(&null); err != nil {
		t.Fatal(err)
	}

	if !null {
		t.Error("an entry with no transitions and no error stored a detail")
	}
}

// One odd row must not cost the whole history: Restore failing makes the
// process run without the store.
func TestSQLite_UnreadableDetailIsDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cetacean.db")
	store := openSQLite(t, path)

	moved := []cache.Transition{{Field: cache.TransitionState, From: "running", To: "failed"}}
	entries := []cache.HistoryEntry{
		{
			ID:          1,
			Kind:        cache.KindChange,
			Timestamp:   time.Now(),
			Type:        cache.EventTask,
			Transitions: moved,
			Error:       "task: boom",
		},
		{
			ID:          2,
			Kind:        cache.KindChange,
			Timestamp:   time.Now(),
			Type:        cache.EventTask,
			Transitions: moved,
		},
	}

	if err := store.Commit(context.Background(), timeline.Batch{Entries: entries}); err != nil {
		t.Fatal(err)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	raw := timeline.OpenRaw(t, path)
	if _, err := raw.Exec(`UPDATE timeline SET detail = '{not json' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}

	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store = openSQLite(t, path)
	defer store.Close() //nolint:errcheck // test cleanup

	got, _, err := store.Restore(context.Background(), 10)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("Restore = %d entries, want 2", len(got))
	}

	if len(got[0].Transitions) != 0 || got[0].Error != "" {
		t.Errorf("entry 1 kept an unreadable detail: %+v", got[0])
	}

	if !slices.Equal(got[1].Transitions, moved) {
		t.Errorf("entry 2: Transitions = %+v, want %+v", got[1].Transitions, moved)
	}
}
