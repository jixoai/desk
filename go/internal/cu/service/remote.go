package service

import (
	"time"

	"github.com/jixoai/desk/go/internal/cu/remotestate"
)

// defaultRemotePollInterval keeps the stale window after desk-rtc writes a
// claim well below human perception. The lease TTL is 3s, so a crashed bridge
// recovers within a small multiple of this interval.
const defaultRemotePollInterval = 100 * time.Millisecond

// refreshRemote reads the remote viewer claim from disk and applies it as one
// serialized snapshot. remoteRefreshMu prevents an older read (which stalled
// between read and apply) from overwriting a newer one and resurrecting a
// released remote owner. announce controls the one-shot user_takeover event:
// startup applies the initial state silently, while polls and act gates
// announce a real transition.
func (s *Server) refreshRemote(announce bool) {
	if s.remote == nil {
		return
	}
	s.remoteRefreshMu.Lock()
	defer s.remoteRefreshMu.Unlock()

	claim, active, err := s.remote.Active()
	if err != nil {
		// The claim file exists but cannot be read (I/O, permissions). Fail
		// closed: believing "no remote viewer" here could inject input while a
		// viewer is in control. Log only on the transition to unreadable so a
		// persistent error does not spam ten times per second.
		s.remoteMu.Lock()
		alreadyUnknown := s.remoteUnknown
		s.remoteMu.Unlock()
		if !alreadyUnknown {
			s.logger.Warn("remote input claim unreadable; denying AI input", "err", err)
		}
		s.applyRemote(remotestate.Claim{}, false, false, announce)
		return
	}
	s.applyRemote(claim, active, true, announce)
}

// applyRemote reconciles one observed remote claim with the ownership mutex.
// It is the only writer of remoteActive/remoteUnknown. announce is true for
// polls and act gates; a transition suppressed by a local takeover is kept as
// remoteAnnouncePending and published once the local takeover clears.
func (s *Server) applyRemote(claim remotestate.Claim, active, known, announce bool) {
	s.remoteMu.Lock()
	previousActive := s.remoteActive
	previousUnknown := s.remoteUnknown
	if !known {
		s.remoteUnknown = true
		s.remoteMu.Unlock()
		if !previousUnknown {
			// We no longer know whether a remote viewer owns input. Stop any
			// running action; the gate stays closed until a read succeeds.
			s.interruptActions(s.ownershipCancelReason())
		}
		return
	}
	s.remoteUnknown = false
	s.remoteActive = active

	var (
		transitioned   bool
		shouldAnnounce bool
	)
	if active {
		becameOwner := s.ownership.AcquireRemote()
		transitioned = !previousActive || becameOwner
		takeover := s.ownership.TakeoverActive()
		if transitioned {
			if takeover {
				// The local user already saw user_takeover(user_input). Defer
				// the remote event until resume clears the local latch.
				s.remoteAnnouncePending = true
			} else {
				s.remoteAnnouncePending = false
			}
		}
		if announce && !takeover && (transitioned || s.remoteAnnouncePending) {
			s.remoteAnnouncePending = false
			shouldAnnounce = true
		}
	} else {
		transitioned = previousActive
		s.remoteAnnouncePending = false
		s.ownership.ReleaseRemote()
	}
	s.remoteMu.Unlock()

	if active && transitioned {
		// A remote claim preempts a running AI action. The ownership holder is
		// already remote_viewer, so the action's deferred ReleaseAI is a no-op
		// except for clearing its unique AI generation.
		s.interruptActions(s.ownershipCancelReason())
	}
	if shouldAnnounce {
		s.publishRemoteTakeover()
	}
}

// ownershipCancelReason keeps stop as the dominant cancellation reason. A stop
// gate that is already set must not be reported as a remote/user takeover.
func (s *Server) ownershipCancelReason() string {
	if s.Stopped() {
		return "stopped"
	}
	return "user_takeover"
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
