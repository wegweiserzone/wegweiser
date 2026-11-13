package sqlite

import (
	"context"
	"database/sql"
	"errors"
)

// NodeSetting returns one node-local value, and nil when nothing is stored.
func (r reader) NodeSetting(ctx context.Context, key string) ([]byte, error) {
	var value []byte
	err := r.q.QueryRowContext(ctx, `SELECT value FROM node_settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return value, err
}

// PutNodeSetting stores a node-local value, replacing any previous one.
func (t *txn) PutNodeSetting(ctx context.Context, key string, value []byte) error {
	if key == "" {
		return errors.New("sqlite: a node setting needs a key")
	}
	_, err := t.q.ExecContext(ctx, `
		INSERT INTO node_settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, t.stamp().UnixMilli())
	return err
}
