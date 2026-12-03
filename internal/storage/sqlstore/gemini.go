package sqlstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

const GeminiInteractionsSchema = `CREATE TABLE IF NOT EXISTS gemini_interactions (
	owner_id BIGINT NOT NULL, interaction_id TEXT NOT NULL, alias TEXT NOT NULL,
	upstream_model TEXT NOT NULL, credential TEXT NOT NULL, usage_claimed BOOLEAN NOT NULL DEFAULT FALSE,
	PRIMARY KEY (owner_id, interaction_id)
)`

func (s *Storage) SaveGeminiInteraction(ctx context.Context, i storage.GeminiInteraction) error {
	r, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO gemini_interactions
		(owner_id, interaction_id, alias, upstream_model, credential) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(owner_id, interaction_id) DO NOTHING`), i.Owner, i.ID, i.Alias, i.Model, i.Credential)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	existing, err := s.GetGeminiInteraction(ctx, i.Owner, i.ID)
	if err == nil && (existing == nil || *existing != i) {
		return errors.New("conflicting Gemini interaction binding")
	}
	return err
}

func (s *Storage) GetGeminiInteraction(ctx context.Context, owner int64, id string) (*storage.GeminiInteraction, error) {
	i := storage.GeminiInteraction{ID: id, Owner: owner}
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT alias, upstream_model, credential FROM gemini_interactions WHERE owner_id = ? AND interaction_id = ?`), owner, id).Scan(&i.Alias, &i.Model, &i.Credential)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &i, err
}

func (s *Storage) DeleteGeminiInteraction(ctx context.Context, owner int64, id string) error {
	_, err := s.db.ExecContext(ctx, s.bind(`DELETE FROM gemini_interactions WHERE owner_id = ? AND interaction_id = ?`), owner, id)
	return err
}

// Only the first request observing terminal usage should bill the interaction.
func (s *Storage) ClaimGeminiUsage(ctx context.Context, owner int64, id string) (bool, error) {
	r, err := s.db.ExecContext(ctx, s.bind(`UPDATE gemini_interactions SET usage_claimed = TRUE
		WHERE owner_id = ? AND interaction_id = ? AND usage_claimed = FALSE`), owner, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}
