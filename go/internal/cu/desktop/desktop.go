// Package desktop implements the Windows pixel provider and input backend used
// by the CU observe/act endpoints. It never calls a model and never probes UIA.
package desktop

import (
	"context"
	"errors"
	"time"
)

// Errors returned by the platform provider.
var (
	ErrUnsupported   = errors.New("desktop backend is not available on this platform")
	ErrUnavailable   = errors.New("desktop backend is currently unavailable")
	ErrInputDenied   = errors.New("input injection is not permitted")
	ErrFrameTooLarge = errors.New("encoded frame exceeds the 8 MiB limit")
)

// Rect is a physical-pixel rectangle in virtual-desktop coordinates.
type Rect struct {
	X int
	Y int
	W int
	H int
}

// Empty reports whether the rectangle has no area.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Point is a physical-pixel point in virtual-desktop coordinates.
type Point struct {
	X int
	Y int
}

// Window is one top-level window.
type Window struct {
	ID        uint64
	PID       uint32
	Exe       string
	Class     string
	Title     string
	Bounds    Rect
	MonitorID string
	DPI       int
	Scale     float64
	Visible   bool
}

// Monitor is one display in the virtual desktop.
type Monitor struct {
	ID      string
	Bounds  Rect
	DPI     int
	Scale   float64
	Primary bool
}

// WindowTarget is the profile-matching identity derived from a window plus
// optional app hints. It never triggers a provider probe.
type WindowTarget struct {
	Exe         string
	WindowClass string
	WindowTitle string
	URL         string
	Domain      string
}

// CaptureOptions controls one frame capture.
type CaptureOptions struct {
	Format   string // "jpeg" or "png"
	Quality  int    // 1..100 for JPEG
	MaxEdge  int    // 0 keeps the original size
	Encode   bool   // fill Encoded when true
	Verifier bool   // fill Pixels (always filled today)
}

// Image is a captured frame. Pixels is always RGBA top-down at Width/Height;
// Encoded is the optionally downscaled/encoded form used for delivery.
type Image struct {
	Bounds   Rect
	Width    int
	Height   int
	Pixels   []byte
	Encoded  []byte
	EncW     int
	EncH     int
	Format   string
	MimeType string
}

// Provider enumerates windows/monitors and captures pixel frames.
type Provider interface {
	Available() bool
	Foreground() (Window, error)
	WindowByID(id uint64) (Window, error)
	WindowsByPID(pid uint32) ([]Window, error)
	TopLevelWindows() ([]Window, error)
	Monitors() ([]Monitor, error)
	MonitorForWindow(id uint64) (string, error)
	VirtualBounds() Rect
	Capture(rect Rect, opts CaptureOptions) (Image, error)
	IsForeground(id uint64) bool
	// Activate restores and foregrounds a window. It reports whether the window
	// is now the foreground window.
	Activate(id uint64) (bool, error)
}

// InjectionError reports whether an input backend call crossed the injection
// point. Injected=false means the desktop received no input and the caller may
// return an unexecuted (not_delivered) error.
type InjectionError struct {
	Err      error
	Injected bool
}

func (e *InjectionError) Error() string { return e.Err.Error() }
func (e *InjectionError) Unwrap() error { return e.Err }

// InjectionOccurred extracts the injection flag. Unknown errors are treated as
// injected (conservative: never claim not_delivered without proof).
func InjectionOccurred(err error) bool {
	if err == nil {
		return false
	}
	var injection *InjectionError
	if errors.As(err, &injection) {
		return injection.Injected
	}
	return true
}

// KeyValidator is implemented by input backends that can validate key names
// before any injection happens.
type KeyValidator interface {
	ValidateKeys(keys []string) error
}

// InputBackend injects physical input into the interactive desktop.
type InputBackend interface {
	Available() bool
	Click(point Point, button string, count int) error
	TypeText(ctx context.Context, text string) error
	Press(keys []string) error
	Hotkey(keys []string) error
	Scroll(point Point, direction string, amount int) error
	Drag(ctx context.Context, from, to Point, duration time.Duration) error
	ReleaseAll() error
}

// InputMonitor reports physical (non-injected) user input.
type InputMonitor interface {
	// Subscribe registers a callback and returns an unsubscribe function.
	Subscribe(func()) (func(), error)
}

// NewProvider returns the platform provider.
func NewProvider() Provider { return newProvider() }

// NewInput returns the platform input backend.
func NewInput() InputBackend { return newInput() }

// NewInputMonitor returns the platform input monitor.
func NewInputMonitor() InputMonitor { return newInputMonitor() }
