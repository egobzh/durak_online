package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"durak-online/internal/config"
	"durak-online/internal/domain"
	"github.com/google/uuid"
)

type fakeMatchRepo struct {
	mu        sync.Mutex
	matches   []*domain.Match
	players   map[string][]*domain.MatchPlayer
	inMatch   map[string]bool
	createErr error
}

func newFakeMatchRepo() *fakeMatchRepo {
	return &fakeMatchRepo{
		players: make(map[string][]*domain.MatchPlayer),
		inMatch: make(map[string]bool),
	}
}

func (r *fakeMatchRepo) CreateMatch(ctx context.Context, m *domain.Match, players []*domain.MatchPlayer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.createErr != nil {
		return r.createErr
	}
	for _, p := range players {
		if r.inMatch[p.UserID] {
			return domain.ErrInMatch
		}
	}
	r.matches = append(r.matches, m)
	for _, p := range players {
		r.players[m.ID] = append(r.players[m.ID], p)
		r.inMatch[p.UserID] = true
	}
	return nil
}

func (r *fakeMatchRepo) HasUnfinishedMatch(ctx context.Context, userID string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inMatch[userID], nil
}

func (r *fakeMatchRepo) CancelWaitingMatches(ctx context.Context) (int64, error) {
	return 0, nil
}

func (r *fakeMatchRepo) matchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.matches)
}

type fakeUserRepo struct {
	users map[string]*domain.User
}

func (r *fakeUserRepo) GetByID(ctx context.Context, id string) (*domain.User, error) {
	u, ok := r.users[id]
	if !ok {
		return nil, domain.ErrUserNotFound
	}
	return u, nil
}

func (r *fakeUserRepo) Create(ctx context.Context, user *domain.User) error { return nil }
func (r *fakeUserRepo) GetByEmail(ctx context.Context, email string) (*domain.User, error) {
	return nil, domain.ErrUserNotFound
}
func (r *fakeUserRepo) GetByUsername(ctx context.Context, username string) (*domain.User, error) {
	return nil, domain.ErrUserNotFound
}
func (r *fakeUserRepo) UpdatePassword(ctx context.Context, userID, newHash string) error {
	return nil
}
func (r *fakeUserRepo) IncrementTokenVersion(ctx context.Context, userID string) error {
	return nil
}

type fakeHub struct {
	mu     sync.Mutex
	events map[string][]domain.Event
}

func newFakeHub() *fakeHub {
	return &fakeHub{events: make(map[string][]domain.Event)}
}

func (h *fakeHub) Send(userID string, event domain.Event) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events[userID] = append(h.events[userID], event)
	return nil
}

func (h *fakeHub) Broadcast(userIDs []string, event domain.Event) error {
	for _, userID := range userIDs {
		_ = h.Send(userID, event)
	}
	return nil
}

func (h *fakeHub) eventsOfType(userID, eventType string) []domain.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []domain.Event
	for _, e := range h.events[userID] {
		if e.Type == eventType {
			out = append(out, e)
		}
	}
	return out
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func testMMConfig() config.MMConfig {
	return config.MMConfig{
		BaseWindow: 200,
		Step:       50,
		StepEvery:  60 * time.Second,
		MaxWindow:  700,
		Timeout:    600 * time.Second,
		Tick:       500 * time.Millisecond,
		MinPlayers: 2,
		MaxPlayers: 4,
	}
}

type testEnv struct {
	svc   *MatchmakingService
	repo  *fakeMatchRepo
	hub   *fakeHub
	clock *testClock
}

func newTestEnv(users map[string]*domain.User) *testEnv {
	repo := newFakeMatchRepo()
	hub := newFakeHub()
	clock := &testClock{now: time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)}
	svc := NewMatchmakingService(repo, &fakeUserRepo{users: users}, hub, testMMConfig())
	svc.now = clock.Now
	return &testEnv{svc: svc, repo: repo, hub: hub, clock: clock}
}

func userWithRating(id string, rating int) *domain.User {
	return &domain.User{
		ID:       id,
		Username: "player_" + id,
		Credits:  1_000_000,
		Rating:   rating,
	}
}

func startSearch(t *testing.T, env *testEnv, userID string, bet int64, players int) {
	t.Helper()
	err := env.svc.StartSearch(context.Background(), userID, &domain.SearchStartRequest{
		Bet:     bet,
		Players: players,
	})
	if err != nil {
		t.Fatalf("StartSearch(%s) failed: %v", userID, err)
	}
}

func TestWindowFormula(t *testing.T) {
	svc := NewMatchmakingService(nil, nil, newFakeHub(), testMMConfig())

	cases := []struct {
		waited time.Duration
		want   int
	}{
		{0, 200},
		{59 * time.Second, 200},
		{60 * time.Second, 250},
		{61 * time.Second, 250},
		{119 * time.Second, 250},
		{120 * time.Second, 300},
		{599 * time.Second, 650},
		{600 * time.Second, 700},
		{time.Hour, 700},
	}

	for _, tc := range cases {
		if got := svc.window(tc.waited); got != tc.want {
			t.Errorf("window(%v) = %d, want %d", tc.waited, got, tc.want)
		}
	}
}

func TestTC31_MatchWithinBaseWindow(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1190),
	})

	startSearch(t, env, "a", 100, 2)
	startSearch(t, env, "b", 100, 2)
	env.svc.tick()

	if got := env.repo.matchCount(); got != 1 {
		t.Fatalf("expected 1 match, got %d", got)
	}

	m := env.repo.matches[0]
	if m.Status != domain.MatchStatusWaitingStart {
		t.Errorf("match status = %s, want %s", m.Status, domain.MatchStatusWaitingStart)
	}
	if m.Bank != 200 {
		t.Errorf("match bank = %d, want 200", m.Bank)
	}
	if m.MaxPlayers != 2 {
		t.Errorf("match max_players = %d, want 2", m.MaxPlayers)
	}

	players := env.repo.players[m.ID]
	if len(players) != 2 {
		t.Fatalf("expected 2 match players, got %d", len(players))
	}
	ratings := map[string]int{players[0].UserID: players[0].RatingBefore, players[1].UserID: players[1].RatingBefore}
	if ratings["a"] != 1000 || ratings["b"] != 1190 {
		t.Errorf("unexpected rating snapshots: %v", ratings)
	}

	for _, id := range []string{"a", "b"} {
		if got := len(env.hub.eventsOfType(id, domain.EventMatchFound)); got != 1 {
			t.Errorf("user %s: expected 1 match_found event, got %d", id, got)
		}
	}
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue not empty after match, size = %d", size)
	}
}

func TestTC32_WindowExpansionAfter61Seconds(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1210),
	})

	startSearch(t, env, "a", 100, 2)
	startSearch(t, env, "b", 100, 2)

	env.clock.Advance(30 * time.Second)
	env.svc.tick()
	if got := env.repo.matchCount(); got != 0 {
		t.Fatalf("match created too early (diff 210 > window 200), matches: %d", got)
	}

	env.clock.Advance(31 * time.Second)
	env.svc.tick()
	if got := env.repo.matchCount(); got != 1 {
		t.Fatalf("expected match after window expansion to ±250 on 61s, got %d matches", got)
	}
}

func TestTC33_SearchTimeout(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
	})

	startSearch(t, env, "a", 100, 2)

	env.clock.Advance(599 * time.Second)
	env.svc.tick()
	if got := env.hub.eventsOfType("a", domain.EventSearchTimeout); len(got) != 0 {
		t.Fatalf("search_timeout sent too early")
	}

	env.clock.Advance(1 * time.Second)
	env.svc.tick()

	if got := len(env.hub.eventsOfType("a", domain.EventSearchTimeout)); got != 1 {
		t.Fatalf("expected 1 search_timeout event on 600s, got %d", got)
	}
	if got := env.repo.matchCount(); got != 0 {
		t.Errorf("no match should be created, got %d", got)
	}
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue should be empty after timeout, size = %d", size)
	}
}

func TestAlreadySearchingRejected(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
	})

	startSearch(t, env, "a", 100, 2)
	err := env.svc.StartSearch(context.Background(), "a", &domain.SearchStartRequest{Bet: 100, Players: 2})
	if err != domain.ErrAlreadySearching {
		t.Fatalf("expected ErrAlreadySearching, got %v", err)
	}
	if size := env.svc.sizeLocked(); size != 1 {
		t.Errorf("queue must contain exactly 1 seeker, got %d", size)
	}
	events := env.hub.eventsOfType("a", domain.EventSearchRejected)
	if len(events) != 1 {
		t.Fatalf("expected 1 search_rejected event, got %d", len(events))
	}
	if data, ok := events[0].Data.(domain.SearchRejectedData); !ok || data.Reason != domain.RejectAlreadySearching {
		t.Errorf("unexpected rejection payload: %+v", events[0].Data)
	}
}

func TestInMatchRejected(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
	})
	env.repo.inMatch["a"] = true

	err := env.svc.StartSearch(context.Background(), "a", &domain.SearchStartRequest{Bet: 100, Players: 2})
	if err != domain.ErrInMatch {
		t.Fatalf("expected ErrInMatch, got %v", err)
	}
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue must be empty, got %d", size)
	}
}

func TestInvalidBetRejected(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": {ID: "a", Username: "player_a", Credits: 50, Rating: 1000},
	})

	for _, bet := range []int64{0, -10, 51} {
		err := env.svc.StartSearch(context.Background(), "a", &domain.SearchStartRequest{Bet: bet, Players: 2})
		if err != domain.ErrInvalidBet {
			t.Errorf("bet %d: expected ErrInvalidBet, got %v", bet, err)
		}
	}
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue must be empty, got %d", size)
	}
}

func TestInvalidPlayersRejected(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
	})

	for _, players := range []int{1, 5, -2} {
		err := env.svc.StartSearch(context.Background(), "a", &domain.SearchStartRequest{Bet: 100, Players: players})
		if err != domain.ErrInvalidPlayers {
			t.Errorf("players %d: expected ErrInvalidPlayers, got %v", players, err)
		}
	}
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue must be empty, got %d", size)
	}
	events := env.hub.eventsOfType("a", domain.EventSearchRejected)
	if len(events) != 3 {
		t.Fatalf("expected 3 search_rejected events, got %d", len(events))
	}
	if data, ok := events[0].Data.(domain.SearchRejectedData); !ok || data.Reason != domain.RejectInvalidPlayers {
		t.Errorf("unexpected rejection payload: %+v", events[0].Data)
	}
}

func TestZeroPlayersDefaultsToMax(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1000),
		"c": userWithRating("c", 1000),
		"d": userWithRating("d", 1000),
	})

	startSearch(t, env, "a", 100, 0)
	startSearch(t, env, "b", 100, 0)
	startSearch(t, env, "c", 100, 0)
	startSearch(t, env, "d", 100, 0)
	env.svc.tick()

	if got := env.repo.matchCount(); got != 1 {
		t.Fatalf("expected 1 match of 4 (default), got %d", got)
	}
	if mp := env.repo.matches[0].MaxPlayers; mp != 4 {
		t.Errorf("max_players = %d, want 4 (default)", mp)
	}
}

func TestDifferentBetsNeverMatch(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1000),
	})

	startSearch(t, env, "a", 100, 2)
	startSearch(t, env, "b", 1000, 2)

	env.clock.Advance(599 * time.Second)
	env.svc.tick()
	if got := env.repo.matchCount(); got != 0 {
		t.Fatalf("players with different bets must never match, got %d matches", got)
	}
}

func TestDifferentPlayerCountsNeverMatch(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1000),
	})

	startSearch(t, env, "a", 100, 2)
	startSearch(t, env, "b", 100, 4)

	env.clock.Advance(599 * time.Second)
	env.svc.tick()
	if got := env.repo.matchCount(); got != 0 {
		t.Fatalf("players requesting different counts must never match, got %d matches", got)
	}
}

func TestFourPlayersMatch(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1010),
		"c": userWithRating("c", 1020),
		"d": userWithRating("d", 1030),
	})

	startSearch(t, env, "a", 100, 4)
	startSearch(t, env, "b", 100, 4)
	startSearch(t, env, "c", 100, 4)
	env.svc.tick()
	if got := env.repo.matchCount(); got != 0 {
		t.Fatalf("group of 3 must wait for the 4th, got %d matches", got)
	}

	startSearch(t, env, "d", 100, 4)
	env.svc.tick()
	if got := env.repo.matchCount(); got != 1 {
		t.Fatalf("expected 1 match of 4, got %d", got)
	}
	if players := env.repo.players[env.repo.matches[0].ID]; len(players) != 4 {
		t.Errorf("expected 4 players in match, got %d", len(players))
	}
	if bank := env.repo.matches[0].Bank; bank != 400 {
		t.Errorf("bank = %d, want 400", bank)
	}
}

func TestTwoPairsFormTwoMatches(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
		"b": userWithRating("b", 1010),
		"c": userWithRating("c", 1020),
		"d": userWithRating("d", 1030),
	})

	for _, id := range []string{"a", "b", "c", "d"} {
		startSearch(t, env, id, 100, 2)
	}
	env.svc.tick()

	if got := env.repo.matchCount(); got != 2 {
		t.Fatalf("expected 2 duel matches, got %d", got)
	}
}

func TestCancelSearch(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
	})

	startSearch(t, env, "a", 100, 2)
	if err := env.svc.CancelSearch(context.Background(), "a"); err != nil {
		t.Fatalf("CancelSearch failed: %v", err)
	}
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue must be empty after cancel, got %d", size)
	}
	if got := len(env.hub.eventsOfType("a", domain.EventSearchCancelled)); got != 1 {
		t.Errorf("expected 1 search_cancelled event, got %d", got)
	}
	if err := env.svc.CancelSearch(context.Background(), "a"); err != domain.ErrNotSearching {
		t.Errorf("expected ErrNotSearching on second cancel, got %v", err)
	}
}

func TestDisconnectRemovesFromQueue(t *testing.T) {
	env := newTestEnv(map[string]*domain.User{
		"a": userWithRating("a", 1000),
	})

	startSearch(t, env, "a", 100, 2)
	env.svc.HandleDisconnect("a")
	if size := env.svc.sizeLocked(); size != 0 {
		t.Errorf("queue must be empty after disconnect, got %d", size)
	}
}

func BenchmarkTick1000Seekers(b *testing.B) {
	users := make(map[string]*domain.User, 1000)
	for i := 0; i < 1000; i++ {
		id := uuid.NewString()
		// рейтинги разнесены на 1000 очков: шире потолка окна ±700, матчи не создаются,
		// бенчмарк измеряет чистую стоимость тика на 1000 искателях в одном бакете
		users[id] = userWithRating(id, 800+i*1000)
	}
	env := newTestEnv(users)

	for id := range users {
		if err := env.svc.StartSearch(context.Background(), id, &domain.SearchStartRequest{
			Bet:     100,
			Players: 2,
		}); err != nil {
			b.Fatalf("StartSearch failed: %v", err)
		}
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		env.svc.tick()
	}
}
