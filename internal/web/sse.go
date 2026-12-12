package web

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// Hub fans server events out to every open /events stream.
type Hub struct {
	Heartbeat time.Duration
	// WriteWait is each write's own deadline on the phone listener
	// (PhoneWriteWait; tests shorten it).
	WriteWait time.Duration

	mu      sync.Mutex
	clients map[chan []byte]struct{}
	closed  chan struct{}
}

func NewHub() *Hub {
	return &Hub{Heartbeat: 25 * time.Second, WriteWait: PhoneWriteWait, clients: map[chan []byte]struct{}{}, closed: make(chan struct{})}
}

// Broadcast sends `event: name` with payload as JSON data. A client whose
// buffer is full is dropped rather than stalling everyone; its EventSource
// reconnects and the page re-renders from notmuch anyway.
func (h *Hub) Broadcast(name string, payload any) {
	// Nobody listening: no marshal (a client daemon relays whatever a
	// server sends, and pays for it only when a page is open).
	h.mu.Lock()
	n := len(h.clients)
	h.mu.Unlock()
	if n == 0 {
		return
	}
	msg := EncodeEvent(name, payload)
	if msg == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- msg:
		default:
			delete(h.clients, c)
			close(c)
		}
	}
}

// EncodeEvent is one SSE event, nil if payload doesn't marshal.
func EncodeEvent(name string, payload any) []byte {
	data, err := json.Marshal(payload)
	if err != nil {
		log.Printf("sse: marshal %s: %v", name, err)
		return nil
	}
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", name, data)
}

// Close ends every stream; register it with http.Server.RegisterOnShutdown
// since SSE connections never go idle on their own.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.closed:
	default:
		close(h.closed)
	}
}

// Subscribe registers a stream for Serve. A caller that pairs it with a
// snapshot (hello) holds the lock its publishers broadcast under across
// both, so nothing older than the snapshot is ever queued behind it.
func (h *Hub) Subscribe() chan []byte {
	c := make(chan []byte, 16)
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func (h *Hub) unsubscribe(c chan []byte) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		close(c)
	}
	h.mu.Unlock()
}

// PhoneWriteWait bounds each write to a phone (the phone listener's
// WriteTimeout): a lease bounds who, not how long a write to a suspended
// phone may stall (docs/phone.md, "Requests"). A stream, which outlives
// it, renews it before every write instead (Serve).
const PhoneWriteWait = 30 * time.Second

// Serve streams c, already subscribed (Server.subscribe): subscribed
// before the preamble, so once the client sees ": open" no broadcast can be
// missed. first, the stream's hello, goes out ahead of anything queued.
// On the phone listener each write gets WriteWait of its own: a stalled
// one still ends the stream, an idle stream doesn't.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, c chan []byte, first []byte) {
	defer h.unsubscribe(c)
	rc := http.NewResponseController(w)
	_, phone := phoneOf(r)
	renew := func() {
		if phone {
			rc.SetWriteDeadline(time.Now().Add(h.WriteWait))
		}
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("X-Accel-Buffering", "no")
	renew()
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprint(w, ": open\n\n"); err != nil {
		return
	}
	if _, err := w.Write(first); err != nil || rc.Flush() != nil {
		return
	}
	tick := time.NewTicker(h.Heartbeat)
	defer tick.Stop()

	for {
		var msg []byte
		select {
		case <-r.Context().Done():
			return
		case <-h.closed:
			return
		case <-tick.C:
			msg = []byte(": ping\n\n")
		case m, ok := <-c:
			if !ok {
				return // dropped as a slow client
			}
			msg = m
		}
		renew()
		if _, err := w.Write(msg); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

// The shapes of `syncing`, `sync` and `auth`, which the engine's hooks
// broadcast (cmd/pneu) and a client daemon decodes and re-encodes
// (docs/client.md, "Events"). `account` is AccountView, `view` ViewEvent,
// `status` StatusDoc, `hello` HelloEvent.
type (
	SyncingEvent struct {
		Account string `json:"account"`
	}
	SyncEvent struct {
		Account string    `json:"account"`
		Op      string    `json:"op"`
		Changed bool      `json:"changed"`
		At      time.Time `json:"at"`
	}
	AuthEvent struct {
		Account string `json:"account"`
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
	}
)
