//go:build windows

package desktop

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDpiAwareness        = shcore.NewProc("SetProcessDpiAwareness")
	procGetProcessDpiAwareness        = shcore.NewProc("GetProcessDpiAwareness")
)

const (
	dpiAwarenessPerMonitor   = 2
	perMonitorAwareV2Context = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
)

// SetDPIAwareness makes the process per-monitor DPI aware before any window,
// monitor or capture API is used. Without it, GetSystemMetrics/DWM report
// virtualized 96-DPI coordinates and capture bounds no longer match physical
// pixels. It fails closed when the process cannot be made per-monitor aware.
func SetDPIAwareness() error {
	if current, err := DPIAwareness(); err == nil && current == dpiAwarenessPerMonitor {
		return nil
	}

	var lastErr error
	if err := procSetProcessDpiAwarenessContext.Find(); err == nil {
		result, _, callErr := procSetProcessDpiAwarenessContext.Call(perMonitorAwareV2Context)
		if result != 0 {
			return nil
		}
		lastErr = callErr
	}

	if current, err := DPIAwareness(); err == nil && current == dpiAwarenessPerMonitor {
		return nil
	}

	if err := procSetProcessDpiAwareness.Find(); err == nil {
		result, _, callErr := procSetProcessDpiAwareness.Call(dpiAwarenessPerMonitor)
		if result == 0 {
			if current, currentErr := DPIAwareness(); currentErr == nil && current == dpiAwarenessPerMonitor {
				return nil
			}
			if callErr != nil && callErr != syscall.Errno(0) {
				lastErr = callErr
			}
		} else {
			return nil
		}
	}
	if lastErr == nil || lastErr == syscall.Errno(0) {
		lastErr = fmt.Errorf("SetProcessDpiAwarenessContext and SetProcessDpiAwareness are unavailable")
	}
	return fmt.Errorf("desk: cannot enable per-monitor DPI awareness: %w", lastErr)
}

// DPIAwareness reports the process DPI awareness: 0 unaware, 1 system,
// 2 per-monitor.
func DPIAwareness() (int, error) {
	if err := procGetProcessDpiAwareness.Find(); err != nil {
		return 0, fmt.Errorf("desk: GetProcessDpiAwareness unavailable: %w", err)
	}
	var value uint32
	result, _, callErr := procGetProcessDpiAwareness.Call(0, uintptr(unsafe.Pointer(&value)))
	if result != 0 {
		return 0, fmt.Errorf("desk: GetProcessDpiAwareness: %w", callErr)
	}
	return int(value), nil
}
