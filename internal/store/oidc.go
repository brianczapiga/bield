package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LoadOIDC returns the encrypted session, or nil when missing or expired.
func (s *Store) LoadOIDC(ctx context.Context, key string) ([]byte, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT ciphertext FROM oidc_sessions WHERE digest = ? AND expires_at > ?", key, time.Now().UnixMilli()).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return data, err
}

// SaveOIDC stores a session or rotates its encrypted credentials.
func (s *Store) SaveOIDC(ctx context.Context, key string, data []byte, expiry time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO oidc_sessions(digest,ciphertext,expires_at) VALUES(?,?,?)
 ON CONFLICT(digest) DO UPDATE SET ciphertext=excluded.ciphertext, expires_at=min(oidc_sessions.expires_at,excluded.expires_at)`, key, data, expiry.UnixMilli())
	return err
}

// DeleteOIDC invalidates a session at sign-out.
func (s *Store) DeleteOIDC(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM oidc_sessions WHERE digest = ?", key)
	return err
}
