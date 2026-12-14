package bridge

import (
	"testing"

	"github.com/jixoai/desk/go/internal/engine"
)

func TestInstallEngineConnRejectsOwnershipModeChangedDuringDial(t *testing.T) {
	session := &Session{wantInput: true}
	staleSpectator := &engine.Client{}
	if session.installEngineConn(staleSpectator, false) {
		t.Fatal("spectator dial completed after input was claimed; connection must be discarded")
	}
	if session.engineConn != nil {
		t.Fatal("stale spectator connection was installed")
	}

	owner := &engine.Client{}
	if !session.installEngineConn(owner, true) {
		t.Fatal("owner connection matching the current mode was rejected")
	}
	if session.engineConn != owner {
		t.Fatal("current owner connection was not installed")
	}
}
