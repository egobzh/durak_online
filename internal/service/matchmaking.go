package service

import (
	"context"
	"errors"
	"log"
	"sort"
	"sync"
	"time"

	"durak-online/internal/config"
	"durak-online/internal/domain"
	"github.com/google/uuid"
)

type seeker struct {
	userID   string
	username string
	rating   int
	joinedAt time.Time
	bet      int64
	players  int
}

type MatchmakingService struct {
	matchRepo domain.MatchRepository
	userRepo  domain.UserRepository
	hub       domain.ConnectionHub
	cfg       config.MMConfig

	now func() time.Time

	mu    sync.Mutex
	queue map[int64]map[string]*seeker
}

func NewMatchmakingService(
	matchRepo domain.MatchRepository,
	userRepo domain.UserRepository,
	hub domain.ConnectionHub,
	cfg config.MMConfig,
) *MatchmakingService {
	return &MatchmakingService{
		matchRepo: matchRepo,
		userRepo:  userRepo,
		hub:       hub,
		cfg:       cfg,
		now:       time.Now,
		queue:     make(map[int64]map[string]*seeker),
	}
}

func (s *MatchmakingService) StartSearch(ctx context.Context, userID string, req *domain.SearchStartRequest) error {
	if req.Bet <= 0 {
		s.reject(userID, domain.RejectInvalidBet)
		return domain.ErrInvalidBet
	}

	s.mu.Lock()
	if _, found := s.findLocked(userID); found {
		s.mu.Unlock()
		s.reject(userID, domain.RejectAlreadySearching)
		return domain.ErrAlreadySearching
	}
	s.mu.Unlock()

	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		return err
	}
	if req.Bet > user.Credits {
		s.reject(userID, domain.RejectInvalidBet)
		return domain.ErrInvalidBet
	}

	inMatch, err := s.matchRepo.HasUnfinishedMatch(ctx, userID)
	if err != nil {
		return err
	}
	if inMatch {
		s.reject(userID, domain.RejectInMatch)
		return domain.ErrInMatch
	}

	players, err := s.validatePlayers(req.Players)
	if err != nil {
		s.reject(userID, domain.RejectInvalidPlayers)
		return err
	}

	sk := &seeker{
		userID:   user.ID,
		username: user.Username,
		rating:   user.Rating,
		joinedAt: s.now(),
		bet:      req.Bet,
		players:  players,
	}

	s.mu.Lock()
	bucket, ok := s.queue[sk.bet]
	if !ok {
		bucket = make(map[string]*seeker)
		s.queue[sk.bet] = bucket
	}
	bucket[sk.userID] = sk
	queueSize := s.sizeLocked()
	s.mu.Unlock()

	_ = s.hub.Send(userID, domain.Event{
		Type: domain.EventSearchStarted,
		Data: domain.SearchStartedData{QueueSize: queueSize},
	})
	return nil
}

func (s *MatchmakingService) CancelSearch(ctx context.Context, userID string) error {
	s.mu.Lock()
	removed := s.removeLocked(userID)
	s.mu.Unlock()

	if !removed {
		return domain.ErrNotSearching
	}

	_ = s.hub.Send(userID, domain.Event{
		Type: domain.EventSearchCancelled,
		Data: struct{}{},
	})
	return nil
}

func (s *MatchmakingService) HandleDisconnect(userID string) {
	s.mu.Lock()
	s.removeLocked(userID)
	s.mu.Unlock()
}

func (s *MatchmakingService) Run(ctx context.Context) {
	if cancelled, err := s.matchRepo.CancelWaitingMatches(ctx); err != nil {
		log.Printf("matchmaking: failed to cancel stale waiting_start matches: %v", err)
	} else if cancelled > 0 {
		log.Printf("matchmaking: cancelled %d stale waiting_start matches", cancelled)
	}

	ticker := time.NewTicker(s.cfg.Tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *MatchmakingService) tick() {
	now := s.now()

	s.evictExpired(now)

	for _, group := range s.findGroups(now) {
		s.createMatch(now, group)
	}
}

func (s *MatchmakingService) evictExpired(now time.Time) {
	var expired []*seeker

	s.mu.Lock()
	for bet, bucket := range s.queue {
		for userID, sk := range bucket {
			if now.Sub(sk.joinedAt) >= s.cfg.Timeout {
				expired = append(expired, sk)
				delete(bucket, userID)
			}
		}
		if len(bucket) == 0 {
			delete(s.queue, bet)
		}
	}
	s.mu.Unlock()

	for _, sk := range expired {
		_ = s.hub.Send(sk.userID, domain.Event{
			Type: domain.EventSearchTimeout,
			Data: domain.SearchTimeoutData{WaitedSec: int(now.Sub(sk.joinedAt).Seconds())},
		})
	}
}

func (s *MatchmakingService) findGroups(now time.Time) [][]*seeker {
	s.mu.Lock()
	snapshot := make(map[int64][]*seeker, len(s.queue))
	for bet, bucket := range s.queue {
		list := make([]*seeker, 0, len(bucket))
		for _, sk := range bucket {
			list = append(list, sk)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].rating != list[j].rating {
				return list[i].rating < list[j].rating
			}
			return list[i].joinedAt.Before(list[j].joinedAt)
		})
		snapshot[bet] = list
	}
	s.mu.Unlock()

	var groups [][]*seeker
	for _, list := range snapshot {
		groups = append(groups, s.groupBucket(list, now)...)
	}
	return groups
}

func (s *MatchmakingService) groupBucket(sorted []*seeker, now time.Time) [][]*seeker {
	used := make(map[*seeker]bool)
	var groups [][]*seeker

	for i := 0; i < len(sorted); i++ {
		anchor := sorted[i]
		if used[anchor] {
			continue
		}

		group := []*seeker{anchor}
		for j := i + 1; j < len(sorted) && len(group) < anchor.players; j++ {
			cand := sorted[j]
			if used[cand] {
				continue
			}
			if cand.players != anchor.players {
				continue
			}
			if !s.ratingsCompatible(anchor, cand, now) {
				continue
			}
			group = append(group, cand)
		}

		if len(group) == anchor.players {
			groups = append(groups, group)
			for _, sk := range group {
				used[sk] = true
			}
		}
	}

	return groups
}

func (s *MatchmakingService) ratingsCompatible(a, b *seeker, now time.Time) bool {
	diff := a.rating - b.rating
	if diff < 0 {
		diff = -diff
	}
	minWindow := s.window(now.Sub(a.joinedAt))
	if wb := s.window(now.Sub(b.joinedAt)); wb < minWindow {
		minWindow = wb
	}
	return diff <= minWindow
}

func (s *MatchmakingService) window(waited time.Duration) int {
	window := s.cfg.BaseWindow
	if s.cfg.StepEvery > 0 {
		window += s.cfg.Step * int(waited/s.cfg.StepEvery)
	}
	if window > s.cfg.MaxWindow {
		window = s.cfg.MaxWindow
	}
	return window
}

func (s *MatchmakingService) createMatch(now time.Time, group []*seeker) {
	matchID := uuid.New().String()
	var bank int64
	players := make([]*domain.MatchPlayer, 0, len(group))

	for i, sk := range group {
		bank += sk.bet
		players = append(players, &domain.MatchPlayer{
			MatchID:      matchID,
			UserID:       sk.userID,
			Slot:         i,
			RatingBefore: sk.rating,
			JoinedAt:     now,
		})
	}

	m := &domain.Match{
		ID:         matchID,
		Status:     domain.MatchStatusWaitingStart,
		MaxPlayers: group[0].players,
		Bank:       bank,
		CreatedAt:  now,
	}

	if err := s.matchRepo.CreateMatch(context.Background(), m, players); err != nil {
		if errors.Is(err, domain.ErrInMatch) {
			s.mu.Lock()
			for _, sk := range group {
				s.removeLocked(sk.userID)
			}
			s.mu.Unlock()
			for _, sk := range group {
				s.reject(sk.userID, domain.RejectInMatch)
			}
			return
		}
		log.Printf("matchmaking: failed to create match %s, players stay in queue: %v", matchID, err)
		return
	}

	s.mu.Lock()
	for _, sk := range group {
		s.removeLocked(sk.userID)
	}
	s.mu.Unlock()

	foundPlayers := make([]domain.MatchFoundPlayer, 0, len(group))
	userIDs := make([]string, 0, len(group))
	for _, sk := range group {
		foundPlayers = append(foundPlayers, domain.MatchFoundPlayer{
			UserID:   sk.userID,
			Username: sk.username,
			Rating:   sk.rating,
		})
		userIDs = append(userIDs, sk.userID)
	}

	_ = s.hub.Broadcast(userIDs, domain.Event{
		Type: domain.EventMatchFound,
		Data: domain.MatchFoundData{MatchID: matchID, Players: foundPlayers},
	})
}

func (s *MatchmakingService) validatePlayers(players int) (int, error) {
	if players == 0 {
		players = s.cfg.MaxPlayers
	}
	if players < s.cfg.MinPlayers || players > s.cfg.MaxPlayers {
		return 0, domain.ErrInvalidPlayers
	}
	return players, nil
}

func (s *MatchmakingService) reject(userID, reason string) {
	_ = s.hub.Send(userID, domain.Event{
		Type: domain.EventSearchRejected,
		Data: domain.SearchRejectedData{Reason: reason},
	})
}

func (s *MatchmakingService) findLocked(userID string) (*seeker, bool) {
	for _, bucket := range s.queue {
		if sk, ok := bucket[userID]; ok {
			return sk, true
		}
	}
	return nil, false
}

func (s *MatchmakingService) removeLocked(userID string) bool {
	for bet, bucket := range s.queue {
		if _, ok := bucket[userID]; ok {
			delete(bucket, userID)
			if len(bucket) == 0 {
				delete(s.queue, bet)
			}
			return true
		}
	}
	return false
}

func (s *MatchmakingService) sizeLocked() int {
	total := 0
	for _, bucket := range s.queue {
		total += len(bucket)
	}
	return total
}
