//go:build windows

package desktop

import (
	"os"
	"testing"
)

// TestInputMonitorInstalls verifies the low-level hooks can be installed in the
// current interactive session. It does not inject or observe real input.
func TestInputMonitorInstalls(t *testing.T) {
	if os.Getenv("DESK_CU_DESKTOP_SMOKE") != "1" {
		t.Skip("set DESK_CU_DESKTOP_SMOKE=1 on an interactive Windows desktop")
	}
	monitor := NewInputMonitor()
	unsubscribe, err := monitor.Subscribe(func() {})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	unsubscribe()
}
