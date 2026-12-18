package service

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
)

const (
	eventRingLimit = 1000
	eventRingAge   = 5 * time.Minute
	eventQueueSize = 1024
)

// Event is one sequenced stream event.
type Event struct {
	Seq  int64
	Type string
	Data map[string]any
	At   time.Time
}

// Subscriber is one SSE connection's queue.
type Subscriber struct {
	tokenID string
	ch      chan Event

	mu     sync.Mutex
	reason string
}

// Overflowed reports whether the handler must emit event_overrun.
func (s *Subscriber) Overflowed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason == "overflow"
}

func (s *Subscriber) closeWith(reason string) {
	s.mu.Lock()
	if s.reason == "" {
		s.reason = reason
	}
	s.mu.Unlock()
	close(s.ch)
}

// Hub is the in-process event fan-out.
type Hub struct {
	mu        sync.Mutex
	sessionID string
	next      int64
	ring      []Event
	subs      map[*Subscriber]struct{}
	now       func() time.Time
}

// NewHub creates an empty event hub.
func NewHub(now func() time.Time) *Hub {
	if now == nil {
		now = time.Now
	}
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	return &Hub{
		sessionID: "sess_" + hex.EncodeToString(raw[:]),
		subs:      map[*Subscriber]struct{}{},
		now:       now,
	}
}

// SessionID returns the stream session identity.
func (h *Hub) SessionID() string { return h.sessionID }

// Publish assigns the next sequence and fans out. The caller's map is copied.
func (h *Hub) Publish(eventType string, data map[string]any) Event {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.next++
	payload := make(map[string]any, len(data)+3)
	for key, value := range data {
		payload[key] = value
	}
	at := h.now().UTC()
	payload["type"] = eventType
	payload["seq"] = h.next
	payload["at"] = at.Format(time.RFC3339)
	event := Event{Seq: h.next, Type: eventType, Data: payload, At: at}

	h.ring = append(h.ring, event)
	cutoff := at.Add(-eventRingAge)
	first := 0
	for first < len(h.ring) && (len(h.ring)-first > eventRingLimit || h.ring[first].At.Before(cutoff)) {
		first++
	}
	if first > 0 {
		h.ring = append([]Event(nil), h.ring[first:]...)
	}

	for subscriber := range h.subs {
		select {
		case subscriber.ch <- event:
		default:
			subscriber.closeWith("overflow")
			delete(h.subs, subscriber)
		}
	}
	return event
}

// Subscribe registers a connection. resume reports whether missed events are
// complete; gap reports that the client must re-observe.
func (h *Hub) Subscribe(tokenID string, lastEventID int64) (*Subscriber, []Event, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	subscriber := &Subscriber{tokenID: tokenID, ch: make(chan Event, eventQueueSize)}
	var missed []Event
	resume := false
	gap := false

	if lastEventID >= 0 {
		if len(h.ring) == 0 {
			if lastEventID >= h.next {
				resume = true
			} else {
				gap = true
			}
		} else {
			oldest := h.ring[0].Seq
			if lastEventID < oldest-1 {
				gap = true
			} else {
				resume = true
				for _, event := range h.ring {
					if event.Seq > lastEventID {
						missed = append(missed, event)
					}
				}
			}
		}
	}

	h.subs[subscriber] = struct{}{}
	return subscriber, missed, resume, gap
}

// Unsubscribe removes a connection; safe to call after a hub-side close.
func (h *Hub) Unsubscribe(subscriber *Subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, subscriber)
}

// CloseToken terminates streams authenticated by a rotated/revoked token.
func (h *Hub) CloseToken(tokenID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for subscriber := range h.subs {
		if subscriber.tokenID == tokenID {
			subscriber.closeWith("revoked")
			delete(h.subs, subscriber)
		}
	}
}

// CloseAll terminates every stream during shutdown.
func (h *Hub) CloseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for subscriber := range h.subs {
		subscriber.closeWith("shutdown")
		delete(h.subs, subscriber)
	}
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, id int64, eventType string, data any) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\nid: %d\ndata: %s\n\n", eventType, id, encoded); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, token auth.Token) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAPIError(w, newUUID(), internalError("streaming is not supported by this connection"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	lastID := int64(-1)
	if raw := r.Header.Get("Last-Event-ID"); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed >= 0 {
			lastID = parsed
		}
	}
	subscriber, missed, resume, gap := s.events.Subscribe(token.ID, lastID)
	defer s.events.Unsubscribe(subscriber)

	hello := map[string]any{
		"type":             "hello",
		"contract_version": ContractVersion,
		"server_version":   s.version,
		"session_id":       s.events.SessionID(),
		"resume":           resume,
		"gap":              gap,
	}
	if err := writeSSE(w, flusher, 0, "hello", hello); err != nil {
		return
	}
	for _, event := range missed {
		if err := writeSSE(w, flusher, event.Seq, event.Type, event.Data); err != nil {
			return
		}
	}

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	revocation := time.NewTicker(500 * time.Millisecond)
	defer revocation.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-revocation.C:
			if _, err := s.auth.AuthenticateID(token.ID); err != nil {
				return
			}
		case event, open := <-subscriber.ch:
			if !open {
				if subscriber.Overflowed() {
					_ = writeSSE(w, flusher, 0, "error", map[string]any{
						"type":    "error",
						"code":    "event_overrun",
						"message": "the connection queue overflowed; reconnect and handle gap",
					})
				}
				return
			}
			if err := writeSSE(w, flusher, event.Seq, event.Type, event.Data); err != nil {
				return
			}
		}
	}
}
