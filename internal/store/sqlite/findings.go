package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

// Findings returns this node's findings still open or ended at since or
// later, newest first.
func (r reader) Findings(ctx context.Context, since time.Time) ([]store.FindingRow, error) {
	rows, err := r.q.QueryContext(ctx, `
		SELECT id, rule, signal, severity, summary, started, seen, ended, value, peak, usual
		FROM findings WHERE ended IS NULL OR ended >= ?
		ORDER BY started DESC, id DESC`, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.FindingRow
	for rows.Next() {
		var f store.FindingRow
		var started, seen int64
		var ended sql.NullInt64
		var usual sql.NullFloat64
		if err := rows.Scan(&f.ID, &f.Rule, &f.Signal, &f.Severity, &f.Summary,
			&started, &seen, &ended, &f.Value, &f.Peak, &usual); err != nil {
			return nil, err
		}
		f.Started, f.Seen = time.UnixMilli(started).UTC(), time.UnixMilli(seen).UTC()
		if ended.Valid {
			at := time.UnixMilli(ended.Int64).UTC()
			f.Ended = &at
		}
		if usual.Valid {
			f.Usual = &usual.Float64
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// PutFinding stores a new finding and gives it its id, or replaces the one
// of the id it has.
func (t *txn) PutFinding(ctx context.Context, row *store.FindingRow) error {
	var ended sql.NullInt64
	if row.Ended != nil {
		ended = sql.NullInt64{Int64: row.Ended.UnixMilli(), Valid: true}
	}
	var usual sql.NullFloat64
	if row.Usual != nil {
		usual = sql.NullFloat64{Float64: *row.Usual, Valid: true}
	}
	values := []any{row.Rule, row.Signal, row.Severity, row.Summary,
		row.Started.UnixMilli(), row.Seen.UnixMilli(), ended, row.Value, row.Peak, usual}

	if row.ID == 0 {
		res, err := t.q.ExecContext(ctx, `
			INSERT INTO findings (rule, signal, severity, summary, started, seen, ended, value, peak, usual)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, values...)
		if err != nil {
			return err
		}
		row.ID, err = res.LastInsertId()
		return err
	}
	res, err := t.q.ExecContext(ctx, `
		UPDATE findings SET rule = ?, signal = ?, severity = ?, summary = ?, started = ?, seen = ?,
			ended = ?, value = ?, peak = ?, usual = ?
		WHERE id = ?`, append(values, row.ID)...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("sqlite: no finding %d to replace", row.ID)
	}
	return nil
}

// PruneFindings forgets what ended before before, and all but the keep ended
// findings that started last. One still open is never forgotten: the watcher
// writes to it again.
func (t *txn) PruneFindings(ctx context.Context, before time.Time, keep int) error {
	_, err := t.q.ExecContext(ctx, `
		DELETE FROM findings
		WHERE ended IS NOT NULL
		  AND (ended < ?
		   OR id NOT IN (SELECT id FROM findings WHERE ended IS NOT NULL
		                 ORDER BY started DESC, id DESC LIMIT ?))`,
		before.UnixMilli(), keep)
	return err
}
