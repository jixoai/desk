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

// AcquireRemote records a remote viewer claim. The local user takeover latch is
// deliberately independent: it stays higher priority for `act` while latched.
//
// A remote claim preempts a running AI action by replacing its holder. The
// action's deferred ReleaseAI therefore cannot clear the remote claim: it only
// clears the holder string it acquired. It returns true when this call changed
// the holder, which is what drives the one-shot user_takeover event.
func (o *ownershipState) AcquireRemote() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder == "remote_viewer" {
		return false
	}
	o.holder = "remote_viewer"
	return true
}

// ReleaseRemote returns ownership to none when the remote viewer released its
// claim. An AI holder or the local takeover latch is left untouched.
func (o *ownershipState) ReleaseRemote() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder == "remote_viewer" {
		o.holder = "none"
		return true
	}
	return false
}

// RemoteOwned reports whether the remote viewer holds input.
func (o *ownershipState) RemoteOwned() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.holder == "remote_viewer"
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

type completedAction struct {
	at      time.Time
	tokenID string
}

type actionRegistry struct {
	mu        sync.Mutex
	active    map[string]*activeAction
	completed map[string]completedAction
	now       func() time.Time
}

func newActionRegistry(now func() time.Time) *actionRegistry {
	return &actionRegistry{active: map[string]*activeAction{}, completed: map[string]completedAction{}, now: now}
}

// register binds one request_id to an action. Reusing a request_id while it is
// active (or still actionable after finishing) is rejected instead of silently
// overwriting the registry entry.
func (r *actionRegistry) register(action *activeAction) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, entry := range r.completed {
		if r.now().Sub(entry.at) > 10*time.Minute {
			delete(r.completed, id)
		}
	}
	if _, exists := r.active[action.ID]; exists {
		return false
	}
	if _, exists := r.completed[action.ID]; exists {
		return false
	}
	r.active[action.ID] = action
	return true
}

func (r *actionRegistry) finish(action *activeAction) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.active[action.ID]; ok && current == action {
		delete(r.active, action.ID)
		r.completed[action.ID] = completedAction{at: r.now(), tokenID: action.TokenID}
	}
}

// discard removes an action that finished before producing a receipt (for
// example a pre-injection input_denied). It must not reserve the request_id:
// the caller may retry the same action id.
func (r *actionRegistry) discard(action *activeAction) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.active[action.ID]; ok && current == action {
		delete(r.active, action.ID)
	}
}

type cancelStatus int

const (
	cancelUnknown cancelStatus = iota
	cancelActive
	cancelFinished
	cancelForbidden
)

// cancel requests cancellation for one action. A different token can neither
// cancel nor learn about another token's action.
func (r *actionRegistry) cancel(id, tokenID, reason string) cancelStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	if action, ok := r.active[id]; ok {
		if action.TokenID != tokenID {
			return cancelForbidden
		}
		action.Cancel(reason)
		return cancelActive
	}
	if entry, ok := r.completed[id]; ok {
		if entry.tokenID != tokenID {
			return cancelForbidden
		}
		return cancelFinished
	}
	return cancelUnknown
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
