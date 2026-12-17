package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// This table adds independent data without changing how older builds read runs,
// events, or feedback in the same database.
const mcpTokenSchema = `
CREATE TABLE IF NOT EXISTS mcp_tokens (
    username  TEXT PRIMARY KEY NOT NULL,
    digest    BLOB NOT NULL UNIQUE,
    issued_at INTEGER NOT NULL
);
`

const mcpTokenPrefix = "bap_mcp_"

var ErrMCPTokenExists = errors.New("account already has an MCP token")

func (s *Store) MCPTokenIssuedAt(ctx context.Context, user string) (time.Time, error) {
	var issued int64
	err := s.read.QueryRowContext(ctx, "SELECT issued_at FROM mcp_tokens WHERE username = ?", user).Scan(&issued)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return fromMillis(issued), err
}

// CreateMCPToken returns the secret once and stores only its SHA-256 digest.
func (s *Store) CreateMCPToken(ctx context.Context, user string) (string, time.Time, error) {
	if user == "" {
		return "", time.Time{}, errors.New("an MCP token requires a username")
	}
	var secret [32]byte
	rand.Read(secret[:])
	token := mcpTokenPrefix + base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(token))
	issued := time.Now().UTC().Truncate(time.Millisecond)
	err := s.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			INSERT INTO mcp_tokens (username, digest, issued_at) VALUES (?, ?, ?)
			ON CONFLICT (username) DO NOTHING`, user, digest[:], unixMillis(issued))
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err == nil && rows == 0 {
			return ErrMCPTokenExists
		}
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return token, issued, nil
}

func (s *Store) RevokeMCPToken(ctx context.Context, user string) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM mcp_tokens WHERE username = ?", user)
		return err
	})
}

// LookupMCPToken returns the account and a non-secret identifier for binding
// an MCP session to this particular credential.
func (s *Store) LookupMCPToken(ctx context.Context, token string) (user, credentialID string, err error) {
	raw, ok := strings.CutPrefix(token, mcpTokenPrefix)
	if !ok || len(raw) != base64.RawURLEncoding.EncodedLen(32) {
		return "", "", ErrNotFound
	}
	digest := sha256.Sum256([]byte(token))
	err = s.read.QueryRowContext(ctx, "SELECT username FROM mcp_tokens WHERE digest = ?", digest[:]).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	return user, hex.EncodeToString(digest[:]), nil
}
