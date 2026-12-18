package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/idempotency"
	"github.com/jixoai/desk/go/internal/cu/profile"
)

func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request, rest string) {
	switch {
	case rest == "profiles":
		s.handleProfileDocument(w, r)
	case rest == "profiles/history":
		s.handleProfileHistory(w, r)
	case strings.HasPrefix(rest, "profiles/history/"):
		s.handleProfileHistoryEntry(w, r, strings.TrimPrefix(rest, "profiles/history/"))
	case rest == "profiles/examples":
		s.handleProfileExamples(w, r)
	case rest == "profiles/rollback":
		s.handleProfileRollback(w, r)
	case strings.HasPrefix(rest, "profiles/"):
		s.handleProfileItem(w, r, strings.TrimPrefix(rest, "profiles/"))
	default:
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown profile endpoint"))
	}
}

func (s *Server) requireProfileRead(w http.ResponseWriter, r *http.Request) (auth.Token, bool) {
	token, ok := s.authenticate(w, r)
	if !ok {
		return auth.Token{}, false
	}
	if failure := requireAnyScope(token, auth.ScopeProfileRead, auth.ScopeProfileWrite); failure != nil {
		writeAPIError(w, newUUID(), failure)
		return auth.Token{}, false
	}
	return token, true
}

func (s *Server) requireProfileWrite(w http.ResponseWriter, r *http.Request) (auth.Token, bool) {
	token, ok := s.authenticate(w, r)
	if !ok {
		return auth.Token{}, false
	}
	if failure := requireScope(token, auth.ScopeProfileWrite); failure != nil {
		writeAPIError(w, newUUID(), failure)
		return auth.Token{}, false
	}
	return token, true
}

func (s *Server) reloadProfiles(w http.ResponseWriter) bool {
	if _, _, err := s.profiles.Reload(); err != nil {
		writeAPIError(w, newUUID(), internalError("the profile store is unreadable"))
		return false
	}
	return true
}

func (s *Server) handleProfileDocument(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	if _, ok := s.requireProfileRead(w, r); !ok {
		return
	}
	if !s.reloadProfiles(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "document": s.profiles.Current()})
}

func (s *Server) handleProfileItem(w http.ResponseWriter, r *http.Request, id string) {
	if id == "" {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "profile_not_found", "profile not found"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.handleGetProfile(w, r, id)
	case http.MethodPut:
		s.handlePutProfile(w, r, id)
	case http.MethodDelete:
		s.handleDeleteProfile(w, r, id)
	default:
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
	}
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request, id string) {
	if _, ok := s.requireProfileRead(w, r); !ok {
		return
	}
	if !s.reloadProfiles(w) {
		return
	}
	if id == "default" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "profile": s.profiles.Current().Default})
		return
	}
	app, exists := s.profiles.GetApp(id)
	if !exists {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "profile_not_found", "profile not found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "profile": app})
}

func (s *Server) handleProfileExamples(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	if _, ok := s.requireProfileRead(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "examples": profile.Examples()})
}

func (s *Server) handleProfileHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	if _, ok := s.requireProfileRead(w, r); !ok {
		return
	}
	if !s.reloadProfiles(w) {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeAPIError(w, newUUID(), invalidArgument("limit must be an integer >= 1"))
			return
		}
		limit = parsed
	}
	if limit > 200 {
		limit = 200
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"revisions": historySummaries(s.profiles.History(), limit),
	})
}

func (s *Server) handleProfileHistoryEntry(w http.ResponseWriter, r *http.Request, rawRevision string) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	if _, ok := s.requireProfileRead(w, r); !ok {
		return
	}
	if !s.reloadProfiles(w) {
		return
	}
	revisionNumber, err := strconv.Atoi(rawRevision)
	if err != nil || revisionNumber < 0 {
		writeAPIError(w, newUUID(), invalidArgument("revision must be a non-negative integer"))
		return
	}
	history := s.profiles.History()
	index := -1
	for candidate := range history {
		if history[candidate].Revision == revisionNumber {
			index = candidate
			break
		}
	}
	if index < 0 {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "revision_not_found", "revision is not in the retained history"))
		return
	}
	entry := history[index]
	changed := []string{}
	baseline := index == 0
	if !baseline {
		changed = profile.DiffChangedIDs(history[index-1].Document, entry.Document)
	}
	payload := map[string]any{
		"ok":         true,
		"revision":   entry.Revision,
		"savedAt":    entry.SavedAt,
		"savedBy":    entry.SavedBy,
		"changedIds": changed,
		"baseline":   baseline,
		"document":   entry.Document,
	}
	if entry.Note != "" {
		payload["note"] = entry.Note
	}
	writeJSON(w, http.StatusOK, payload)
}

func historySummaries(history []profile.Revision, limit int) []map[string]any {
	if limit > len(history) {
		limit = len(history)
	}
	window := history[len(history)-limit:]
	summaries := make([]map[string]any, 0, len(window))
	for index, entry := range window {
		baseline := index == 0
		changed := []string{}
		if !baseline {
			changed = profile.DiffChangedIDs(window[index-1].Document, entry.Document)
		}
		summary := map[string]any{
			"revision":   entry.Revision,
			"savedAt":    entry.SavedAt,
			"savedBy":    entry.SavedBy,
			"changedIds": changed,
		}
		if baseline {
			summary["baseline"] = true
		}
		if entry.Note != "" {
			summary["note"] = entry.Note
		}
		summaries = append(summaries, summary)
	}
	return summaries
}

// mutation tracks one non-replayed request.
type mutation struct {
	token     auth.Token
	key       string
	requestID string
}

func (s *Server) beginMutation(w http.ResponseWriter, r *http.Request, token auth.Token, body *decodedBody, requestIDValue string) (*mutation, bool) {
	key, failure := stringField(body.Fields, "idempotency_key", true)
	key = strings.TrimSpace(key)
	if failure != nil || !idempotency.ValidIdempotencyKey(key) {
		writeAPIError(w, requestIDValue, invalidArgument("idempotency_key must be 8..128 characters"))
		return nil, false
	}
	hash, err := idempotency.HashBody(body.Fields)
	if err != nil {
		writeAPIError(w, requestIDValue, invalidArgument("request body cannot be hashed: "+err.Error()))
		return nil, false
	}
	decision, err := s.idem.Begin(token.ID, key, requestIDValue, hash)
	if err != nil {
		writeAPIError(w, requestIDValue, storeUnavailable())
		return nil, false
	}
	switch decision.Kind {
	case idempotency.BeginInProgress:
		writeAPIError(w, requestIDValue, newAPIError(http.StatusConflict, "idempotency_in_progress",
			"the same idempotency_key is still executing"))
		return nil, false
	case idempotency.BeginConflict:
		writeAPIError(w, requestIDValue, newAPIError(http.StatusConflict, "idempotency_conflict",
			"the idempotency_key was already used with a different request body"))
		return nil, false
	case idempotency.BeginReplay:
		writeRawJSON(w, decision.Entry.HTTPStatus, idempotency.WithReplayFlag(decision.Entry.Response))
		return nil, false
	}
	return &mutation{token: token, key: key, requestID: requestIDValue}, true
}

func (s *Server) abortMutation(w http.ResponseWriter, requestIDValue string, m *mutation, failure *apiError) {
	_ = s.idem.Abort(m.token.ID, m.key)
	writeAPIError(w, requestIDValue, failure)
}

func (s *Server) completeMutation(w http.ResponseWriter, m *mutation, status int, payload any, profileIDs []string) {
	body, err := json.Marshal(payload)
	if err != nil {
		writeAPIError(w, m.requestID, internalError("could not encode the response"))
		return
	}
	if err := s.idem.Complete(m.token.ID, m.key, status, body, profileIDs); err != nil {
		// The action already happened; denying success would invite a duplicate.
		s.logger.Error("idempotency receipt could not be stored", "err", err)
	}
	writeRawJSON(w, status, body)
}

func (s *Server) handlePutProfile(w http.ResponseWriter, r *http.Request, id string) {
	token, ok := s.requireProfileWrite(w, r)
	if !ok {
		return
	}
	if profile.RouteReservedIDs[id] {
		writeAPIError(w, newUUID(), invalidArgument("this profile id is reserved by the HTTP router"))
		return
	}
	if id != "default" && !profile.ValidAppID(id) {
		writeAPIError(w, newUUID(), invalidArgument("profile id is invalid"))
		return
	}
	body, failure := decodeBody(w, r, []string{"expected_revision", "updated_by", "note", "mode", "idempotency_key", "profile", "request_id"})
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	requestIDValue, failure := requestID(body.Fields, false)
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	if !s.reloadProfiles(w) {
		return
	}

	expected, _, failure := intField(body.Fields, "expected_revision", true, 0)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	updatedBy, failure := stringField(body.Fields, "updated_by", true)
	if failure != nil || strings.TrimSpace(updatedBy) == "" {
		writeAPIError(w, requestIDValue, invalidArgument("updated_by must be a non-empty string"))
		return
	}
	note, failure := stringField(body.Fields, "note", false)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	if strings.TrimSpace(note) == "" {
		note = ""
	}
	mode, failure := stringField(body.Fields, "mode", false)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	ensure := false
	switch mode {
	case "", "apply":
	case "ensure":
		ensure = true
	default:
		writeAPIError(w, requestIDValue, invalidArgument(`mode must be "apply" or "ensure"`))
		return
	}
	rawProfile, failure := objectField(body.Fields, "profile")
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}

	m, proceed := s.beginMutation(w, r, token, body, requestIDValue)
	if !proceed {
		return
	}

	var payload map[string]any
	var changedIDs []string
	receiptProfiles := []string{id}
	if id == "default" {
		draft, err := profile.ParseDefaultDraft(rawProfile)
		if err != nil {
			s.abortMutation(w, requestIDValue, m, profileError(err))
			return
		}
		stored, revision, changed, err := s.profiles.UpsertDefault(draft, expected, updatedBy, note, ensure)
		if err != nil {
			s.abortMutation(w, requestIDValue, m, profileError(err))
			return
		}
		if changed {
			changedIDs = []string{"default"}
		}
		payload = map[string]any{
			"ok":       true,
			"changed":  changed,
			"revision": revision,
			"profile":  stored,
		}
	} else {
		draft, err := profile.ParseAppDraft(rawProfile)
		if err != nil {
			s.abortMutation(w, requestIDValue, m, profileError(err))
			return
		}
		if draft.ID != id {
			s.abortMutation(w, requestIDValue, m, invalidArgument("profile.id must equal the path id"))
			return
		}
		stored, revision, changed, err := s.profiles.UpsertApp(draft, expected, updatedBy, note, ensure)
		if err != nil {
			s.abortMutation(w, requestIDValue, m, profileError(err))
			return
		}
		if changed {
			changedIDs = []string{id}
		}
		payload = map[string]any{
			"ok":       true,
			"changed":  changed,
			"revision": revision,
			"profile":  stored,
		}
	}

	for _, changedID := range changedIDs {
		_ = s.idem.InvalidateProfile(token.ID, changedID, m.key)
	}
	s.completeMutation(w, m, http.StatusOK, payload, receiptProfiles)
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request, id string) {
	token, ok := s.requireProfileWrite(w, r)
	if !ok {
		return
	}
	if id == "default" {
		writeAPIError(w, newUUID(), invalidArgument("the default profile cannot be deleted"))
		return
	}
	if profile.RouteReservedIDs[id] || !profile.ValidAppID(id) {
		writeAPIError(w, newUUID(), invalidArgument("profile id is invalid or reserved"))
		return
	}
	body, failure := decodeBody(w, r, []string{"expected_revision", "updated_by", "note", "idempotency_key", "request_id"})
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	requestIDValue, failure := requestID(body.Fields, false)
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	if !s.reloadProfiles(w) {
		return
	}
	expected, _, failure := intField(body.Fields, "expected_revision", true, 0)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	updatedBy, failure := stringField(body.Fields, "updated_by", true)
	if failure != nil || strings.TrimSpace(updatedBy) == "" {
		writeAPIError(w, requestIDValue, invalidArgument("updated_by must be a non-empty string"))
		return
	}
	note, failure := stringField(body.Fields, "note", false)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}

	m, proceed := s.beginMutation(w, r, token, body, requestIDValue)
	if !proceed {
		return
	}
	deleted, revision, err := s.profiles.RemoveApp(id, expected, updatedBy, note)
	if err != nil {
		s.abortMutation(w, requestIDValue, m, profileError(err))
		return
	}
	_ = s.idem.InvalidateProfile(token.ID, id, m.key)
	payload := map[string]any{
		"ok":       true,
		"changed":  true,
		"revision": revision,
		"deleted":  deleted,
	}
	s.completeMutation(w, m, http.StatusOK, payload, []string{id})
}

func (s *Server) handleProfileRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.requireProfileWrite(w, r)
	if !ok {
		return
	}
	body, failure := decodeBody(w, r, []string{"expected_revision", "target_revision", "updated_by", "note", "idempotency_key", "request_id"})
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	requestIDValue, failure := requestID(body.Fields, false)
	if failure != nil {
		writeAPIError(w, newUUID(), failure)
		return
	}
	if !s.reloadProfiles(w) {
		return
	}
	expected, _, failure := intField(body.Fields, "expected_revision", true, 0)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	target, _, failure := intField(body.Fields, "target_revision", true, 0)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	updatedBy, failure := stringField(body.Fields, "updated_by", true)
	if failure != nil || strings.TrimSpace(updatedBy) == "" {
		writeAPIError(w, requestIDValue, invalidArgument("updated_by must be a non-empty string"))
		return
	}
	note, failure := stringField(body.Fields, "note", false)
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}

	m, proceed := s.beginMutation(w, r, token, body, requestIDValue)
	if !proceed {
		return
	}
	document, changedIDs, err := s.profiles.Rollback(target, expected, updatedBy, note)
	if err != nil {
		s.abortMutation(w, requestIDValue, m, profileError(err))
		return
	}
	for _, changedID := range changedIDs {
		_ = s.idem.InvalidateProfile(token.ID, changedID, m.key)
	}
	payload := map[string]any{
		"ok":              true,
		"changed":         true,
		"revision":        document.Revision,
		"target_revision": target,
		"changed_ids":     changedIDs,
		"document":        document,
	}
	s.completeMutation(w, m, http.StatusOK, payload, changedIDs)
}

func profileError(err error) *apiError {
	var validation *profile.ValidationError
	if errors.As(err, &validation) {
		failure := newAPIError(http.StatusBadRequest, "invalid_profile", "the profile document failed schema validation")
		failure.Details["issues"] = validation.Issues
		return failure
	}
	var conflict *profile.RevisionConflictError
	if errors.As(err, &conflict) {
		failure := newAPIError(http.StatusConflict, "revision_conflict", "expected_revision is stale; reload the document and retry")
		failure.Details["actual_revision"] = conflict.Actual
		return failure
	}
	var notFound *profile.ProfileNotFoundError
	if errors.As(err, &notFound) {
		return newAPIError(http.StatusNotFound, "profile_not_found", "profile not found")
	}
	var revisionNotFound *profile.RevisionNotFoundError
	if errors.As(err, &revisionNotFound) {
		failure := newAPIError(http.StatusNotFound, "revision_not_found", "the target revision is not retained")
		failure.Details["target_revision"] = revisionNotFound.Revision
		return failure
	}
	var tooManyTasks *profile.TooManyTasksError
	if errors.As(err, &tooManyTasks) {
		failure := newAPIError(http.StatusConflict, "too_many_tasks", "too many active task pins")
		failure.Details["limit"] = tooManyTasks.Limit
		return failure
	}
	return internalError("profile operation failed")
}
