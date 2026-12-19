package service

import (
	"time"

	"github.com/jixoai/desk/go/internal/cu/remotestate"
)

// defaultRemotePollInterval keeps the stale window after desk-rtc writes a
// claim well below human perception. The lease TTL is 3s, so a crashed bridge
// recovers within a small multiple of this interval.
const defaultRemotePollInterval = 100 * time.Millisecond

// refreshRemote reads the remote viewer claim from disk. announce controls the
// one-shot user_takeover event: startup applies the initial state silently,
// while polls and act gates announce a real transition.
func (s *Server) refreshRemote(announce bool) {
	if s.remote == nil {
		return
	}
	claim, active, err := s.remote.Active()
	if err != nil {
		// The claim file exists but cannot be read (I/O, permissions). Fail
		// closed: believing "no remote viewer" here could inject input while a
		// viewer is in control.
		s.logger.Warn("remote input claim unreadable; denying AI input", "err", err)
		s.applyRemote(remotestate.Claim{}, false, false, announce)
		return
	}
	s.applyRemote(claim, active, true, announce)
}

// applyRemote reconciles one observed remote claim with the ownership mutex.
// It is the only writer of remoteActive/remoteUnknown, so the user_takeover
// event is published once per ownership transition instead of on every poll.
func (s *Server) applyRemote(claim remotestate.Claim, active, known, announce bool) {
	var (
		transitioned bool
		takeover     bool
		becameOwner  bool
	)

	s.remoteMu.Lock()
	previousActive := s.remoteActive
	previousUnknown := s.remoteUnknown
	if !known {
		s.remoteUnknown = true
		s.remoteMu.Unlock()
		if !previousUnknown {
			// We no longer know whether a remote viewer owns input. Stop any
			// running action; the gate stays closed until a read succeeds.
			s.interruptActions("user_takeover")
		}
		return
	}
	s.remoteUnknown = false
	s.remoteActive = active
	if active {
		becameOwner = s.ownership.AcquireRemote()
		transitioned = !previousActive || becameOwner
		takeover = s.ownership.TakeoverActive()
	} else {
		transitioned = previousActive
		s.ownership.ReleaseRemote()
	}
	s.remoteMu.Unlock()

	if !active || !transitioned {
		return
	}
	// A remote claim preempts a running AI action. The ownership holder is
	// already remote_viewer, so the action's deferred ReleaseAI is a no-op.
	s.interruptActions("user_takeover")
	if takeover || !announce {
		// The local user already saw user_takeover(user_input); do not replace
		// that signal with a second event. The remote claim is still recorded
		// and takes effect after resume/release.
		return
	}
	s.publishRemoteTakeover()
}

func (s *Server) publishRemoteTakeover() {
	windowID := uint64(0)
	if window, err := s.desktop.Foreground(); err == nil {
		windowID = window.ID
	}
	s.events.Publish("user_takeover", map[string]any{
		"scope":     "machine",
		"reason":    "remote_viewer",
		"window_id": windowID,
	})
}

// remoteDenial is the act gate after the stop/takeover checks. A remote claim
// wins over AI; an unreadable claim fails closed with the same ownership label
// plus a diagnostic reason.
func (s *Server) remoteDenial() *apiError {
	s.remoteMu.Lock()
	unknown := s.remoteUnknown
	active := s.remoteActive
	s.remoteMu.Unlock()
	if unknown {
		failure := inputDeniedOwnership("remote")
		failure.Details["reason"] = "remote_state_unavailable"
		return failure
	}
	if active || s.ownership.RemoteOwned() {
		return inputDeniedOwnership("remote")
	}
	return nil
}

// remoteGate refreshes the claim and applies the priority order used by `act`:
// local takeover wins over a remote claim. Stop is checked by the caller first.
func (s *Server) remoteGate() *apiError {
	s.refreshRemote(true)
	if s.ownership.TakeoverActive() {
		return userTakeoverError()
	}
	return s.remoteDenial()
}

// remoteActiveNow reports whether a remote viewer currently owns input. It is
// used by the local input monitor to decide whether physical input must latch a
// takeover even when no AI action is running.
func (s *Server) remoteActiveNow() bool {
	s.remoteMu.Lock()
	defer s.remoteMu.Unlock()
	return s.remoteActive || s.remoteUnknown
}
