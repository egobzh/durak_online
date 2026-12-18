package http_test

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"durak-online/internal/config"
	deliveryHttp "durak-online/internal/delivery/http"
	"durak-online/internal/delivery/ws"
	"durak-online/internal/domain"
	"durak-online/internal/notifier"
	"durak-online/internal/repository/postgres"
	"durak-online/internal/repository/postgres/match"
	"durak-online/internal/repository/postgres/resettoken"
	"durak-online/internal/repository/postgres/user"
	"durak-online/internal/service"
	"durak-online/pkg/hasher"
	"durak-online/pkg/token"

	"github.com/gorilla/websocket"
)

type e2eEnv struct {
	server       *httptest.Server
	authService  *service.AuthService
	matchmaking  *service.MatchmakingService
	pg           *postgres.DB
}

func setupE2E(t *testing.T) *e2eEnv {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set, skipping e2e test")
	}

	pg, err := postgres.NewDB(dsn)
	if err != nil {
		t.Fatalf("failed to connect to test database: %v", err)
	}

	userRepo := user.NewRepository(pg.SQL)
	resetRepo := resettoken.NewRepository(pg.SQL)
	matchRepo := match.NewRepository(pg.SQL)
	authService := service.NewAuthService(
		userRepo, resetRepo, hasher.NewBcryptHasher(10),
		token.NewJWTManager("e2e-secret", time.Hour),
		notifier.NewConsoleResetLinkSender("http://localhost/reset"),
		30*time.Minute,
	)

	hub := ws.NewHub(30*time.Second, 10*time.Second)
	matchmaking := service.NewMatchmakingService(matchRepo, userRepo, hub, config.MMConfig{
		BaseWindow: 200,
		Step:       50,
		StepEvery:  60 * time.Second,
		MaxWindow:  700,
		Timeout:    600 * time.Second,
		Tick:       50 * time.Millisecond,
		MinPlayers: 2,
		MaxPlayers: 4,
	})
	wsHandler := ws.NewHandler(hub, matchmaking, authService, userRepo, 30*time.Second)

	router := deliveryHttp.SetupRouter(
		deliveryHttp.NewAuthHandler(authService),
		authService,
		userRepo,
		wsHandler,
	)

	ctx, cancel := context.WithCancel(context.Background())
	go matchmaking.Run(ctx)

	server := httptest.NewServer(router)

	t.Cleanup(func() {
		server.Close()
		cancel()
		hub.CloseAll()
		pg.SQL.Close()
	})

	return &e2eEnv{server: server, authService: authService, matchmaking: matchmaking, pg: pg}
}

func (e *e2eEnv) registerUser(t *testing.T, name string) (string, string) {
	t.Helper()
	resp, err := e.authService.Register(context.Background(), &domain.RegisterRequest{
		Email:    name + "@e2e.local",
		Username: name,
		Password: "password123",
	})
	if err != nil {
		t.Fatalf("failed to register user %s: %v", name, err)
	}
	t.Cleanup(func() {
		_, _ = e.pg.SQL.ExecContext(context.Background(),
			`DELETE FROM match_players WHERE user_id = $1`, resp.User.ID)
		_, _ = e.pg.SQL.ExecContext(context.Background(),
			`DELETE FROM users WHERE id = $1`, resp.User.ID)
	})
	return resp.User.ID, resp.Token
}

func (e *e2eEnv) dialWS(t *testing.T, jwtToken string) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(e.server.URL, "http") + "/api/v1/ws?token=" + jwtToken
	conn, resp, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("failed to dial ws (status %d): %v", status, err)
	}
	return conn
}

func readEvent(t *testing.T, conn *websocket.Conn, timeout time.Duration) domain.Event {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var event domain.Event
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatalf("failed to read event: %v", err)
	}
	return event
}

func sendCommand(t *testing.T, conn *websocket.Conn, cmd domain.WSCommand) {
	t.Helper()
	if err := conn.WriteJSON(cmd); err != nil {
		t.Fatalf("failed to send command %s: %v", cmd.Type, err)
	}
}

func TestE2E_MatchFoundOverWebSocket(t *testing.T) {
	env := setupE2E(t)
	name := "e2e_" + time.Now().Format("150405.000000")
	userAID, tokenA := env.registerUser(t, name+"_a")
	userBID, tokenB := env.registerUser(t, name+"_b")

	connA := env.dialWS(t, tokenA)
	defer connA.Close()
	connB := env.dialWS(t, tokenB)
	defer connB.Close()

	sendCommand(t, connA, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 100, Players: 2},
	})
	if ev := readEvent(t, connA, 3*time.Second); ev.Type != domain.EventSearchStarted {
		t.Fatalf("user A: expected search_started, got %s", ev.Type)
	}

	// повторная постановка отклоняется
	sendCommand(t, connA, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 100, Players: 2},
	})
	ev := readEvent(t, connA, 3*time.Second)
	if ev.Type != domain.EventSearchRejected {
		t.Fatalf("user A: expected search_rejected, got %s", ev.Type)
	}
	if data, ok := ev.Data.(map[string]any); !ok || data["reason"] != domain.RejectAlreadySearching {
		t.Fatalf("user A: unexpected rejection payload: %v", ev.Data)
	}

	sendCommand(t, connB, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 100, Players: 2},
	})
	if ev := readEvent(t, connB, 3*time.Second); ev.Type != domain.EventSearchStarted {
		t.Fatalf("user B: expected search_started, got %s", ev.Type)
	}

	var matchID string
	for _, pair := range []struct {
		name string
		conn *websocket.Conn
	}{{"A", connA}, {"B", connB}} {
		ev := readEvent(t, pair.conn, 5*time.Second)
		if ev.Type != domain.EventMatchFound {
			t.Fatalf("user %s: expected match_found, got %s", pair.name, ev.Type)
		}
		data, ok := ev.Data.(map[string]any)
		if !ok {
			t.Fatalf("user %s: unexpected match_found payload: %v", pair.name, ev.Data)
		}
		players, ok := data["players"].([]any)
		if !ok || len(players) != 2 {
			t.Fatalf("user %s: expected 2 players in match_found, got %v", pair.name, data["players"])
		}
		if id, _ := data["match_id"].(string); id != "" {
			if matchID != "" && matchID != id {
				t.Fatalf("players got different match ids: %s vs %s", matchID, id)
			}
			matchID = id
		}
	}

	var status string
	var bank int64
	err := env.pg.SQL.QueryRowContext(context.Background(),
		`SELECT status, bank FROM matches WHERE id = $1`, matchID,
	).Scan(&status, &bank)
	if err != nil {
		t.Fatalf("match %s not found in DB: %v", matchID, err)
	}
	if status != domain.MatchStatusWaitingStart || bank != 200 {
		t.Errorf("unexpected match row: status=%s bank=%d", status, bank)
	}

	var dbPlayers int
	if err := env.pg.SQL.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM match_players WHERE match_id = $1`, matchID,
	).Scan(&dbPlayers); err != nil || dbPlayers != 2 {
		t.Errorf("expected 2 match_players rows, got %d (err: %v)", dbPlayers, err)
	}

	t.Cleanup(func() {
		_, _ = env.pg.SQL.ExecContext(context.Background(), `DELETE FROM matches WHERE id = $1`, matchID)
	})

	// игрок в матче не может снова встать в очередь
	sendCommand(t, connA, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 100, Players: 2},
	})
	if ev := readEvent(t, connA, 3*time.Second); ev.Type != domain.EventSearchRejected {
		t.Fatalf("user A in match: expected search_rejected, got %s", ev.Type)
	} else if data, ok := ev.Data.(map[string]any); !ok || data["reason"] != domain.RejectInMatch {
		t.Fatalf("user A in match: unexpected rejection payload: %v", ev.Data)
	}

	_ = userAID
	_ = userBID
}

func TestE2E_CancelAndReconnectKeepsQueue(t *testing.T) {
	env := setupE2E(t)
	name := "e2e_" + time.Now().Format("150405.000000")
	_, token := env.registerUser(t, name+"_c")

	conn := env.dialWS(t, token)
	sendCommand(t, conn, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 500, Players: 2},
	})
	if ev := readEvent(t, conn, 3*time.Second); ev.Type != domain.EventSearchStarted {
		t.Fatalf("expected search_started, got %s", ev.Type)
	}

	// переподключение по тому же токену: игрок остаётся в очереди без дубля (NFR-6)
	conn2 := env.dialWS(t, token)
	defer conn2.Close()

	sendCommand(t, conn2, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 500, Players: 2},
	})
	ev := readEvent(t, conn2, 3*time.Second)
	if ev.Type != domain.EventSearchRejected {
		t.Fatalf("expected search_rejected after reconnect (no duplicate), got %s", ev.Type)
	}

	sendCommand(t, conn2, domain.WSCommand{Type: domain.CommandSearchCancel})
	if ev := readEvent(t, conn2, 3*time.Second); ev.Type != domain.EventSearchCancelled {
		t.Fatalf("expected search_cancelled, got %s", ev.Type)
	}

	// после отмены можно встать в очередь заново
	sendCommand(t, conn2, domain.WSCommand{
		Type: domain.CommandSearchStart,
		Data: domain.SearchStartRequest{Bet: 500, Players: 2},
	})
	if ev := readEvent(t, conn2, 3*time.Second); ev.Type != domain.EventSearchStarted {
		t.Fatalf("expected search_started after cancel, got %s", ev.Type)
	}
	env.matchmaking.HandleDisconnect(getUserIDFromToken(t, env, token))
}

func TestE2E_WSRequiresValidToken(t *testing.T) {
	env := setupE2E(t)

	url := "ws" + strings.TrimPrefix(env.server.URL, "http") + "/api/v1/ws?token=bad-token"
	_, resp, err := websocket.DefaultDialer.Dial(url, nil)
	if err == nil {
		t.Fatal("expected dial to fail with invalid token")
	}
	if resp == nil || resp.StatusCode != 401 {
		t.Fatalf("expected 401, got %v", resp)
	}

	_, resp, err = websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(env.server.URL, "http")+"/api/v1/ws", nil)
	if err == nil {
		t.Fatal("expected dial to fail without token")
	}
	if resp == nil || resp.StatusCode != 401 {
		t.Fatalf("expected 401 without token, got %v", resp)
	}
}

func getUserIDFromToken(t *testing.T, env *e2eEnv, jwtToken string) string {
	t.Helper()
	userID, _, err := env.authService.ValidateToken(jwtToken)
	if err != nil {
		t.Fatalf("failed to validate token: %v", err)
	}
	return userID
}
