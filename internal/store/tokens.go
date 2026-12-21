package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TokenPrefix starts every API token, so Bield can tell one from an agent's
// secret, and so can a secret scanner.
const TokenPrefix = "bield_"

// tokenHintLen is how many of a token's last characters the store keeps.
const tokenHintLen = 4

// tokenTouchEvery is how often a token's last use is written down: each use
// would be a write per request.
const tokenTouchEvery = time.Minute

// Why the store can't find or make an API token.
var (
	// ErrUnknownToken means Bield didn't make the token.
	ErrUnknownToken = errors.New("unknown API token")
	// ErrTokenExpired means the token expired.
	ErrTokenExpired = errors.New("the API token expired")
	// ErrTokenRevoked means an admin revoked the token.
	ErrTokenRevoked = errors.New("the API token was revoked")
	// ErrTokenName means another token has, or had, the name. A revoked
	// token keeps its name, so a name always means one token.
	ErrTokenName = errors.New("another API token has or had this name")
)

// An APIToken is a token that lets a caller use the API with a role, without
// Tailscale saying who they are. The token itself is shown once, when it's
// made, and the store keeps only its hash.
type APIToken struct {
	ID   int64
	Name string
	// Hint is the token's last few characters.
	Hint string
	// Role is the most the token may do.
	Role Role
	// CreatedBy is the login of the admin who made it.
	CreatedBy string
	// OIDCSession is set only for older session-bound tokens.
	OIDCSession string
	// FixedRole marks tokens granted independently of their creator's session.
	FixedRole bool
	MakerName string
	CreatedAt time.Time
	ExpiresAt time.Time
	// LastUsedAt is when the token was last used, to the minute, or zero.
	LastUsedAt time.Time
	// LastUsedNode is the node ID of the machine it was last used from, if
	// Tailscale knew it.
	LastUsedNode string
	// RevokedAt is when an admin revoked it, or zero, and RevokedBy their
	// login.
	RevokedAt time.Time
	RevokedBy string
}

// Revoked reports whether an admin revoked t.
func (t APIToken) Revoked() bool { return !t.RevokedAt.IsZero() }

// Expired reports whether t has expired at now.
func (t APIToken) Expired(now time.Time) bool { return !now.Before(t.ExpiresAt) }

// NewToken makes an API token called name with role, for the admin with login
// by, that works until expires. It returns the token, which the store doesn't
// keep, and what it does keep. It returns ErrTokenName if another token has
// the name, whatever its case, even one that was revoked.
func (s *Store) NewToken(ctx context.Context, name string, role Role, by string, now, expires time.Time) (string, APIToken, error) {
	return s.newToken(ctx, name, role, by, "", false, now, expires)
}

// NewOIDCToken grants the chosen role until expiry or explicit revocation.
// The issuer and subject identify the creator for audit, not authorization.
func (s *Store) NewOIDCToken(ctx context.Context, name string, role Role, by, makerName string, now, expires time.Time) (string, APIToken, error) {
	if !strings.HasPrefix(by, "oidc:") || by == "oidc:" {
		return "", APIToken{}, errors.New("missing OIDC token creator")
	}
	return s.newToken(ctx, name, role, by, makerName, true, now, expires)
}

func (s *Store) newToken(ctx context.Context, name string, role Role, by, makerName string, fixed bool, now, expires time.Time) (string, APIToken, error) {
	if role != Admin && role != Viewer {
		return "", APIToken{}, fmt.Errorf("unknown role %q", role)
	}
	secret := TokenPrefix + rand.Text()
	t := APIToken{
		Name: name, Hint: secret[len(secret)-tokenHintLen:], Role: role, CreatedBy: by, FixedRole: fixed, MakerName: makerName,
		CreatedAt: time.UnixMilli(now.UnixMilli()), ExpiresAt: time.UnixMilli(expires.UnixMilli()),
	}
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO api_tokens (name, token_hash, hint, role, created_by, created_at, expires_at, fixed_role, maker_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		t.Name, hash(secret), t.Hint, string(t.Role), t.CreatedBy, t.CreatedAt.UnixMilli(), t.ExpiresAt.UnixMilli(), fixed, makerName).Scan(&t.ID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: api_tokens.name") {
			return "", APIToken{}, ErrTokenName
		}
		return "", APIToken{}, fmt.Errorf("make an API token: %w", err)
	}
	return secret, t, nil
}

// tokenColumns are the columns scanToken reads, in order.
//
//nolint:gosec // G101: column names, not a credential.
const tokenColumns = "id, name, hint, role, created_by, created_at, expires_at, last_used_at, last_used_node, revoked_at, revoked_by, oidc_session, fixed_role, maker_name"

type scanner interface{ Scan(dest ...any) error }

func scanToken(row scanner) (APIToken, error) {
	var (
		t                 APIToken
		created, expires  int64
		lastUsed, revoked sql.NullInt64
		lastNode, revoker sql.NullString
	)
	if err := row.Scan(&t.ID, &t.Name, &t.Hint, &t.Role, &t.CreatedBy, &created, &expires, &lastUsed, &lastNode, &revoked, &revoker, &t.OIDCSession, &t.FixedRole, &t.MakerName); err != nil {
		return APIToken{}, err
	}
	t.CreatedAt, t.ExpiresAt = time.UnixMilli(created), time.UnixMilli(expires)
	if lastUsed.Valid {
		t.LastUsedAt = time.UnixMilli(lastUsed.Int64)
	}
	t.LastUsedNode = lastNode.String
	if revoked.Valid {
		t.RevokedAt, t.RevokedBy = time.UnixMilli(revoked.Int64), revoker.String
	}
	return t, nil
}

// Tokens returns every API token, expired and revoked ones too, by name.
func (s *Store) Tokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+tokenColumns+" FROM api_tokens ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list API tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("list API tokens: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list API tokens: %w", err)
	}
	return out, nil
}

// TokenBySecret returns the API token secret is, if it works at now.
// Otherwise it returns ErrUnknownToken, or ErrTokenRevoked or ErrTokenExpired
// with the token.
func (s *Store) TokenBySecret(ctx context.Context, secret string, now time.Time) (APIToken, error) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return APIToken{}, ErrUnknownToken
	}
	return s.tokenWhere(ctx, "token_hash = ?", hash(secret), now)
}

// Token returns the API token with id, if it works at now. It returns the
// same errors as TokenBySecret.
func (s *Store) Token(ctx context.Context, id int64, now time.Time) (APIToken, error) {
	return s.tokenWhere(ctx, "id = ?", id, now)
}

func (s *Store) tokenWhere(ctx context.Context, where string, arg any, now time.Time) (APIToken, error) {
	t, err := scanToken(s.db.QueryRowContext(ctx, "SELECT "+tokenColumns+" FROM api_tokens WHERE "+where, arg))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return APIToken{}, ErrUnknownToken
	case err != nil:
		return APIToken{}, fmt.Errorf("look up an API token: %w", err)
	case t.Revoked():
		return t, ErrTokenRevoked
	case t.Expired(now):
		return t, ErrTokenExpired
	}
	return t, nil
}

// TouchToken notes that the token with id was used at now, from the machine
// with node ID node, if it hasn't been noted in the last minute. A token used
// from two machines at once shows one of them.
func (s *Store) TouchToken(ctx context.Context, id int64, node string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE api_tokens SET last_used_at = ?, last_used_node = ?
		WHERE id = ? AND (last_used_at IS NULL OR last_used_at <= ?)`,
		now.UnixMilli(), nullString(node), id, now.Add(-tokenTouchEvery).UnixMilli())
	if err != nil {
		return fmt.Errorf("note an API token's use: %w", err)
	}
	return nil
}

// RevokeToken revokes the API token with id at now, for the admin with login
// by, and returns it. The token stops working, and keeps its row and its name.
// It returns ErrUnknownToken if there's no such token, and ErrTokenRevoked if
// it was revoked already.
func (s *Store) RevokeToken(ctx context.Context, id int64, by string, now time.Time) (APIToken, error) {
	var t APIToken
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		if t, err = scanToken(tx.QueryRowContext(ctx, "SELECT "+tokenColumns+" FROM api_tokens WHERE id = ?", id)); err != nil {
			return err
		}
		if t.Revoked() {
			return ErrTokenRevoked
		}
		t.RevokedAt, t.RevokedBy = time.UnixMilli(now.UnixMilli()), by
		_, err = tx.ExecContext(ctx, "UPDATE api_tokens SET revoked_at = ?, revoked_by = ? WHERE id = ?",
			t.RevokedAt.UnixMilli(), by, id)
		return err
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return APIToken{}, ErrUnknownToken
	case errors.Is(err, ErrTokenRevoked):
		return t, ErrTokenRevoked
	case err != nil:
		return APIToken{}, fmt.Errorf("revoke an API token: %w", err)
	}
	return t, nil
}
