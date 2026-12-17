package sqlite

import (
	"context"
	"errors"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

// Trends returns the rows of one round of this node's trends, in slot order.
func (r reader) Trends(ctx context.Context, tier int) ([]store.TrendRow, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT slot, at, data FROM trends WHERE tier = ? ORDER BY slot`, tier)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.TrendRow
	for rows.Next() {
		row := store.TrendRow{Tier: tier}
		var at int64
		if err := rows.Scan(&row.Slot, &at, &row.Data); err != nil {
			return nil, err
		}
		row.At = time.UnixMilli(at).UTC()
		out = append(out, row)
	}
	return out, rows.Err()
}

// PutTrend stores one row of this node's trends, replacing its slot.
func (t *txn) PutTrend(ctx context.Context, row store.TrendRow) error {
	if len(row.Data) == 0 {
		return errors.New("sqlite: a trend row needs data")
	}
	_, err := t.q.ExecContext(ctx, `
		INSERT INTO trends (tier, slot, at, data) VALUES (?, ?, ?, ?)
		ON CONFLICT (tier, slot) DO UPDATE SET at = excluded.at, data = excluded.data`,
		row.Tier, row.Slot, row.At.UnixMilli(), row.Data)
	return err
}
