package match

import (
	"context"
	"os"
	"testing"
	"time"

	"durak-online/internal/domain"
	"durak-online/internal/repository/postgres"
	"github.com/google/uuid"
)

func setupTestDB(t *testing.T) *postgres.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set, skipping integration test")
	}
	pg, err := postgres.NewDB(dsn)
	if err != nil {
		t.Fatalf("failed to connect to test database: %v", err)
	}
	t.Cleanup(func() { pg.SQL.Close() })
	return pg
}

func createTestUser(t *testing.T, pg *postgres.DB, rating int) string {
	t.Helper()
	id := uuid.NewString()
	_, err := pg.SQL.ExecContext(context.Background(), `
		INSERT INTO users (id, email, username, password_hash, credits, rating)
		VALUES ($1, $2, $3, 'hash', 5000, $4)
	`, id, id+"@test.local", "u_"+id[:8], rating)
	if err != nil {
		t.Fatalf("failed to create test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pg.SQL.ExecContext(context.Background(),
			`DELETE FROM match_players WHERE user_id = $1`, id)
		_, _ = pg.SQL.ExecContext(context.Background(),
			`DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func TestCreateMatchIntegration(t *testing.T) {
	pg := setupTestDB(t)
	repo := NewRepository(pg.SQL)
	ctx := context.Background()

	userA := createTestUser(t, pg, 1000)
	userB := createTestUser(t, pg, 1190)

	matchID := uuid.NewString()
	now := time.Now()
	m := &domain.Match{
		ID:         matchID,
		Status:     domain.MatchStatusWaitingStart,
		MaxPlayers: 4,
		Bank:       200,
		CreatedAt:  now,
	}
	players := []*domain.MatchPlayer{
		{MatchID: matchID, UserID: userA, Slot: 0, RatingBefore: 1000, JoinedAt: now},
		{MatchID: matchID, UserID: userB, Slot: 1, RatingBefore: 1190, JoinedAt: now},
	}

	if err := repo.CreateMatch(ctx, m, players); err != nil {
		t.Fatalf("CreateMatch failed: %v", err)
	}

	var status string
	var bank int64
	var maxPlayers int
	err := pg.SQL.QueryRowContext(ctx,
		`SELECT status, bank, max_players FROM matches WHERE id = $1`, matchID,
	).Scan(&status, &bank, &maxPlayers)
	if err != nil {
		t.Fatalf("failed to read match: %v", err)
	}
	if status != domain.MatchStatusWaitingStart || bank != 200 || maxPlayers != 4 {
		t.Errorf("unexpected match row: status=%s bank=%d max_players=%d", status, bank, maxPlayers)
	}

	var playerCount int
	err = pg.SQL.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM match_players WHERE match_id = $1`, matchID,
	).Scan(&playerCount)
	if err != nil || playerCount != 2 {
		t.Errorf("expected 2 match_players rows, got %d (err: %v)", playerCount, err)
	}

	inMatch, err := repo.HasUnfinishedMatch(ctx, userA)
	if err != nil || !inMatch {
		t.Errorf("HasUnfinishedMatch(%s) = %v, %v; want true", userA, inMatch, err)
	}

	err = repo.CreateMatch(ctx, &domain.Match{
		ID: uuid.NewString(), Status: domain.MatchStatusWaitingStart,
		MaxPlayers: 2, Bank: 200, CreatedAt: now,
	}, []*domain.MatchPlayer{
		{UserID: userA, Slot: 0, RatingBefore: 1000, JoinedAt: now},
	})
	if err != domain.ErrInMatch {
		t.Errorf("expected ErrInMatch for user already in waiting_start match, got %v", err)
	}

	cancelled, err := repo.CancelWaitingMatches(ctx)
	if err != nil {
		t.Fatalf("CancelWaitingMatches failed: %v", err)
	}
	if cancelled < 1 {
		t.Errorf("expected at least 1 cancelled match, got %d", cancelled)
	}

	inMatch, err = repo.HasUnfinishedMatch(ctx, userA)
	if err != nil || inMatch {
		t.Errorf("HasUnfinishedMatch after cancel = %v, %v; want false", inMatch, err)
	}

	_, _ = pg.SQL.ExecContext(ctx, `DELETE FROM matches WHERE id = $1`, matchID)
}
