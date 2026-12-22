package timeline

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	json "github.com/goccy/go-json"
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver" // registers "sqlite3"
	"github.com/ncruces/go-sqlite3/vfs"

	"github.com/radiergummi/cetacean/internal/cache"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ringKinds are the kinds the ring holds, and so the ones this version
// restores and retains; rows of other kinds are left alone.
const ringKinds = "kind IN ('" + cache.KindChange + "', '" + cache.KindGap + "')"

// ErrHeld is OpenSQLite's error when another process holds the database.
var ErrHeld = errors.New("the timeline is held by another process")

// SQLite is the Store on a local SQLite database, owned by one process.
type SQLite struct {
	db *sql.DB

	// coverage is this process's coverage row, zero until OpenCoverage.
	coverage int64

	// stored counts the rows of the kinds the ring holds; only a committed
	// insert or delete changes it.
	stored int64

	instance string
}

var _ Store = (*SQLite)(nil)

// OpenSQLite opens and migrates the database at path. It fails when another
// process holds it: EXCLUSIVE locking keeps no shared-memory file, so a data
// directory on NFS works, at the price of a second process being refused.
func OpenSQLite(ctx context.Context, path string) (*SQLite, error) {
	query := url.Values{
		"vfs":     {ownerOnlyVFS},
		"_txlock": {"immediate"},
		"_pragma": {"locking_mode(EXCLUSIVE)", "journal_mode(WAL)", "synchronous(FULL)"},
	}

	db, err := sql.Open("sqlite3", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+query.Encode())
	if err != nil {
		return nil, err
	}

	// The lock belongs to the connection, so there must be exactly one.
	db.SetMaxOpenConns(1)

	if err := migrate(ctx, db); err != nil {
		_ = db.Close()

		if errors.Is(err, sqlite3.BUSY) {
			return nil, fmt.Errorf("timeline %s: %w: %w", path, ErrHeld, err)
		}

		return nil, fmt.Errorf("timeline %s: %w", path, err)
	}

	store := &SQLite{db: db}
	if err := db.QueryRowContext(
		ctx,
		`SELECT instance, (SELECT count(*) FROM timeline WHERE `+ringKinds+`) FROM sequence`,
	).Scan(&store.instance, &store.stored); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("timeline %s: %w", path, err)
	}

	return store, nil
}

func (s *SQLite) Instance() string {
	return s.instance
}

// migrate applies every embedded migration not yet recorded, each in its own
// transaction. Its first transaction is a write, which takes the lock the
// process then holds. A version this binary does not know is left alone.
func migrate(ctx context.Context, db *sql.DB) error {
	applied := map[int64]bool{}

	err := inTx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL
		)`); err != nil {
			return err
		}

		rows, err := tx.QueryContext(ctx, `SELECT version FROM schema_migrations`)
		if err != nil {
			return err
		}
		defer rows.Close() //nolint:errcheck // rows.Err is checked

		for rows.Next() {
			var version int64
			if err := rows.Scan(&version); err != nil {
				return err
			}

			applied[version] = true
		}

		return rows.Err()
	})
	if err != nil {
		return err
	}

	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}

	slices.Sort(files)

	for _, file := range files {
		number, _, _ := strings.Cut(path.Base(file), "_")

		version, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			return fmt.Errorf("migration %s: %w", file, err)
		}

		if applied[version] {
			continue
		}

		body, err := migrations.ReadFile(file)
		if err != nil {
			return err
		}

		err = inTx(ctx, db, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, string(body)); err != nil {
				return err
			}

			_, err := tx.ExecContext(
				ctx,
				`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
				version,
				time.Now().UnixNano(),
			)

			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s: %w", file, err)
		}
	}

	return nil
}

func (s *SQLite) Restore(
	ctx context.Context,
	limit int,
) (entries []cache.HistoryEntry, last uint64, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, at, until,
			type, action, resource_id, name, detail,
			service, stack, service_id, slot, node_id, service_name, recovered, recovered_from,
			actor_subject, actor_name, actor_provider, actor_client, actor_transport
		FROM timeline WHERE `+ringKinds+` ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err is checked

	unreadable := false

	for rows.Next() {
		var (
			e                                               cache.HistoryEntry
			at                                              int64
			until                                           sql.NullInt64
			typ, action, resourceID, name, detail           sql.NullString
			service, stack, serviceID, nodeID, serviceName  sql.NullString
			slot, recoveredFrom                             sql.NullInt64
			recovered                                       sql.NullBool
			subject, actorName, provider, client, transport sql.NullString
		)

		if err := rows.Scan(
			&e.ID, &e.Kind, &at, &until,
			&typ, &action, &resourceID, &name, &detail,
			&service, &stack, &serviceID, &slot, &nodeID, &serviceName, &recovered, &recoveredFrom,
			&subject, &actorName, &provider, &client, &transport,
		); err != nil {
			return nil, 0, err
		}

		e.Timestamp = time.Unix(0, at)
		if until.Valid {
			e.Until = time.Unix(0, until.Int64)
		}

		e.Type = cache.EventType(typ.String)
		e.Action = action.String
		e.ResourceID = resourceID.String
		e.Name = name.String

		// One odd row must not fail the restore, which would cost the whole history.
		if err := readDetail(detail, &e); err != nil && !unreadable {
			unreadable = true
			slog.WarnContext(ctx, "a history entry's detail is unreadable; restoring without it",
				"id", e.ID, "error", err)
		}

		e.Service = service.String
		e.Stack = stack.String
		e.ServiceID = serviceID.String
		e.Slot = int(slot.Int64)
		e.NodeID = nodeID.String
		e.ServiceName = serviceName.String
		e.Recovered = recovered.Bool

		if recoveredFrom.Valid {
			e.RecoveredFrom = time.Unix(0, recoveredFrom.Int64)
		}

		if subject.Valid {
			e.Actor = &cache.Actor{
				Subject:   subject.String,
				Name:      actorName.String,
				Provider:  provider.String,
				Client:    client.String,
				Transport: cache.Transport(transport.String),
			}
		}

		entries = append(entries, e)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	slices.Reverse(entries)

	err = s.db.QueryRowContext(ctx, `SELECT max(
			(SELECT coalesce(max(id), 0) FROM timeline),
			(SELECT coalesce(max(version), 0) FROM annotations),
			(SELECT last FROM sequence)
		)`).Scan(&last)
	if err != nil {
		return nil, 0, err
	}

	return entries, last, nil
}

func (s *SQLite) LastSeen(ctx context.Context) (at time.Time, ok bool, err error) {
	var seenAt int64

	err = s.db.QueryRowContext(
		ctx,
		`SELECT seen_at FROM coverage ORDER BY seen_at > started_at DESC, id DESC LIMIT 1`,
	).Scan(&seenAt)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, err
	default:
		return time.Unix(0, seenAt), true, nil
	}
}

func (s *SQLite) OpenCoverage(ctx context.Context, at time.Time) error {
	err := s.db.QueryRowContext(
		ctx,
		`INSERT INTO coverage (id, started_at, seen_at)
			SELECT coalesce(max(id), 0) + 1, ?, ? FROM coverage
			RETURNING id`,
		at.UnixNano(),
		at.UnixNano(),
	).Scan(&s.coverage)
	if err != nil {
		s.coverage = 0
	}

	return err
}

func (s *SQLite) Commit(ctx context.Context, batch Batch) error {
	stored := s.stored

	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		inserted, err := insert(ctx, tx, batch.Entries)
		if err != nil {
			return err
		}

		stored += inserted

		if batch.Last > 0 {
			if _, err := tx.ExecContext(
				ctx,
				`UPDATE sequence SET last = max(last, ?)`,
				batch.Last,
			); err != nil {
				return err
			}
		}

		if s.coverage != 0 && !batch.SeenAt.IsZero() {
			if _, err := tx.ExecContext(
				ctx,
				// Past started_at even if the clock stepped back: that is
				// what tells LastSeen this stretch committed its gap.
				`UPDATE coverage SET seen_at = max(?, started_at + 1) WHERE id = ?`,
				batch.SeenAt.UnixNano(),
				s.coverage,
			); err != nil {
				return err
			}
		}

		if batch.Keep <= 0 {
			return nil
		}

		if excess := stored - int64(batch.Keep); excess > 0 {
			result, err := tx.ExecContext(
				ctx,
				`DELETE FROM timeline WHERE id IN (
					SELECT id FROM timeline WHERE `+ringKinds+` ORDER BY id LIMIT ?
				)`,
				excess,
			)
			if err != nil {
				return err
			}

			deleted, err := result.RowsAffected()
			if err != nil {
				return err
			}

			stored -= deleted
		}

		// The rows LastSeen may pick stay: the newest, and the newest heartbeated.
		_, err = tx.ExecContext(ctx, `DELETE FROM coverage
			WHERE seen_at < (SELECT min(at) FROM timeline WHERE `+ringKinds+`)
				AND id < (SELECT max(id) FROM coverage)
				AND id IS NOT (SELECT max(id) FROM coverage WHERE seen_at > started_at)`)

		return err
	})
	if err == nil {
		s.stored = stored
	}

	return err
}

// insert returns how many rows of the kinds the ring holds it added.
func insert(ctx context.Context, tx *sql.Tx, entries []cache.HistoryEntry) (int64, error) {
	if len(entries) == 0 {
		return 0, nil
	}

	stmt, err := tx.PrepareContext(ctx, `INSERT INTO timeline (
			id, kind, at, until, type, action, resource_id, name, detail,
			service, stack, service_id, slot, node_id, service_name, recovered, recovered_from,
			actor_subject, actor_name, actor_provider, actor_client, actor_transport
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close() //nolint:errcheck // closed with the transaction regardless

	var inserted int64
	for _, e := range entries {
		var subject, name, provider, client, transport sql.NullString
		if e.Actor != nil {
			subject = sql.NullString{String: e.Actor.Subject, Valid: true}
			name = sql.NullString{String: e.Actor.Name, Valid: true}
			provider = sql.NullString{String: e.Actor.Provider, Valid: true}
			client = sql.NullString{String: e.Actor.Client, Valid: true}
			transport = sql.NullString{String: string(e.Actor.Transport), Valid: true}
		}

		var until, recoveredFrom sql.NullInt64
		if !e.Until.IsZero() {
			until = sql.NullInt64{Int64: e.Until.UnixNano(), Valid: true}
		}

		if !e.RecoveredFrom.IsZero() {
			recoveredFrom = sql.NullInt64{Int64: e.RecoveredFrom.UnixNano(), Valid: true}
		}

		detail, err := writeDetail(e)
		if err != nil {
			return 0, err
		}

		result, err := stmt.ExecContext(
			ctx,
			e.ID, e.Kind, e.Timestamp.UnixNano(), until,
			string(e.Type), e.Action, e.ResourceID, e.Name, detail,
			e.Service, e.Stack, e.ServiceID, e.Slot, e.NodeID, e.ServiceName,
			e.Recovered, recoveredFrom,
			subject, name, provider, client, transport,
		)
		if err != nil {
			return 0, err
		}

		if e.Kind != cache.KindChange && e.Kind != cache.KindGap {
			continue
		}

		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}

		inserted += n
	}

	return inserted, nil
}

// entryDetail is what an entry keeps that SQL never keys on, as the detail
// column's JSON. A key is added, never renamed: an older binary ignores it.
type entryDetail struct {
	Transitions []cache.Transition `json:"transitions,omitempty"`
	Error       string             `json:"error,omitempty"`
}

// writeDetail is e's detail column: NULL when it has none, so a row written
// before a field existed and a row without it read the same.
func writeDetail(e cache.HistoryEntry) (sql.NullString, error) {
	if len(e.Transitions) == 0 && e.Error == "" {
		return sql.NullString{}, nil
	}

	body, err := json.Marshal(entryDetail{Transitions: e.Transitions, Error: e.Error})
	if err != nil {
		return sql.NullString{}, err
	}

	return sql.NullString{String: string(body), Valid: true}, nil
}

// readDetail fills e from its detail column, leaving it untouched on an error.
func readDetail(column sql.NullString, e *cache.HistoryEntry) error {
	if !column.Valid || column.String == "" {
		return nil
	}

	var detail entryDetail
	if err := json.Unmarshal([]byte(column.String), &detail); err != nil {
		return err
	}

	e.Transitions, e.Error = detail.Transitions, detail.Error

	return nil
}

const ownerOnlyVFS = "cetacean-owner-only"

func init() {
	vfs.Register(ownerOnlyVFS, ownerOnly{vfs.Find("os").(vfs.VFSFilename)})
}

// ownerOnly creates the database and its WAL 0600 before SQLite opens them,
// which would otherwise create them readable by everyone.
type ownerOnly struct{ vfs.VFSFilename }

func (o ownerOnly) OpenFilename(
	name *vfs.Filename,
	flags vfs.OpenFlag,
) (vfs.File, vfs.OpenFlag, error) {
	if name != nil && flags&vfs.OPEN_CREATE != 0 && flags&vfs.OPEN_EXCLUSIVE == 0 {
		f, err := os.OpenFile(name.String(), os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return nil, flags, err
		}

		_ = f.Close()
	}

	return o.VFSFilename.OpenFilename(name, flags)
}

func (s *SQLite) Close() error {
	return s.db.Close()
}

// beginner is a *sql.DB, or a *sql.Conn already taken from one.
type beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

func inTx(ctx context.Context, db beginner, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit

	if err := fn(tx); err != nil {
		return err
	}

	return tx.Commit()
}
