package main

import (
	"path/filepath"
	"testing"

	"github.com/pion/webrtc/v4"

	"github.com/jixoai/desk/go/internal/cu/cudirs"
)

func envWithStateDir(value string) func(string) string {
	return func(key string) string {
		if key == "DESK_CU_STATE_DIR" {
			return value
		}
		return ""
	}
}

func TestResolveStateDirPrecedence(t *testing.T) {
	explicit, err := resolveStateDir("C:/explicit-state", envWithStateDir("C:/env-state"))
	if err != nil {
		t.Fatal(err)
	}
	if explicit != "C:/explicit-state" {
		t.Fatalf("explicit state dir = %q", explicit)
	}

	fromEnv, err := resolveStateDir("  ", envWithStateDir("C:/env-state"))
	if err != nil {
		t.Fatal(err)
	}
	if fromEnv != "C:/env-state" {
		t.Fatalf("env state dir = %q", fromEnv)
	}

	fallback, err := resolveStateDir("", envWithStateDir(""))
	if err != nil {
		t.Fatal(err)
	}
	want, err := cudirs.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(fallback) != filepath.Clean(want) {
		t.Fatalf("fallback state dir = %q, want %q", fallback, want)
	}
}

func TestBuildICEServersAddsTURNCredentials(t *testing.T) {
	servers, err := buildICEServers(
		[]string{"stun:stun.example.test:3478", "turns:turn.example.test:5349"},
		"desk-user", "desk-secret", "",
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 2 {
		t.Fatalf("got %d ICE servers, want 2", len(servers))
	}
	if servers[0].Username != "" || servers[0].Credential != nil {
		t.Fatalf("STUN server unexpectedly received credentials: %+v", servers[0])
	}
	if servers[1].Username != "desk-user" || servers[1].Credential != "desk-secret" {
		t.Fatalf("TURN credentials not applied: %+v", servers[1])
	}
	if servers[1].CredentialType != webrtc.ICECredentialTypePassword {
		t.Fatalf("credential type = %v, want password", servers[1].CredentialType)
	}
}

func TestBuildICEServersRejectsIncompleteTURNCredentials(t *testing.T) {
	for _, test := range []struct {
		username   string
		credential string
	}{
		{username: "desk-user"},
		{credential: "desk-secret"},
	} {
		if _, err := buildICEServers([]string{"turn:turn.example.test:3478"}, test.username, test.credential, ""); err == nil {
			t.Fatalf("buildICEServers(%q, %q) unexpectedly accepted incomplete credentials", test.username, test.credential)
		}
	}
}

func TestBuildICEServersAllowsSTUNWithoutCredentials(t *testing.T) {
	servers, err := buildICEServers([]string{"stun:stun.example.test:3478"}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].URLs[0] != "stun:stun.example.test:3478" {
		t.Fatalf("unexpected STUN configuration: %+v", servers)
	}
}

func TestBuildICEServersAllowsCoturnSharedSecret(t *testing.T) {
	servers, err := buildICEServers([]string{"turn:turn.example.test:3480?transport=udp"}, "desk-device", "", "shared-secret")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].Username != "" || servers[0].Credential != nil {
		t.Fatalf("shared-secret TURN should be populated dynamically: %+v", servers)
	}
	if _, err := buildICEServers([]string{"turn:turn.example.test:3480"}, "", "", "shared-secret"); err == nil {
		t.Fatal("shared-secret TURN without a username prefix was accepted")
	}
}
