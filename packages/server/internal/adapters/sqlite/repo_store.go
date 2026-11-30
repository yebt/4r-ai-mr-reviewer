package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/webcloster-dev/ai-reviewer/internal/domain/repo"
)

// RepoStore is the SQLite-backed implementation of repo.Repository.
type RepoStore struct {
	db *sql.DB
}

// NewRepoStore wires a RepoStore over a database.
func NewRepoStore(db *sql.DB) *RepoStore {
	return &RepoStore{db: db}
}

var _ repo.Repository = (*RepoStore)(nil)

const repoCols = `id, name, url, account_id, provider_id, model, created_at, webhook_secret, webhook_enabled, webhook_require_confirmation, default_profile_id, allow_main_release`

// Create inserts a repo row.
func (r *RepoStore) Create(ctx context.Context, x repo.Repo) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO repos(`+repoCols+`) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		x.ID, x.Name, x.URL, x.AccountID, nullString(x.ProviderID), x.Model, formatTime(x.CreatedAt),
		x.WebhookSecret, boolToInt(x.WebhookEnabled), boolToInt(x.WebhookRequireConfirmation),
		nullString(x.DefaultProfileID), boolToInt(x.AllowMainRelease))
	if err != nil {
		return fmt.Errorf("repo store: create: %w", err)
	}
	return nil
}

// Get returns the repo with the given id.
func (r *RepoStore) Get(ctx context.Context, id string) (repo.Repo, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos WHERE id = ?`, id)
	x, err := scanRepo(row)
	if errors.Is(err, sql.ErrNoRows) {
		return repo.Repo{}, repo.ErrNotFound
	}
	if err != nil {
		return repo.Repo{}, fmt.Errorf("repo store: get: %w", err)
	}
	return x, nil
}

// List returns all repos ordered by name.
func (r *RepoStore) List(ctx context.Context) ([]repo.Repo, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+repoCols+` FROM repos ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("repo store: list: %w", err)
	}
	defer rows.Close()

	var out []repo.Repo
	for rows.Next() {
		x, err := scanRepo(rows)
		if err != nil {
			return nil, fmt.Errorf("repo store: scan: %w", err)
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// Update changes the mutable fields (name, account, provider assignment, model,
// and the default humanization profile).
func (r *RepoStore) Update(ctx context.Context, x repo.Repo) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE repos SET name = ?, account_id = ?, provider_id = ?, model = ?, default_profile_id = ? WHERE id = ?`,
		x.Name, x.AccountID, nullString(x.ProviderID), x.Model, nullString(x.DefaultProfileID), x.ID)
	if err != nil {
		return fmt.Errorf("repo store: update: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

// Delete removes the repo with the given id.
func (r *RepoStore) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM repos WHERE id = ?`, id); err != nil {
		return fmt.Errorf("repo store: delete: %w", err)
	}
	return nil
}

// SetWebhook updates only the webhook enable flag, secret and require-confirmation
// gate, leaving every other field untouched. Returns ErrNotFound when the repo
// does not exist.
func (r *RepoStore) SetWebhook(ctx context.Context, id string, enabled bool, secret string, requireConfirmation bool) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE repos SET webhook_enabled = ?, webhook_secret = ?, webhook_require_confirmation = ? WHERE id = ?`,
		boolToInt(enabled), secret, boolToInt(requireConfirmation), id)
	if err != nil {
		return fmt.Errorf("repo store: set webhook: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

// SetAllowMainRelease updates only the allow-main-release flow setting, leaving
// every other field untouched. Returns ErrNotFound when the repo does not exist.
func (r *RepoStore) SetAllowMainRelease(ctx context.Context, id string, allow bool) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE repos SET allow_main_release = ? WHERE id = ?`, boolToInt(allow), id)
	if err != nil {
		return fmt.Errorf("repo store: set allow main release: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return repo.ErrNotFound
	}
	return nil
}

func scanRepo(s scanner) (repo.Repo, error) {
	var (
		x                  repo.Repo
		providerID         sql.NullString
		defaultProfileID   sql.NullString
		createdAt          string
		webhookEnabled     int
		webhookRequireConf int
		allowMainRelease   int
	)
	if err := s.Scan(&x.ID, &x.Name, &x.URL, &x.AccountID, &providerID, &x.Model, &createdAt, &x.WebhookSecret, &webhookEnabled, &webhookRequireConf, &defaultProfileID, &allowMainRelease); err != nil {
		return repo.Repo{}, err
	}
	x.ProviderID = providerID.String
	x.DefaultProfileID = defaultProfileID.String
	x.WebhookEnabled = webhookEnabled != 0
	x.WebhookRequireConfirmation = webhookRequireConf != 0
	x.AllowMainRelease = allowMainRelease != 0
	t, err := parseTime(createdAt)
	if err != nil {
		return repo.Repo{}, err
	}
	x.CreatedAt = t
	return x, nil
}

// nullString maps "" to SQL NULL so an empty provider assignment is stored as
// NULL (enabling ON DELETE SET NULL).
func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
