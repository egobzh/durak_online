package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrAlreadySearching = errors.New("user is already in search queue")
	ErrNotSearching     = errors.New("user is not in search queue")
	ErrInMatch          = errors.New("user is already in an unfinished match")
	ErrInvalidBet       = errors.New("bet must be positive and not exceed user credits")
	ErrInvalidPlayers   = errors.New("players count is out of allowed range")
)

const (
	MatchStatusWaitingStart = "waiting_start"
	MatchStatusActive       = "active"
	MatchStatusFinished     = "finished"
	MatchStatusCancelled    = "cancelled"
)

const (
	EventSearchStarted   = "search_started"
	EventMatchFound      = "match_found"
	EventSearchTimeout   = "search_timeout"
	EventSearchCancelled = "search_cancelled"
	EventSearchRejected  = "search_rejected"
	EventPong            = "pong"
)

const (
	RejectAlreadySearching = "already_searching"
	RejectInMatch          = "in_match"
	RejectInvalidBet       = "invalid_bet"
	RejectInvalidPlayers   = "invalid_players"
)

const (
	CommandSearchStart  = "search:start"
	CommandSearchCancel = "search:cancel"
	CommandPing         = "ping"
)

type Match struct {
	ID          string     `json:"id"`
	Status      string     `json:"status"`
	MaxPlayers  int        `json:"max_players"`
	Bank        int64      `json:"bank"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

type MatchPlayer struct {
	MatchID      string    `json:"match_id"`
	UserID       string    `json:"user_id"`
	Slot         int       `json:"slot"`
	Place        *int      `json:"place,omitempty"`
	RatingBefore int       `json:"rating_before"`
	JoinedAt     time.Time `json:"joined_at"`
}

type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type SearchStartRequest struct {
	Bet     int64 `json:"bet"`
	Players int   `json:"players"`
}

type SearchStartedData struct {
	QueueSize int `json:"queue_size"`
}

type MatchFoundPlayer struct {
	UserID   string `json:"user_id"`
	Username string `json:"username"`
	Rating   int    `json:"rating"`
}

type MatchFoundData struct {
	MatchID string             `json:"match_id"`
	Players []MatchFoundPlayer `json:"players"`
}

type SearchTimeoutData struct {
	WaitedSec int `json:"waited_sec"`
}

type SearchRejectedData struct {
	Reason string `json:"reason"`
}

type WSCommand struct {
	Type string             `json:"type"`
	Data SearchStartRequest `json:"data"`
}

type MatchRepository interface {
	CreateMatch(ctx context.Context, match *Match, players []*MatchPlayer) error
	HasUnfinishedMatch(ctx context.Context, userID string) (bool, error)
	CancelWaitingMatches(ctx context.Context) (int64, error)
}

type MatchmakingService interface {
	StartSearch(ctx context.Context, userID string, req *SearchStartRequest) error
	CancelSearch(ctx context.Context, userID string) error
	HandleDisconnect(userID string)
	Run(ctx context.Context)
}

type ConnectionHub interface {
	Send(userID string, event Event) error
	Broadcast(userIDs []string, event Event) error
}
