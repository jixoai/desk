package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logger.Error("panic serving CU request", "path", r.URL.Path, "panic", fmt.Sprint(recovered))
			writeAPIError(w, newUUID(), internalError("internal error"))
		}
	}()

	w.Header().Set("Desk-CU-Contract", strconv.Itoa(ContractVersion))

	if !s.validHost(r) {
		writeAPIError(w, newUUID(), newAPIError(http.StatusForbidden, "permission_denied",
			"request Host is not the loopback CU endpoint"))
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		normalized, allowed := s.originAllowed(origin)
		if !allowed {
			writeAPIError(w, newUUID(), newAPIError(http.StatusForbidden, "permission_denied",
				"browser origins are rejected unless DESK_CU_ALLOW_ORIGIN lists this loopback origin"))
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", normalized)
		w.Header().Set("Vary", "Origin")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Desk-CU-Contract, Last-Event-ID")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if contract := strings.TrimSpace(r.Header.Get("Desk-CU-Contract")); contract != "" && contract != strconv.Itoa(ContractVersion) {
		writeAPIError(w, newUUID(), newAPIError(http.StatusBadRequest, "contract_version_unsupported",
			"Desk-CU-Contract must be 1"))
		return
	}

	path := r.URL.Path
	if path == "/cu/v1/health" {
		if r.Method != http.MethodGet {
			writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
			return
		}
		s.handleHealth(w)
		return
	}
	if !strings.HasPrefix(path, "/cu/v1/") {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown endpoint"))
		return
	}
	rest := strings.TrimPrefix(path, "/cu/v1/")

	switch {
	case rest == "pair/claim":
		s.handlePairClaim(w, r)
	case rest == "auth/rotate":
		s.handleAuthRotate(w, r)
	case rest == "auth/revoke":
		s.handleAuthRevoke(w, r)
	case rest == "meta":
		s.handleMeta(w, r)
	case rest == "events":
		if r.Method != http.MethodGet {
			writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
			return
		}
		token, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		if failure := requireScope(token, auth.ScopeEvents); failure != nil {
			writeAPIError(w, newUUID(), failure)
			return
		}
		s.handleEvents(w, r, token)
	case rest == "profiles" || strings.HasPrefix(rest, "profiles/"):
		s.handleProfiles(w, r, rest)
	case rest == "tasks" || strings.HasPrefix(rest, "tasks/"):
		s.handleTasks(w, r, rest)
	case rest == "observe":
		s.handleObserve(w, r)
	case rest == "act":
		s.handleAct(w, r)
	case strings.HasPrefix(rest, "act/") && strings.HasSuffix(rest, "/cancel"):
		actionID := strings.TrimSuffix(strings.TrimPrefix(rest, "act/"), "/cancel")
		if actionID == "" || strings.Contains(actionID, "/") {
			writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown endpoint"))
			return
		}
		s.handleActCancel(w, r, actionID)
	case strings.HasPrefix(rest, "snapshots/"):
		snapshotID := strings.TrimPrefix(rest, "snapshots/")
		if snapshotID == "" || strings.Contains(snapshotID, "/") {
			writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown snapshot"))
			return
		}
		s.handleSnapshotByID(w, r, snapshotID)
	case strings.HasPrefix(rest, "frames/"):
		frameID := strings.TrimPrefix(rest, "frames/")
		if frameID == "" || strings.Contains(frameID, "/") {
			writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown frame"))
			return
		}
		s.handleFrameByID(w, r, frameID)
	case rest == "snapshots" || rest == "frames":
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown endpoint"))
	default:
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "unknown endpoint"))
	}
}

func (s *Server) validHost(r *http.Request) bool {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		return false
	}
	if port != strconv.Itoa(s.port) {
		return false
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func (s *Server) originAllowed(origin string) (string, bool) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	scheme := strings.ToLower(parsed.Scheme)
	switch host {
	case "127.0.0.1", "localhost", "::1":
	default:
		return "", false
	}
	normalized := scheme + "://" + host
	if port := parsed.Port(); port != "" {
		normalized += ":" + port
	}
	return normalized, s.allowOrigins[normalized]
}

func (s *Server) remoteKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (auth.Token, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	scheme, secret, found := strings.Cut(header, " ")
	secret = strings.TrimSpace(secret)
	if !found || !strings.EqualFold(scheme, "Bearer") || secret == "" {
		if s.authRateLimited(w, r, "") {
			return auth.Token{}, false
		}
		writeAPIError(w, newUUID(), unauthenticated())
		return auth.Token{}, false
	}

	// Verify the token before consulting the failure limiter: a flood of bad
	// requests must never lock out a valid token.
	token, err := s.auth.Authenticate(secret)
	if err != nil {
		if errors.Is(err, auth.ErrUnauthenticated) {
			if s.authRateLimited(w, r, secret) {
				return auth.Token{}, false
			}
			writeAPIError(w, newUUID(), unauthenticated())
			return auth.Token{}, false
		}
		s.logger.Error("auth store read failed", "err", err)
		writeAPIError(w, newUUID(), internalError("the local auth store is unreadable"))
		return auth.Token{}, false
	}
	s.limiter.Succeed(authLimiterKey(s.remoteKey(r), secret))
	s.touchToken(token.ID)
	return token, true
}

// touchToken records token use in the background. Shutdown waits for these
// writes so a server teardown cannot race callers removing its state dir.
func (s *Server) touchToken(id string) {
	s.bgMu.Lock()
	if s.bgClosed {
		s.bgMu.Unlock()
		return
	}
	s.bg.Add(1)
	s.bgMu.Unlock()
	go func() {
		defer s.bg.Done()
		s.auth.Touch(id)
	}()
}

// authRateLimited applies the per-token failure budget. It returns true when
// the response has already been written (429 too_many_attempts).
func (s *Server) authRateLimited(w http.ResponseWriter, r *http.Request, secret string) bool {
	key := authLimiterKey(s.remoteKey(r), secret)
	if blocked, retryAfter := s.limiter.Blocked(key, s.now()); blocked {
		failure := newAPIError(http.StatusTooManyRequests, "too_many_attempts", "too many failed authentication attempts")
		failure.RetryAfter = retryAfter
		writeAPIError(w, newUUID(), failure)
		return true
	}
	s.limiter.Fail(key, s.now())
	return false
}

// authLimiterKey keys failures by the presented bearer secret so invalid
// traffic cannot consume a valid token's budget. Requests without a bearer
// fall back to the source address.
func authLimiterKey(remoteKey, secret string) string {
	if secret == "" {
		return "auth:src:" + remoteKey
	}
	digest := sha256.Sum256([]byte(secret))
	return "auth:token:" + hex.EncodeToString(digest[:])
}

func requireScope(token auth.Token, scope string) *apiError {
	if !auth.HasScope(token.Scopes, scope) {
		return permissionDenied(scope)
	}
	return nil
}

func requireAnyScope(token auth.Token, scopes ...string) *apiError {
	if !auth.HasAnyScope(token.Scopes, scopes...) {
		required := ""
		if len(scopes) > 0 {
			required = scopes[0]
		}
		return permissionDenied(required)
	}
	return nil
}

func (s *Server) handleHealth(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"contract_version": ContractVersion,
		"server_version":   s.version,
		"stopped":          s.Stopped(),
		"auth":             "required",
	})
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
		return
	}
	token, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if _, _, err := s.profiles.Reload(); err != nil {
		writeAPIError(w, newUUID(), internalError("profile store is unreadable"))
		return
	}
	observers := []string{}
	backends := []string{}
	formats := []string{}
	if s.desktop.Available() {
		observers = append(observers, "pixel")
		formats = append(formats, "jpeg", "png")
	}
	if s.cdp != nil && s.cdp.Available() {
		// Static capability advertisement only: this never opens a socket and
		// never probes a Profile that has not enabled cdp.
		observers = append(observers, "cdp")
	}
	if s.uia != nil && s.uia.Available() {
		// Static capability advertisement only: this never initializes COM and
		// never probes a Profile that has not enabled uia.
		observers = append(observers, "uia")
	}
	if s.input.Available() {
		backends = append(backends, "desk_input")
	}
	if s.desktop.Available() && s.input.Available() {
		backends = append(backends, "desk_macro")
	}
	if s.uia != nil && s.uia.ActionsAvailable() {
		// Static capability advertisement only: no COM initialization and no
		// Profile probing. The write path still requires an explicit
		// uia_pattern entry in the pinned Profile act chain.
		backends = append(backends, "uia_pattern")
	}
	if s.cdp != nil && s.cdp.ActionsAvailable() {
		// Static capability advertisement only: no socket is opened here.
		backends = append(backends, "cdp")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"contract_version": ContractVersion,
		"server_version":   s.version,
		"os": map[string]any{
			"platform": runtime.GOOS,
			"version":  osVersion(),
		},
		"capabilities": map[string]any{
			"observers":     observers,
			"backends":      backends,
			"frame_formats": formats,
		},
		"profile_revision": s.profiles.CurrentRevision(),
		"token": map[string]any{
			"id":     token.ID,
			"scopes": token.Scopes,
		},
		"stopped": s.Stopped(),
	})
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request, rest string) {
	taskID := strings.TrimPrefix(rest, "tasks/")
	taskID = strings.TrimSpace(taskID)
	if rest == "tasks" || taskID == "" || len(taskID) > 1024 {
		writeAPIError(w, newUUID(), newAPIError(http.StatusNotFound, "not_found", "task pin not found"))
		return
	}

	switch r.Method {
	case http.MethodGet:
		token, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		if failure := requireAnyScope(token, auth.ScopeAct, auth.ScopeObserve); failure != nil {
			writeAPIError(w, newUUID(), failure)
			return
		}
		pin, exists := s.profiles.TaskPin(taskID)
		if !exists {
			failure := newAPIError(http.StatusNotFound, "not_found", "task pin not found")
			failure.Details["reason"] = "task_not_pinned"
			writeAPIError(w, newUUID(), failure)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"pinned":    true,
			"task_id":   taskID,
			"pinned_at": pin.PinnedAt.UTC().Format(time.RFC3339),
			"profile": map[string]any{
				"id":                pin.ProfileID,
				"kind":              pin.Kind,
				"version":           pin.Version,
				"document_revision": pin.DocumentRevision,
				"tier":              pin.Tier,
				"specificity":       pin.Specificity,
				"observe":           pin.Observe,
				"act":               pin.Act,
				"constraints":       pin.Constraints,
				"fallback":          pin.Fallback,
			},
		})
	case http.MethodDelete:
		token, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		if failure := requireScope(token, auth.ScopeAct); failure != nil {
			writeAPIError(w, newUUID(), failure)
			return
		}
		released := s.profiles.ReleaseTask(taskID)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"released": released,
			"task_id":  taskID,
		})
	default:
		writeAPIError(w, newUUID(), invalidArgument("method not allowed"))
	}
}
