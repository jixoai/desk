package service

import (
	"net/http"
	"os"
	"runtime"
	"testing"

	"github.com/jixoai/desk/go/internal/cu/auth"
)

// TestRealDesktopObserveSmoke is opt-in because it captures the interactive
// desktop. It never injects input and uses temporary state directories.
func TestRealDesktopObserveSmoke(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("DESK_CU_DESKTOP_SMOKE") != "1" {
		t.Skip("set DESK_CU_DESKTOP_SMOKE=1 on an interactive Windows desktop")
	}
	s := startTestServer(t, nil)
	token := s.token(t, auth.ScopeObserve)
	body := map[string]any{"options": map[string]any{"frame": "file", "frame_max_edge": 640, "semantic": "none"}}
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	frame, _ := payload["frame"].(map[string]any)
	if frame["mode"] != "file" {
		t.Fatalf("frame = %+v", frame)
	}
	path, _ := frame["path"].(string)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("frame file: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("real desktop frame is empty")
	}
	monitors, _ := payload["monitors"].([]any)
	if len(monitors) == 0 {
		t.Fatal("no monitors reported")
	}
}
