package persistence

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// keptEventFailures is how many failures of each plugin stay recorded.
const keptEventFailures = 100

// maxPluginEventPage is the cap plugin_event_page puts on a page.
const maxPluginEventPage = 1000

// PluginEventStore keeps the progress of each plugin through the change feed,
// which the application role reads through plugin_event_bounds and
// plugin_event_page only.
type PluginEventStore struct{ pool *pgxpool.Pool }

func NewPluginEventStore(pool *pgxpool.Pool) *PluginEventStore { return &PluginEventStore{pool: pool} }

// PluginEvent is one fact of the feed, as a plugin receives it.
type PluginEvent struct {
	ID           string
	Sequence     int64
	Type         string
	TenantID     string
	ResourceType string
	ResourceKey  json.RawMessage
	ETag         string
	OccurredAt   time.Time
}

// PluginEventCursor is the last sequence settled for a plugin and the failed
// attempts of the event after it.
type PluginEventCursor struct {
	Sequence      int64
	Attempts      int
	NextAttemptAt time.Time
}

// PluginEventPage is a page of the feed read through Through; Expired
// reports a position below the retention floor, then Through.
type PluginEventPage struct {
	Events  []PluginEvent
	Through int64
	Expired bool
}

// PluginEventFailure is an event, or expired history, a plugin never got.
type PluginEventFailure struct {
	Sequence  int64
	EventID   string
	EventType string
	Attempts  int
	Reason    string
	FailedAt  time.Time
}

// PluginEventStatus is where a plugin stands in the feed, for the operator.
type PluginEventStatus struct {
	Plugin        string
	Sequence      int64
	Horizon       int64
	Attempts      int
	NextAttemptAt time.Time
	UpdatedAt     time.Time
	// Failures are the latest ones, most recent first.
	Failures []PluginEventFailure
}

// PluginEventLease holds the session lock of one plugin on a connection of
// its own, outside the pool, and writes the cursor on that connection: once
// the connection, and with it the lock, is lost, every write fails.
type PluginEventLease struct {
	conn   *pgx.Conn
	plugin string
}

// Acquire waits for the session lock of plugin, as long as ctx lasts, and
// creates its cursor at the current horizon the first time. A waiting
// process holds one connection outside the pool.
func (s *PluginEventStore) Acquire(ctx context.Context, plugin string) (*PluginEventLease, error) {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return nil, fmt.Errorf("connect plugin event lease: %w", err)
	}
	lease := &PluginEventLease{conn: conn, plugin: plugin}
	// A 64-bit key of its own prefix; the two-key lifecycle locks never meet
	// it.
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('plugin-events:' || $1, 0))`, plugin); err != nil {
		lease.Release()
		return nil, fmt.Errorf("acquire plugin event lease: %w", err)
	}
	if err := lease.refreshHorizon(ctx); err != nil {
		lease.Release()
		return nil, err
	}
	if _, err := conn.Exec(ctx, `INSERT INTO plugin_event_cursors (plugin_name, sequence)
 SELECT $1, b.horizon FROM plugin_event_bounds() b ON CONFLICT (plugin_name) DO NOTHING`, plugin); err != nil {
		lease.Release()
		return nil, fmt.Errorf("create plugin event cursor: %w", err)
	}
	return lease, nil
}

// refreshHorizon moves the horizon in a short read-committed transaction of
// its own, as refresh_change_horizon requires.
func (l *PluginEventLease) refreshHorizon(ctx context.Context) error {
	tx, err := l.conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin change horizon: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT refresh_change_horizon()`); err != nil {
		return fmt.Errorf("refresh change horizon: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit change horizon: %w", err)
	}
	return nil
}

func (l *PluginEventLease) Cursor(ctx context.Context) (PluginEventCursor, error) {
	var cursor PluginEventCursor
	var next *time.Time
	if err := l.conn.QueryRow(ctx, `SELECT sequence, attempts, next_attempt_at FROM plugin_event_cursors WHERE plugin_name = $1`, l.plugin).Scan(&cursor.Sequence, &cursor.Attempts, &next); err != nil {
		return PluginEventCursor{}, fmt.Errorf("read plugin event cursor: %w", err)
	}
	if next != nil {
		cursor.NextAttemptAt = *next
	}
	return cursor, nil
}

// Read returns at most limit events of types after the sequence after, up to
// the horizon it refreshes first, reading the bounds and the rows in one
// snapshot.
func (l *PluginEventLease) Read(ctx context.Context, after int64, types []string, limit int) (PluginEventPage, error) {
	// plugin_event_page returns at most maxPluginEventPage rows: a page is
	// full at the limit it applies.
	limit = min(max(limit, 1), maxPluginEventPage)
	if err := l.refreshHorizon(ctx); err != nil {
		return PluginEventPage{}, err
	}
	tx, err := l.conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return PluginEventPage{}, fmt.Errorf("begin plugin event page: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var horizon, floor int64
	if err := tx.QueryRow(ctx, `SELECT horizon, retention_floor FROM plugin_event_bounds()`).Scan(&horizon, &floor); err != nil {
		return PluginEventPage{}, fmt.Errorf("read change bounds: %w", err)
	}
	if after < floor {
		return PluginEventPage{Through: floor, Expired: true}, nil
	}
	// A cursor past the horizon, such as after a restore, waits for the feed.
	page := PluginEventPage{Through: max(after, horizon)}
	if after >= horizon {
		return page, nil
	}
	rows, err := tx.Query(ctx, `SELECT sequence, id, tenant_id, event_type, resource_type, resource_key, etag, occurred_at
 FROM plugin_event_page($1, $2, $3)`, after, types, limit)
	if err != nil {
		return PluginEventPage{}, fmt.Errorf("query plugin event page: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var event PluginEvent
		var key []byte
		if err := rows.Scan(&event.Sequence, &event.ID, &event.TenantID, &event.Type, &event.ResourceType, &key, &event.ETag, &event.OccurredAt); err != nil {
			return PluginEventPage{}, fmt.Errorf("scan plugin event: %w", err)
		}
		event.ResourceKey = key
		page.Events = append(page.Events, event)
	}
	if err := rows.Err(); err != nil {
		return PluginEventPage{}, fmt.Errorf("iterate plugin events: %w", err)
	}
	if len(page.Events) == limit {
		page.Through = page.Events[len(page.Events)-1].Sequence
	}
	return page, nil
}

// Advance moves the cursor forward to sequence and clears its attempts.
func (l *PluginEventLease) Advance(ctx context.Context, sequence int64) error {
	return l.advance(ctx, l.conn, sequence)
}

func (l *PluginEventLease) advance(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sequence int64) error {
	tag, err := db.Exec(ctx, `UPDATE plugin_event_cursors SET sequence = $2, attempts = 0, next_attempt_at = NULL, updated_at = now()
 WHERE plugin_name = $1 AND sequence <= $2`, l.plugin, sequence)
	if err != nil {
		return fmt.Errorf("advance plugin event cursor: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("advance plugin event cursor: the cursor of %s is past %d", l.plugin, sequence)
	}
	return nil
}

// Retry records the failed attempts of the event at sequence and when to try
// it again, moving the cursor just before it, so the attempts belong to that
// event alone.
func (l *PluginEventLease) Retry(ctx context.Context, sequence int64, attempts int, at time.Time) error {
	tag, err := l.conn.Exec(ctx, `UPDATE plugin_event_cursors SET sequence = $2, attempts = $3, next_attempt_at = $4, updated_at = now()
 WHERE plugin_name = $1 AND sequence <= $2`, l.plugin, sequence-1, attempts, at)
	if err != nil {
		return fmt.Errorf("schedule plugin event retry: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("schedule plugin event retry: the cursor of %s is past %d", l.plugin, sequence)
	}
	return nil
}

// Fail records failure and moves the cursor forward to sequence in one
// transaction, keeping the latest failures of the plugin only.
func (l *PluginEventLease) Fail(ctx context.Context, failure PluginEventFailure, sequence int64) error {
	tx, err := l.conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin plugin event failure: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var eventID, eventType *string
	if failure.EventID != "" {
		eventID, eventType = &failure.EventID, &failure.EventType
	}
	if _, err := tx.Exec(ctx, `INSERT INTO plugin_event_failures (plugin_name, sequence, event_id, event_type, attempts, reason) VALUES ($1, $2, $3, $4, $5, $6)`,
		l.plugin, failure.Sequence, eventID, eventType, failure.Attempts, failure.Reason); err != nil {
		return fmt.Errorf("record plugin event failure: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM plugin_event_failures WHERE plugin_name = $1 AND id < (
 SELECT min(id) FROM (SELECT id FROM plugin_event_failures WHERE plugin_name = $1 ORDER BY id DESC LIMIT $2) kept)`, l.plugin, keptEventFailures); err != nil {
		return fmt.Errorf("prune plugin event failures: %w", err)
	}
	if err := l.advance(ctx, tx, sequence); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit plugin event failure: %w", err)
	}
	return nil
}

// Release closes the connection, which releases the lock with the session.
func (l *PluginEventLease) Release() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.conn.Close(ctx)
}

// Status lists every plugin cursor, by plugin name, with the horizon last
// refreshed and the latest failures.
func (s *PluginEventStore) Status(ctx context.Context, failures int) ([]PluginEventStatus, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin plugin event status: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT c.plugin_name, c.sequence, b.horizon, c.attempts, c.next_attempt_at, c.updated_at
 FROM plugin_event_cursors c CROSS JOIN plugin_event_bounds() b ORDER BY c.plugin_name`)
	if err != nil {
		return nil, fmt.Errorf("query plugin event cursors: %w", err)
	}
	statuses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PluginEventStatus, error) {
		var status PluginEventStatus
		var next *time.Time
		err := row.Scan(&status.Plugin, &status.Sequence, &status.Horizon, &status.Attempts, &next, &status.UpdatedAt)
		if next != nil {
			status.NextAttemptAt = *next
		}
		return status, err
	})
	if err != nil {
		return nil, fmt.Errorf("scan plugin event cursors: %w", err)
	}
	for index := range statuses {
		rows, err := tx.Query(ctx, `SELECT sequence, COALESCE(event_id::text, ''), COALESCE(event_type, ''), attempts, reason, failed_at
 FROM plugin_event_failures WHERE plugin_name = $1 ORDER BY id DESC LIMIT $2`, statuses[index].Plugin, failures)
		if err != nil {
			return nil, fmt.Errorf("query plugin event failures: %w", err)
		}
		statuses[index].Failures, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PluginEventFailure, error) {
			var failure PluginEventFailure
			err := row.Scan(&failure.Sequence, &failure.EventID, &failure.EventType, &failure.Attempts, &failure.Reason, &failure.FailedAt)
			return failure, err
		})
		if err != nil {
			return nil, fmt.Errorf("scan plugin event failures: %w", err)
		}
	}
	return statuses, nil
}
