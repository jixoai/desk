//go:build !windows

package desktop

// SetDPIAwareness is a no-op on platforms without Windows DPI virtualization.
func SetDPIAwareness() error { return nil }

// DPIAwareness reports 0 on non-Windows platforms.
func DPIAwareness() (int, error) { return 0, nil }
