package service

import (
	"sync"
	"time"
)

// ownershipState is the machine-level input mutex. Holders are "none",
// "user", "remote_viewer" or "ai:<token_id>".
type ownershipState struct {
	mu       sync.Mutex
	holder   string
	takeover bool
}

func newOwnershipState() *ownershipState {
	return &ownershipState{holder: "none"}
}

// AcquireAI claims input for one AI action. AI actions are serialized: a second
// AI request while another is running is rejected with ownership "ai".
func (o *ownershipState) AcquireAI(tokenID string) (string, *apiError) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.takeover {
		return "", userTakeoverError()
	}
	holder := "ai:" + tokenID
	switch {
	case o.holder == "" || o.holder == "none":
		o.holder = holder
		return holder, nil
	case o.holder == holder || hasPrefix(o.holder, "ai:"):
		return "", inputDeniedOwnership("ai")
	case o.holder == "user":
		return "", userTakeoverError()
	case o.holder == "remote_viewer":
		return "", inputDeniedOwnership("remote")
	default:
		return "", inputDeniedOwnership(o.holder)
	}
}

// ReleaseAI releases the AI claim if this action still owns it. Stop/takeover
// paths leave the claim in place until the action itself exits.
func (o *ownershipState) ReleaseAI(holder string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder == holder {
		o.holder = "none"
	}
}

// HasAIOwner reports whether any AI action currently holds input.
func (o *ownershipState) HasAIOwner() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return hasPrefix(o.holder, "ai:")
}

// MarkTakeover records that the local user took over input.
func (o *ownershipState) MarkTakeover() {
	o.mu.Lock()
	o.takeover = true
	o.mu.Unlock()
}

// TakeoverActive reports the user takeover latch.
func (o *ownershipState) TakeoverActive() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.takeover
}

// ClearTakeover is called by `desk-cu resume`.
func (o *ownershipState) ClearTakeover() {
	o.mu.Lock()
	o.takeover = false
	o.mu.Unlock()
}

// AcquireRemote reserves input for a remote viewer. It is a placeholder for a
// future remote CU bridge; the existing WebRTC viewer does not call it.
func (o *ownershipState) AcquireRemote() *apiError {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder == "remote_viewer" {
		return nil
	}
	if o.holder != "" && o.holder != "none" {
		return inputDeniedOwnership(ownerLabel(o.holder))
	}
	o.holder = "remote_viewer"
	return nil
}

// ReleaseRemote releases the remote viewer placeholder claim.
func (o *ownershipState) ReleaseRemote() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder == "remote_viewer" {
		o.holder = "none"
	}
}

func ownerLabel(holder string) string {
	if hasPrefix(holder, "ai:") {
		return "ai"
	}
	return holder
}

func hasPrefix(value, prefix string) bool {
	return len(value) >= len(prefix) && value[:len(prefix)] == prefix
}

// actionState is shared between the running action and its canceller.
type actionState struct {
	mu       sync.Mutex
	reason   string
	injected bool
	released bool
}

func (a *actionState) markInjected() {
	a.mu.Lock()
	a.injected = true
	a.mu.Unlock()
}

func (a *actionState) setReason(reason string) {
	a.mu.Lock()
	if a.reason == "" {
		a.reason = reason
	}
	a.mu.Unlock()
}

func (a *actionState) snapshot() (reason string, injected, released bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reason, a.injected, a.released
}

func (a *actionState) markReleased() {
	a.mu.Lock()
	a.released = true
	a.mu.Unlock()
}

type activeAction struct {
	ID      string
	TokenID string
	State   *actionState
	Cancel  func(string)
}

type actionRegistry struct {
	mu        sync.Mutex
	active    map[string]*activeAction
	completed map[string]time.Time
	now       func() time.Time
}

func newActionRegistry(now func() time.Time) *actionRegistry {
	return &actionRegistry{active: map[string]*activeAction{}, completed: map[string]time.Time{}, now: now}
}

func (r *actionRegistry) register(action *activeAction) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active[action.ID] = action
	for id, at := range r.completed {
		if r.now().Sub(at) > 10*time.Minute {
			delete(r.completed, id)
		}
	}
}

func (r *actionRegistry) finish(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.active, id)
	r.completed[id] = r.now()
}

// cancel requests cancellation for one action. It returns whether the action is
// currently active (false means it already finished).
func (r *actionRegistry) cancel(id, tokenID, reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	action, ok := r.active[id]
	if !ok {
		return false
	}
	if action.TokenID != tokenID {
		return false
	}
	action.Cancel(reason)
	return true
}

func (r *actionRegistry) known(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.active[id]; ok {
		return true
	}
	_, ok := r.completed[id]
	return ok
}

// cancelAll interrupts every active action with reason.
func (r *actionRegistry) cancelAll(reason string) {
	r.mu.Lock()
	actions := make([]*activeAction, 0, len(r.active))
	for _, action := range r.active {
		actions = append(actions, action)
	}
	r.mu.Unlock()
	for _, action := range actions {
		action.Cancel(reason)
	}
}
