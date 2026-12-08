package match

import (
	"context"
	"database/sql"
	"fmt"

	"durak-online/internal/domain"
)

type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) CreateMatch(ctx context.Context, m *domain.Match, players []*domain.MatchPlayer) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	checkStmt, err := tx.PrepareContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM match_players mp
			JOIN matches m ON m.id = mp.match_id
			WHERE mp.user_id = $1 AND m.status IN ($2, $3)
		)
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare in-match check: %w", err)
	}
	defer checkStmt.Close()

	for _, p := range players {
		var inMatch bool
		if err := checkStmt.QueryRowContext(ctx, p.UserID, domain.MatchStatusWaitingStart, domain.MatchStatusActive).Scan(&inMatch); err != nil {
			return fmt.Errorf("failed to check unfinished match for user %s: %w", p.UserID, err)
		}
		if inMatch {
			return domain.ErrInMatch
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO matches (id, status, max_players, bank, created_at)
		VALUES ($1, $2, $3, $4, $5)
	`, m.ID, m.Status, m.MaxPlayers, m.Bank, m.CreatedAt); err != nil {
		return fmt.Errorf("failed to insert match: %w", err)
	}

	playerStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO match_players (match_id, user_id, slot, rating_before, joined_at)
		VALUES ($1, $2, $3, $4, $5)
	`)
	if err != nil {
		return fmt.Errorf("failed to prepare player insert: %w", err)
	}
	defer playerStmt.Close()

	for _, p := range players {
		if _, err := playerStmt.ExecContext(ctx, m.ID, p.UserID, p.Slot, p.RatingBefore, p.JoinedAt); err != nil {
			return fmt.Errorf("failed to insert match player %s: %w", p.UserID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit match creation: %w", err)
	}
	return nil
}

func (r *Repository) HasUnfinishedMatch(ctx context.Context, userID string) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM match_players mp
			JOIN matches m ON m.id = mp.match_id
			WHERE mp.user_id = $1 AND m.status IN ($2, $3)
		)
	`, userID, domain.MatchStatusWaitingStart, domain.MatchStatusActive).Scan(&exists)
	return exists, err
}

func (r *Repository) CancelWaitingMatches(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE matches SET status = $1, finished_at = NOW()
		WHERE status = $2
	`, domain.MatchStatusCancelled, domain.MatchStatusWaitingStart)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
