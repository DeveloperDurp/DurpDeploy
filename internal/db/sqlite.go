package db

import "context"

// ReserveSQLiteWriter starts a write transaction without changing any rows.
// SQLite can wait for another writer before the first read, but it cannot
// safely wait when upgrading an existing read snapshot.
func (q *Queries) ReserveSQLiteWriter(ctx context.Context) error {
	_, err := q.db.ExecContext(ctx,
		"UPDATE environments SET description = description WHERE 0")
	return err
}
