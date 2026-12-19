package service

import (
	"fmt"
	"sync"
	"time"
)

// ownershipState is the machine-level input mutex. Holders are "none",
// "remote_viewer" or "ai:<token_id>:<generation>".
//
// aiHolder is the unique identity of the AI action that currently owns an input
// slot. It survives remote preemption: while a preempted action is still
// cleaning up, a new AI action must not be able to acquire (and then race the
// old action's ReleaseAll). ReleaseAI only clears the exact generation it
// acquired, so a stale cleanup can never clear a newer action.
type ownershipState struct {
	mu         sync.Mutex
	holder     string
	aiHolder   string
	generation uint64
	takeover   bool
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
	if o.holder == "remote_viewer" {
		return "", inputDeniedOwnership("remote")
	}
	if o.aiHolder != "" {
		// A preempted AI action is still active/cleaning up. Its ReleaseAll
		// could race this request, so keep the AI slot occupied.
		return "", inputDeniedOwnership("ai")
	}
	if o.holder != "" && o.holder != "none" {
		// Legacy/unknown holder: fail closed instead of overwriting it.
		return "", inputDeniedOwnership("ai")
	}
	o.generation++
	holder := fmt.Sprintf("ai:%s:%d", tokenID, o.generation)
	o.holder = holder
	o.aiHolder = holder
	return holder, nil
}

// ReleaseAI releases the exact AI action generation it acquired. A preempted
// action (holder replaced by remote_viewer or restored later) only clears the
// AI slot; it never touches the holder another actor owns.
func (o *ownershipState) ReleaseAI(holder string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.aiHolder != holder {
		return
	}
	o.aiHolder = ""
	if o.holder == holder {
		o.holder = "none"
	}
}

// HasAIOwner reports whether any AI action is still active, including one that
// was preempted by a remote viewer and is cleaning up.
func (o *ownershipState) HasAIOwner() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.aiHolder != ""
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
// A remote claim preempts a running AI action by replacing the holder, but it
// keeps aiHolder set. That blocks a new AI action until the preempted action
// finishes its cleanup, so the new action cannot race the old ReleaseAll. It
// returns true when this call changed the holder, which drives the one-shot
// user_takeover event.
func (o *ownershipState) AcquireRemote() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder == "remote_viewer" {
		return false
	}
	o.holder = "remote_viewer"
	return true
}

// ReleaseRemote gives the remote viewer's ownership back. If a preempted AI
// action is still active, its holder is restored so new AI requests remain
// denied with ownership "ai" until that exact action releases. Otherwise the
// holder returns to none. The local takeover latch is untouched.
func (o *ownershipState) ReleaseRemote() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.holder != "remote_viewer" {
		return false
	}
	if o.aiHolder != "" {
		o.holder = o.aiHolder
	} else {
		o.holder = "none"
	}
	return true
}

// RemoteOwned reports whether the remote viewer holds input.
func (o *ownershipState) RemoteOwned() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.holder == "remote_viewer"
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
