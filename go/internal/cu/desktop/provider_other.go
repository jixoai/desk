//go:build !windows

package desktop

import (
	"context"
	"time"
)

type unsupportedProvider struct{}

func newProvider() Provider { return unsupportedProvider{} }

func (unsupportedProvider) Available() bool { return false }
func (unsupportedProvider) Foreground() (Window, error) {
	return Window{}, ErrUnsupported
}
func (unsupportedProvider) WindowByID(uint64) (Window, error) { return Window{}, ErrUnsupported }
func (unsupportedProvider) WindowsByPID(uint32) ([]Window, error) {
	return nil, ErrUnsupported
}
func (unsupportedProvider) TopLevelWindows() ([]Window, error) { return nil, ErrUnsupported }
func (unsupportedProvider) Monitors() ([]Monitor, error)       { return nil, ErrUnsupported }
func (unsupportedProvider) MonitorForWindow(uint64) (string, error) {
	return "", ErrUnsupported
}
func (unsupportedProvider) VirtualBounds() Rect { return Rect{} }
func (unsupportedProvider) Capture(Rect, CaptureOptions) (Image, error) {
	return Image{}, ErrUnsupported
}
func (unsupportedProvider) IsForeground(uint64) bool { return false }
func (unsupportedProvider) Activate(uint64) (bool, error) {
	return false, ErrUnsupported
}

type unsupportedInput struct{}

func newInput() InputBackend { return unsupportedInput{} }

func (unsupportedInput) Available() bool { return false }
func (unsupportedInput) Click(Point, string, int) error {
	return ErrUnsupported
}
func (unsupportedInput) TypeText(context.Context, string) error { return ErrUnsupported }
func (unsupportedInput) Press([]string) error                   { return ErrUnsupported }
func (unsupportedInput) Hotkey([]string) error                  { return ErrUnsupported }
func (unsupportedInput) Scroll(Point, string, int) error {
	return ErrUnsupported
}
func (unsupportedInput) Drag(context.Context, Point, Point, time.Duration) error {
	return ErrUnsupported
}
func (unsupportedInput) ReleaseAll() error { return ErrUnsupported }

type unsupportedMonitor struct{}

func newInputMonitor() InputMonitor { return unsupportedMonitor{} }

func (unsupportedMonitor) Subscribe(func()) (func(), error) {
	return func() {}, ErrUnsupported
}
