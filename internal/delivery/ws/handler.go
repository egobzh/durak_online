package ws

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"durak-online/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

type Handler struct {
	hub         *Hub
	matchmaking domain.MatchmakingService
	authService domain.AuthService
	userRepo    domain.UserRepository
	upgrader    websocket.Upgrader
	pongWait    time.Duration
}

func NewHandler(
	hub *Hub,
	matchmaking domain.MatchmakingService,
	authService domain.AuthService,
	userRepo domain.UserRepository,
	pingInterval time.Duration,
) *Handler {
	return &Handler{
		hub:         hub,
		matchmaking: matchmaking,
		authService: authService,
		userRepo:    userRepo,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			CheckOrigin:     func(r *http.Request) bool { return true },
		},
		pongWait: 2 * pingInterval,
	}
}

func (h *Handler) HandleWS(c *gin.Context) {
	tokenString := c.Query("token")
	if tokenString == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "token query parameter is required"})
		return
	}

	userID, tokenVersion, err := h.authService.ValidateToken(tokenString)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
		return
	}

	user, err := h.userRepo.GetByID(c.Request.Context(), userID)
	if err != nil || user.TokenVersion != tokenVersion {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "session invalidated or user not found"})
		return
	}

	conn, err := h.upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		log.Printf("ws: upgrade failed for user %s: %v", userID, err)
		return
	}

	h.hub.Connect(userID, conn)
	defer func() {
		if h.hub.Disconnect(userID, conn) {
			h.matchmaking.HandleDisconnect(userID)
		}
		_ = conn.Close()
	}()

	_ = conn.SetReadDeadline(time.Now().Add(h.pongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(h.pongWait))
	})

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			return
		}
		h.handleCommand(c, userID, message)
	}
}

func (h *Handler) handleCommand(c *gin.Context, userID string, message []byte) {
	var cmd domain.WSCommand
	if err := json.Unmarshal(message, &cmd); err != nil {
		h.sendError(userID, "invalid_message")
		return
	}

	switch cmd.Type {
	case domain.CommandSearchStart:
		err := h.matchmaking.StartSearch(c.Request.Context(), userID, &cmd.Data)
		if err != nil && !isSearchRejection(err) {
			log.Printf("ws: search:start failed for user %s: %v", userID, err)
			h.sendError(userID, "internal_error")
		}
	case domain.CommandSearchCancel:
		err := h.matchmaking.CancelSearch(c.Request.Context(), userID)
		if err != nil && !errors.Is(err, domain.ErrNotSearching) {
			log.Printf("ws: search:cancel failed for user %s: %v", userID, err)
			h.sendError(userID, "internal_error")
		}
	case domain.CommandPing:
		_ = h.hub.Send(userID, domain.Event{Type: domain.EventPong, Data: struct{}{}})
	default:
		h.sendError(userID, "unknown_command")
	}
}

func (h *Handler) sendError(userID, reason string) {
	_ = h.hub.Send(userID, domain.Event{
		Type: "error",
		Data: domain.SearchRejectedData{Reason: reason},
	})
}

func isSearchRejection(err error) bool {
	return errors.Is(err, domain.ErrAlreadySearching) ||
		errors.Is(err, domain.ErrInMatch) ||
		errors.Is(err, domain.ErrInvalidBet) ||
		errors.Is(err, domain.ErrInvalidPlayers)
}
