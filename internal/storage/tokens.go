package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// APIToken is either a project token, which works inside ProjectID, or a
// provisioning token, which has CreateProjects and an empty ProjectID.
type APIToken struct {
	TouchDue       bool       `json:"-"`
	ID             string     `json:"id"`
	ProjectID      string     `json:"project_id"`
	Name           string     `json:"name"`
	Writable       bool       `json:"writable"`
	CreateProjects bool       `json:"create_projects"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
	// ExpiresAt is nil for a token that never expires.
	ExpiresAt *time.Time `json:"expires_at"`
}

// apiTokenColumns matches scanAPIToken.
const apiTokenColumns = `id, COALESCE(project_id::text, ''), name, writable, create_projects, created_at, last_used_at, expires_at`

// scanAPIToken reads apiTokenColumns, followed by any extra columns.
func scanAPIToken(row pgx.Row, extra ...any) (*APIToken, error) {
	var t APIToken
	dest := append([]any{&t.ID, &t.ProjectID, &t.Name, &t.Writable, &t.CreateProjects, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	return &t, nil
}

// CreateAPIToken generates a new token for the given project. The plaintext is
// returned exactly once - only the SHA-256 hash is stored. The token expires after
// expiresInDays, or never when that is 0.
func CreateAPIToken(ctx context.Context, pool *pgxpool.Pool, projectID, name string, writable bool, expiresInDays int) (*APIToken, string, error) {
	plaintext, hash, err := generateAPIToken()
	if err != nil {
		return nil, "", fmt.Errorf("generate token: %w", err)
	}
	t, err := scanAPIToken(pool.QueryRow(ctx, `
		INSERT INTO api_tokens (project_id, name, token_hash, writable, expires_at)
		VALUES ($1, $2, $3, $4, NOW() + NULLIF($5::int, 0) * INTERVAL '1 day')
		RETURNING `+apiTokenColumns, projectID, name, hash, writable, expiresInDays))
	if err != nil {
		return nil, "", fmt.Errorf("insert: %w", err)
	}
	return t, plaintext, nil
}

// CreateProvisioningToken generates a token that belongs to no project and has
// create_projects. Expiry and plaintext work as in CreateAPIToken.
func CreateProvisioningToken(ctx context.Context, pool *pgxpool.Pool, name string, expiresInDays int) (*APIToken, string, error) {
	plaintext, hash, err := generateAPIToken()
	if err != nil {
		return nil, "", fmt.Errorf("generate token: %w", err)
	}
	t, err := scanAPIToken(pool.QueryRow(ctx, `
		INSERT INTO api_tokens (name, token_hash, create_projects, expires_at)
		VALUES ($1, $2, TRUE, NOW() + NULLIF($3::int, 0) * INTERVAL '1 day')
		RETURNING `+apiTokenColumns, name, hash, expiresInDays))
	if err != nil {
		return nil, "", fmt.Errorf("insert: %w", err)
	}
	return t, plaintext, nil
}

func ListAPITokens(ctx context.Context, pool *pgxpool.Pool, projectID string) ([]*APIToken, error) {
	rows, err := pool.Query(ctx, `
		SELECT `+apiTokenColumns+`
		FROM api_tokens WHERE project_id = $1 ORDER BY created_at DESC
	`, projectID)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	var tokens []*APIToken
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// DeleteAPIToken removes a token by ID, scoped to the project for safety.
// Returns true if a row was deleted.
func DeleteAPIToken(ctx context.Context, pool *pgxpool.Pool, id, projectID string) (bool, error) {
	tag, err := pool.Exec(ctx,
		`DELETE FROM api_tokens WHERE id = $1 AND project_id = $2`, id, projectID)
	if err != nil {
		return false, fmt.Errorf("delete: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func ListAllAPITokens(ctx context.Context, pool *pgxpool.Pool) ([]*APIToken, error) {
	rows, err := pool.Query(ctx, `
		SELECT `+apiTokenColumns+`
		FROM api_tokens ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	var tokens []*APIToken
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

// UpdateAPIToken updates the name, project, and writable flag of a project token.
// Returns nil, nil if there is no such project token.
func UpdateAPIToken(ctx context.Context, pool *pgxpool.Pool, id, name, projectID string, writable bool) (*APIToken, error) {
	return updatedAPIToken(pool.QueryRow(ctx, `
		UPDATE api_tokens SET name = $2, project_id = $3, writable = $4
		WHERE id = $1 AND NOT create_projects
		RETURNING `+apiTokenColumns, id, name, projectID, writable))
}

// RenameProvisioningToken changes the name of a provisioning token, the only thing
// about it that can change. Returns nil, nil if there is no such provisioning token.
func RenameProvisioningToken(ctx context.Context, pool *pgxpool.Pool, id, name string) (*APIToken, error) {
	return updatedAPIToken(pool.QueryRow(ctx, `
		UPDATE api_tokens SET name = $2
		WHERE id = $1 AND create_projects
		RETURNING `+apiTokenColumns, id, name))
}

func updatedAPIToken(row pgx.Row) (*APIToken, error) {
	t, err := scanAPIToken(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	return t, nil
}

func DeleteAPITokenByID(ctx context.Context, pool *pgxpool.Pool, id string) (bool, error) {
	tag, err := pool.Exec(ctx, `DELETE FROM api_tokens WHERE id = $1`, id)
	if err != nil {
		return false, fmt.Errorf("delete: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

const apiTokenTouchDueSQL = "(last_used_at IS NULL OR last_used_at < NOW() - INTERVAL '1 minute')"

// GetAPITokenByHash looks up a valid token and computes touch eligibility using
// the database clock. Returns nil, nil if not found or expired.
func GetAPITokenByHash(ctx context.Context, pool *pgxpool.Pool, hash string) (*APIToken, error) {
	var touchDue bool
	t, err := scanAPIToken(pool.QueryRow(ctx, `
		SELECT `+apiTokenColumns+`, `+apiTokenTouchDueSQL+`
		FROM api_tokens WHERE token_hash = $1 AND (expires_at IS NULL OR expires_at > NOW())
	`, hash), &touchDue)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	t.TouchDue = touchDue
	return t, nil
}

// TouchAPIToken records approximate last use, at most once per minute. The
// condition also coalesces concurrent updates from different API instances.
func TouchAPIToken(ctx context.Context, pool *pgxpool.Pool, id string) {
	_, _ = pool.Exec(ctx, `UPDATE api_tokens SET last_used_at = NOW() WHERE id = $1 AND `+apiTokenTouchDueSQL, id)
}

// HashAPIToken returns the SHA-256 hash of a plaintext token value. Used by the
// auth middleware to look up an incoming Bearer token without a round-trip.
func HashAPIToken(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}

func generateAPIToken() (plaintext, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	plaintext = "tindra_" + hex.EncodeToString(b)
	sum := sha256.Sum256([]byte(plaintext))
	hash = hex.EncodeToString(sum[:])
	return
}
