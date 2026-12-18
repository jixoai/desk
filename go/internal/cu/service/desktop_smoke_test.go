package service

import (
	"net/http"
	"os"
	"runtime"
	"testing"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/desktop"
)

// TestRealDesktopObserveSmoke is opt-in because it captures the interactive
// desktop. It never injects input and uses temporary state directories.
func TestRealDesktopObserveSmoke(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("DESK_CU_DESKTOP_SMOKE") != "1" {
		t.Skip("set DESK_CU_DESKTOP_SMOKE=1 on an interactive Windows desktop")
	}
	if err := desktop.SetDPIAwareness(); err != nil {
		t.Fatalf("SetDPIAwareness: %v", err)
	}
	awareness, err := desktop.DPIAwareness()
	if err != nil || awareness != 2 {
		t.Fatalf("DPI awareness = %d, %v (want per-monitor 2)", awareness, err)
	}
	provider := desktop.NewProvider()
	virtual := provider.VirtualBounds()
	monitors, err := provider.Monitors()
	if err != nil || len(monitors) == 0 {
		t.Fatalf("monitors = %+v, %v", monitors, err)
	}
	minX, minY := monitors[0].Bounds.X, monitors[0].Bounds.Y
	maxX := monitors[0].Bounds.X + monitors[0].Bounds.W
	maxY := monitors[0].Bounds.Y + monitors[0].Bounds.H
	for _, monitor := range monitors[1:] {
		if monitor.Bounds.X < minX {
			minX = monitor.Bounds.X
		}
		if monitor.Bounds.Y < minY {
			minY = monitor.Bounds.Y
		}
		if monitor.Bounds.X+monitor.Bounds.W > maxX {
			maxX = monitor.Bounds.X + monitor.Bounds.W
		}
		if monitor.Bounds.Y+monitor.Bounds.H > maxY {
			maxY = monitor.Bounds.Y + monitor.Bounds.H
		}
		if monitor.DPI < 96 || monitor.Scale != float64(monitor.DPI)/96 {
			t.Fatalf("monitor DPI/scale inconsistent: %+v", monitor)
		}
	}
	if virtual.X != minX || virtual.Y != minY || virtual.W != maxX-minX || virtual.H != maxY-minY {
		t.Fatalf("virtual bounds %+v do not match monitor union %d,%d..%d,%d", virtual, minX, minY, maxX, maxY)
	}
	t.Logf("per-monitor DPI awareness=2 virtual=%+v monitors=%+v", virtual, monitors)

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
	reported, _ := payload["monitors"].([]any)
	if len(reported) != len(monitors) {
		t.Fatalf("observe monitors = %d, direct = %d", len(reported), len(monitors))
	}
	target, _ := payload["target"].(map[string]any)
	if target["dpi"] == nil || target["dpi"] == float64(0) {
		t.Fatalf("target DPI missing: %+v", target)
	}
}
