package bridge

import (
	"net"
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestIsPublicIP(t *testing.T) {
	public := []string{"8.8.8.8", "1.1.1.1", "203.0.113.7"}
	for _, raw := range public {
		if !isPublicIP(net.ParseIP(raw)) {
			t.Errorf("%s should be public", raw)
		}
	}
	private := []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "172.31.255.254", "192.168.31.162", "169.254.1.1", "100.64.0.1", "0.0.0.0"}
	for _, raw := range private {
		if isPublicIP(net.ParseIP(raw)) {
			t.Errorf("%s should not be public", raw)
		}
	}
	if isPublicIP(net.ParseIP("172.32.0.1")) == false {
		t.Error("172.32.0.1 is outside 172.16/12 and should be public")
	}
}

func TestHasStunServer(t *testing.T) {
	if hasStunServer([]webrtc.ICEServer{{URLs: []string{"stun:stun.l.google.com:19302"}}}) == false {
		t.Error("STUN should be detected")
	}
	if hasStunServer([]webrtc.ICEServer{{URLs: []string{"turn:turn.example.com"}}}) {
		t.Error("TURN alone is not STUN")
	}
}

func TestHasTurnServer(t *testing.T) {
	if hasTurnServer(nil) {
		t.Error("no servers means no TURN")
	}
	if hasTurnServer([]webrtc.ICEServer{{URLs: []string{"stun:stun.example.com"}}}) {
		t.Error("STUN alone is not a relay")
	}
	if !hasTurnServer([]webrtc.ICEServer{{URLs: []string{"turn:turn.example.com"}}}) {
		t.Error("TURN should be detected")
	}
}
