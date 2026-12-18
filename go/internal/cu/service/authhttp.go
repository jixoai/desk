package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
)

func (s *Server) handlePairClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	requestIDValue := newUUID()

	key := "pair:" + s.remoteKey(r)
	allowed, retryAfter := s.limiter.BeginAttempt(key, s.now())
	if !allowed {
		failure := newAPIError(http.StatusTooManyRequests, "too_many_attempts", "too many pairing attempts; wait before retrying")
		failure.RetryAfter = retryAfter
		writeAPIError(w, requestIDValue, failure)
		return
	}

	body, failure := decodeBody(w, r, []string{"code", "client", "scopes"})
	if failure != nil {
		writeAPIError(w, requestIDValue, failure)
		return
	}
	code, err := stringField(body.Fields, "code", true)
	if err != nil || strings.TrimSpace(code) == "" {
		s.limiter.Fail(key, s.now())
		writeAPIError(w, requestIDValue, invalidPairingCode())
		return
	}

	client, parseFailure := parseClaimClient(body.Fields["client"])
	if parseFailure != nil {
		writeAPIError(w, requestIDValue, parseFailure)
		return
	}

	var scopes []string
	if raw, exists := body.Fields["scopes"]; exists {
		if strings.TrimSpace(string(raw)) == "null" {
			writeAPIError(w, requestIDValue, invalidArgument("scopes must contain at least one scope"))
			return
		}
		if err := json.Unmarshal(raw, &scopes); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("scopes must be an array of scope strings"))
			return
		}
		if len(scopes) == 0 {
			writeAPIError(w, requestIDValue, invalidArgument("scopes must contain at least one scope"))
			return
		}
		if _, err := auth.NormalizeScopes(scopes); err != nil {
			writeAPIError(w, requestIDValue, invalidArgument("scopes must be known CU scopes"))
			return
		}
	}

	secret, token, claimErr := s.auth.Claim(code, client, scopes)
	if claimErr != nil {
		var scopeFailure *auth.ScopeNotAllowedError
		switch {
		case errors.As(claimErr, &scopeFailure):
			failure := permissionDenied("")
			failure.Message = "claim scopes exceed the scopes bound to the pairing code"
			failure.Details["allowed_scopes"] = scopeFailure.Allowed
			failure.Details["denied_scopes"] = scopeFailure.Denied
			writeAPIError(w, requestIDValue, failure)
		case errors.Is(claimErr, auth.ErrInvalidPairingCode):
			s.limiter.Fail(key, s.now())
			writeAPIError(w, requestIDValue, invalidPairingCode())
		default:
			s.logger.Error("pairing claim failed", "err", claimErr)
			writeAPIError(w, requestIDValue, internalError("the local auth store is unreadable"))
		}
		return
	}
	s.limiter.Succeed(key)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"token": map[string]any{
			"id":         token.ID,
			"secret":     secret,
			"scopes":     token.Scopes,
			"created_at": token.CreatedAt.UTC().Format(time.RFC3339),
		},
		"base_url": s.BaseURL(),
	})
}

func invalidPairingCode() *apiError {
	return newAPIError(http.StatusBadRequest, "invalid_pairing_code", "the pairing code is invalid, expired or already used")
}

func parseClaimClient(raw json.RawMessage) (auth.Client, *apiError) {
	if len(strings.TrimSpace(string(raw))) == 0 || strings.TrimSpace(string(raw))[0] != '{' {
		return auth.Client{}, invalidArgument("client must be an object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return auth.Client{}, invalidArgument("client must be an object")
	}
	name, failure := stringField(fields, "name", true)
	if failure != nil || strings.TrimSpace(name) == "" {
		return auth.Client{}, invalidArgument("client.name is required")
	}
	version := ""
	if rawVersion, exists := fields["version"]; exists {
		if err := json.Unmarshal(rawVersion, &version); err != nil {
			return auth.Client{}, invalidArgument("client.version must be a string")
		}
	}
	return auth.Client{Name: strings.TrimSpace(name), Version: strings.TrimSpace(version)}, nil
}

func (s *Server) handleAuthRotate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	secret, rotated, err := s.auth.Rotate(token.ID)
	if err != nil {
		if errors.Is(err, auth.ErrTokenNotFound) {
			writeAPIError(w, newUUID(), unauthenticated())
			return
		}
		s.logger.Error("token rotation failed", "err", err)
		writeAPIError(w, newUUID(), internalError("the local auth store is unreadable"))
		return
	}
	// Old token id receipts must never be replayed, and old SSE connections
	// must be closed immediately.
	_ = s.idem.ResetToken(token.ID)
	s.events.CloseToken(token.ID)
	s.logger.Info("token rotated", "old_token_id", token.ID, "token_id", rotated.ID)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"token": map[string]any{
			"id":         rotated.ID,
			"secret":     secret,
			"scopes":     rotated.Scopes,
			"created_at": rotated.CreatedAt.UTC().Format(time.RFC3339),
		},
		"base_url": s.BaseURL(),
	})
}

func (s *Server) handleAuthRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if _, err := s.auth.Revoke(token.ID); err != nil {
		if errors.Is(err, auth.ErrTokenNotFound) {
			writeAPIError(w, newUUID(), unauthenticated())
			return
		}
		s.logger.Error("token revoke failed", "err", err)
		writeAPIError(w, newUUID(), internalError("the local auth store is unreadable"))
		return
	}
	_ = s.idem.ResetToken(token.ID)
	s.events.CloseToken(token.ID)
	s.logger.Info("token revoked", "token_id", token.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": true})
}
