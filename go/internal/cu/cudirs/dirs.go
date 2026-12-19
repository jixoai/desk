// Package cudirs resolves the user-level directories used by desk-cu.
//
// The paths mirror the desk agent (packages/agent/src/paths.ts): configuration
// lives under XDG_CONFIG_HOME/fde2e-desk and mutable state under
// XDG_STATE_HOME/fde2e-desk. On Windows XDG variables are normally unset and
// the fallbacks under the user home are used.
package cudirs

import (
	"os"
	"path/filepath"
	"strings"
)

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", err
	}
	return home, nil
}

func xdgDir(kind string, env string, fallback ...string) (string, error) {
	if value := strings.TrimSpace(os.Getenv(env)); value != "" {
		return filepath.Join(value, "fde2e-desk"), nil
	}
	home, err := homeDir()
	if err != nil {
		return "", err
	}
	parts := append([]string{home}, fallback...)
	return filepath.Join(parts...), nil
}

// StateDir is <XDG_STATE_HOME|~/.local/state>/fde2e-desk.
func StateDir() (string, error) {
	return xdgDir("state", "XDG_STATE_HOME", ".local", "state")
}

// ConfigDir is <XDG_CONFIG_HOME|~/.config>/fde2e-desk.
func ConfigDir() (string, error) {
	return xdgDir("config", "XDG_CONFIG_HOME", ".config")
}

// CUStateDir is the CU subtree of the desk state directory.
func CUStateDir(stateDir string) string { return filepath.Join(stateDir, "cu") }

// CUConfigDir is the CU subtree of the desk config directory.
func CUConfigDir(configDir string) string { return filepath.Join(configDir, "cu") }

// EndpointPath is the discovery file inside the CU state directory.
func EndpointPath(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "endpoint.json")
}

// ProfilePath is the Profile document/history store.
func ProfilePath(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "profiles.json")
}

// IdempotencyPath is the persistent idempotency cache.
func IdempotencyPath(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "idempotency.json")
}

// ControlPath is the local-user stop/resume control file. It has no HTTP
// counterpart: only a process with filesystem access to the user's secure
// state directory can write it.
func ControlPath(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "control.json")
}

// RemoteOwnerPath is the remote viewer input claim. desk-rtc writes it while a
// viewer holds control and desk-cu reads it to arbitrate AI input ownership.
// Like ControlPath it is a private sibling under <stateDir>/cu/ with no HTTP
// surface.
func RemoteOwnerPath(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "remote-viewer.json")
}

// FramesDir holds observation frames in later slices.
func FramesDir(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "frames")
}

// MacrosDir holds the parameterized macro store.
func MacrosDir(stateDir string) string {
	return filepath.Join(CUStateDir(stateDir), "macros")
}

// MacrosPath is the macro store document inside the macros directory.
func MacrosPath(stateDir string) string {
	return filepath.Join(MacrosDir(stateDir), "macros.json")
}

// AuthPath is the local auth store (token digests and pairing codes).
func AuthPath(configDir string) string {
	return filepath.Join(CUConfigDir(configDir), "auth.json")
}
