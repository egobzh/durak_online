package ws

import (
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"durak-online/internal/domain"
	"github.com/gorilla/websocket"
)

var ErrNotConnected = errors.New("user has no active websocket connection")

const outboundBuffer = 16

type client struct {
	conn *websocket.Conn
	send chan []byte
	done chan struct{}
	once sync.Once
}

func (c *client) stop() {
	c.once.Do(func() {
		close(c.done)
	})
}

type Hub struct {
	mu           sync.RWMutex
	clients      map[string]*client
	pingInterval time.Duration
	writeWait    time.Duration
}

func NewHub(pingInterval, writeWait time.Duration) *Hub {
	return &Hub{
		clients:      make(map[string]*client),
		pingInterval: pingInterval,
		writeWait:    writeWait,
	}
}

func (h *Hub) Connect(userID string, conn *websocket.Conn) {
	c := &client{
		conn: conn,
		send: make(chan []byte, outboundBuffer),
		done: make(chan struct{}),
	}

	h.mu.Lock()
	if old, ok := h.clients[userID]; ok {
		old.stop()
		_ = old.conn.Close()
	}
	h.clients[userID] = c
	h.mu.Unlock()

	go h.writePump(userID, c)
}

func (h *Hub) Disconnect(userID string, conn *websocket.Conn) bool {
	h.mu.Lock()
	c, ok := h.clients[userID]
	if !ok || c.conn != conn {
		h.mu.Unlock()
		return false
	}
	delete(h.clients, userID)
	h.mu.Unlock()

	c.stop()
	return true
}

func (h *Hub) Send(userID string, event domain.Event) error {
	h.mu.RLock()
	c, ok := h.clients[userID]
	h.mu.RUnlock()
	if !ok {
		return ErrNotConnected
	}
	return h.enqueue(userID, c, event)
}

func (h *Hub) Broadcast(userIDs []string, event domain.Event) error {
	for _, userID := range userIDs {
		if err := h.Send(userID, event); err != nil && !errors.Is(err, ErrNotConnected) {
			log.Printf("ws hub: failed to send event %s to %s: %v", event.Type, userID, err)
		}
	}
	return nil
}

func (h *Hub) CloseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for userID, c := range h.clients {
		c.stop()
		_ = c.conn.Close()
		delete(h.clients, userID)
	}
}

func (h *Hub) enqueue(userID string, c *client, event domain.Event) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}

	select {
	case c.send <- data:
		return nil
	default:
		h.mu.Lock()
		if current, ok := h.clients[userID]; ok && current == c {
			delete(h.clients, userID)
		}
		h.mu.Unlock()
		c.stop()
		_ = c.conn.Close()
		return errors.New("client outbound buffer is full, connection closed")
	}
}

func (h *Hub) writePump(userID string, c *client) {
	ticker := time.NewTicker(h.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case data, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(h.writeWait))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, data); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(h.writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case <-c.done:
			return
		}
	}
}
