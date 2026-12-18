package auth

import (
	"errors"
	"strings"
)

// CU token scopes frozen by the contract.
const (
	ScopeObserve      = "cu.observe"
	ScopeAct          = "cu.act"
	ScopeEvents       = "cu.events"
	ScopeProfileRead  = "cu.profile.read"
	ScopeProfileWrite = "cu.profile.write"
)

// AllScopes lists the five default pairing scopes in contract order.
var AllScopes = []string{ScopeObserve, ScopeAct, ScopeEvents, ScopeProfileRead, ScopeProfileWrite}

// ValidScope reports whether value is a known CU scope.
func ValidScope(value string) bool {
	for _, scope := range AllScopes {
		if scope == value {
			return true
		}
	}
	return false
}

// NormalizeScopes validates and de-duplicates a scope list, preserving order.
func NormalizeScopes(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		scope := strings.TrimSpace(value)
		if scope == "" {
			return nil, errors.New("scope must be a non-empty string")
		}
		if !ValidScope(scope) {
			return nil, errors.New("unknown scope " + scope)
		}
		if seen[scope] {
			continue
		}
		seen[scope] = true
		out = append(out, scope)
	}
	if len(out) == 0 {
		return nil, errors.New("at least one scope is required")
	}
	return out, nil
}

// HasScope reports whether scopes contains scope.
func HasScope(scopes []string, scope string) bool {
	for _, value := range scopes {
		if value == scope {
			return true
		}
	}
	return false
}

// HasAnyScope reports whether scopes contains one of wanted.
func HasAnyScope(scopes []string, wanted ...string) bool {
	for _, value := range wanted {
		if HasScope(scopes, value) {
			return true
		}
	}
	return false
}
