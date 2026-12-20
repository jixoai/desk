package bridge

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestCoturnCredentialsUseExpiringHMACUsername(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	username, credential := coturnCredentials("shared-secret", "desk-device", now)
	wantUsername := fmt.Sprintf("%d:desk-device", now.Add(time.Hour).Unix())
	if username != wantUsername {
		t.Fatalf("username = %q, want %q", username, wantUsername)
	}
	mac := hmac.New(sha1.New, []byte("shared-secret"))
	_, _ = mac.Write([]byte(wantUsername))
	if credential != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("credential = %q, want the coturn REST HMAC", credential)
	}
}

func TestICEServersApplySharedSecretOnlyToTURN(t *testing.T) {
	server := &Server{opts: Options{
		ICEServers: []webrtc.ICEServer{
			{URLs: []string{"stun:stun.example.test:3478"}},
			{URLs: []string{"turn:turn.example.test:3480?transport=udp"}},
		},
		TURNSharedSecret: "shared-secret",
		TURNUsername:     "desk-device",
	}}
	servers := server.iceServers()
	if len(servers) != 2 {
		t.Fatalf("got %d ICE servers, want 2", len(servers))
	}
	if servers[0].Username != "" || servers[0].Credential != nil {
		t.Fatalf("STUN unexpectedly has TURN credentials: %+v", servers[0])
	}
	if !strings.HasSuffix(servers[1].Username, ":desk-device") || servers[1].Credential == nil {
		t.Fatalf("TURN credentials missing: %+v", servers[1])
	}
	if servers[1].CredentialType != webrtc.ICECredentialTypePassword {
		t.Fatalf("TURN credential type = %v, want password", servers[1].CredentialType)
	}
}
