package bridge

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"
)

func quietServer() *Server {
	return New(Options{EnginePort: 1, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

// idleSession builds a session whose last activity sits `idle` in the past. close() cancels
// the context, so the test supplies one.
func idleSession(server *Server, id string, idle time.Duration) *Session {
	session := &Session{id: id, srv: server, lastActivity: time.Now().Add(-idle)}
	session.ctx, session.cancel = context.WithCancel(context.Background())
	server.sessions[id] = session
	return session
}

func TestReapIdleClosesOnlyStaleSessions(t *testing.T) {
	server := quietServer()
	now := time.Now()
	// A viewer that only watches still receives frames, so activity is the liveness signal.
	stale := idleSession(server, "stale", 5*time.Minute)
	fresh := idleSession(server, "fresh", time.Second)

	if got := server.reapIdle(now, 2*time.Minute); got != 1 {
		t.Fatalf("reapIdle closed %d sessions, want 1", got)
	}
	if _, ok := server.sessions["stale"]; ok {
		t.Error("a session idle past the timeout should be removed")
	}
	if _, ok := server.sessions["fresh"]; !ok {
		t.Error("a session that just showed activity must be kept")
	}
	if stale.ctx.Err() == nil {
		t.Error("reaping should cancel the stale session context")
	}
	if fresh.ctx.Err() != nil {
		t.Error("a fresh session must keep its context")
	}
}

func TestReapIdleKeepsSessionsWithoutActivityClock(t *testing.T) {
	server := quietServer()
	// A session created microseconds ago may have no recorded activity yet; it must not be
	// reaped in the same tick that registered it.
	session := &Session{id: "brand-new", srv: server}
	session.ctx, session.cancel = context.WithCancel(context.Background())
	server.sessions[session.id] = session
	if got := server.reapIdle(time.Now(), time.Minute); got != 0 {
		t.Fatalf("reapIdle closed %d sessions, want 0", got)
	}
}

func TestStartReaperHonoursDisabledTimeout(t *testing.T) {
	server := quietServer()
	server.opts.SessionIdleTimeout = -1
	server.StartReaper(context.Background())
	if got := server.reapIdle(time.Now(), time.Minute); got != 0 {
		t.Fatalf("disabled reaping closed %d sessions", got)
	}
}
