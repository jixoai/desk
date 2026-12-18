//go:build windows

package desktop

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	dwmapi   = syscall.NewLazyDLL("dwmapi.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	shcore   = syscall.NewLazyDLL("shcore.dll")

	procEnumWindows            = user32.NewProc("EnumWindows")
	procGetWindowRect          = user32.NewProc("GetWindowRect")
	procIsWindow               = user32.NewProc("IsWindow")
	procIsWindowVisible        = user32.NewProc("IsWindowVisible")
	procGetWindowTextLengthW   = user32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procGetClassNameW          = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcess = user32.NewProc("GetWindowThreadProcessId")
	procGetForegroundWindow    = user32.NewProc("GetForegroundWindow")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procMonitorFromWindow      = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW        = user32.NewProc("GetMonitorInfoW")
	procEnumDisplayMonitors    = user32.NewProc("EnumDisplayMonitors")
	procGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procShowWindow             = user32.NewProc("ShowWindow")
	procIsIconic               = user32.NewProc("IsIconic")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procDwmGetWindowAttribute  = dwmapi.NewProc("DwmGetWindowAttribute")
	procGetDpiForMonitor       = shcore.NewProc("GetDpiForMonitor")
	procOpenProcess            = kernel32.NewProc("OpenProcess")
	procQueryFullProcessImage  = kernel32.NewProc("QueryFullProcessImageNameW")
	procCloseHandle            = kernel32.NewProc("CloseHandle")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
)

const (
	smXVirtualScreen   = 76
	smYVirtualScreen   = 77
	smCXVirtualScreen  = 78
	smCYVirtualScreen  = 79
	dwmwaExtendedFrame = 9
	dwmwaCloaked       = 14
	monitorDefaultNear = 2
	monitorInfoPrimary = 1
	processQueryLimit  = 0x1000
	swRestore          = 9
	srcCopy            = 0x00CC0020
	captureBlt         = 0x40000000
	dibRGBColors       = 0
	biRGB              = 0
)

type rect32 struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type point32 struct {
	X int32
	Y int32
}

type monitorInfoEx struct {
	Size    uint32
	Monitor rect32
	Work    rect32
	Flags   uint32
	Device  [32]uint16
}

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

type windowsProvider struct{}

func newProvider() Provider { return windowsProvider{} }

func (windowsProvider) Available() bool { return true }

func (windowsProvider) Foreground() (Window, error) {
	handle, _, _ := procGetForegroundWindow.Call()
	if handle == 0 {
		return Window{}, ErrUnavailable
	}
	return windowInfo(handle, true)
}

func (windowsProvider) WindowByID(id uint64) (Window, error) {
	handle := uintptr(id)
	if ok, _, _ := procIsWindow.Call(handle); ok == 0 {
		return Window{}, ErrUnavailable
	}
	return windowInfo(handle, true)
}

func (windowsProvider) WindowsByPID(pid uint32) ([]Window, error) {
	windows, err := enumerateWindows()
	if err != nil {
		return nil, err
	}
	matches := make([]Window, 0, 2)
	for _, window := range windows {
		if window.PID == pid {
			full, infoErr := windowInfo(uintptr(window.ID), true)
			if infoErr == nil {
				matches = append(matches, full)
			}
		}
	}
	return matches, nil
}

func (windowsProvider) TopLevelWindows() ([]Window, error) { return enumerateWindows() }

func (windowsProvider) Monitors() ([]Monitor, error) { return enumerateMonitors() }

func (windowsProvider) MonitorForWindow(id uint64) (string, error) {
	monitor, _, _ := procMonitorFromWindow.Call(uintptr(id), monitorDefaultNear)
	if monitor == 0 {
		return "", ErrUnavailable
	}
	info, err := monitorInfo(monitor)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

func (windowsProvider) VirtualBounds() Rect {
	x, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	y, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	w, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	h, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	return Rect{X: int(int32(x)), Y: int(int32(y)), W: int(int32(w)), H: int(int32(h))}
}

func (windowsProvider) IsForeground(id uint64) bool {
	handle, _, _ := procGetForegroundWindow.Call()
	return handle == uintptr(id)
}

func (windowsProvider) Activate(id uint64) (bool, error) {
	if (windowsProvider{}).IsForeground(id) {
		return true, nil
	}
	handle := uintptr(id)
	if ok, _, _ := procIsWindow.Call(handle); ok == 0 {
		return false, ErrUnavailable
	}
	if iconic, _, _ := procIsIconic.Call(handle); iconic != 0 {
		procShowWindow.Call(handle, swRestore)
	}
	result, _, _ := procSetForegroundWindow.Call(handle)
	if result == 0 {
		return false, nil
	}
	return windowsProvider{}.IsForeground(id), nil
}

// windowInfo reads a window's identity. detailed adds exe/class/title and
// monitor/DPI; enumeration skips the expensive monitor lookup but still needs
// exe/class/title for profile matching.
func windowInfo(handle uintptr, detailed bool) (Window, error) {
	visible, _, _ := procIsWindowVisible.Call(handle)
	if visible == 0 {
		return Window{}, ErrUnavailable
	}
	var cloaked uint32
	if hr, _, _ := procDwmGetWindowAttribute.Call(handle, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked)); hr == 0 && cloaked != 0 {
		return Window{}, ErrUnavailable
	}

	bounds := windowBounds(handle)
	if bounds.Empty() {
		return Window{}, ErrUnavailable
	}
	title := windowText(handle)
	class := windowClass(handle)
	var pid uint32
	procGetWindowThreadProcess.Call(handle, uintptr(unsafe.Pointer(&pid)))

	window := Window{
		ID:      uint64(handle),
		PID:     pid,
		Exe:     processExe(pid),
		Class:   class,
		Title:   title,
		Bounds:  bounds,
		Visible: true,
	}
	if detailed {
		window.DPI = 96
		window.Scale = 1
		if err := procGetDpiForWindow.Find(); err == nil {
			if dpi, _, _ := procGetDpiForWindow.Call(handle); dpi != 0 {
				window.DPI = int(dpi)
				window.Scale = float64(dpi) / 96.0
			}
		}
		if monitor, _, _ := procMonitorFromWindow.Call(handle, monitorDefaultNear); monitor != 0 {
			if info, err := monitorInfo(monitor); err == nil {
				window.MonitorID = info.ID
				if window.DPI == 96 && info.DPI != 96 {
					window.DPI = info.DPI
					window.Scale = info.Scale
				}
			}
		}
	}
	return window, nil
}

func windowBounds(handle uintptr) Rect {
	var bounds rect32
	if hr, _, _ := procDwmGetWindowAttribute.Call(handle, dwmwaExtendedFrame, uintptr(unsafe.Pointer(&bounds)), unsafe.Sizeof(bounds)); hr == 0 {
		return Rect{X: int(bounds.Left), Y: int(bounds.Top), W: int(bounds.Right - bounds.Left), H: int(bounds.Bottom - bounds.Top)}
	}
	if ok, _, _ := procGetWindowRect.Call(handle, uintptr(unsafe.Pointer(&bounds))); ok == 0 {
		return Rect{}
	}
	return Rect{X: int(bounds.Left), Y: int(bounds.Top), W: int(bounds.Right - bounds.Left), H: int(bounds.Bottom - bounds.Top)}
}

func windowText(handle uintptr) string {
	length, _, _ := procGetWindowTextLengthW.Call(handle)
	if length == 0 || length > 4096 {
		if length > 4096 {
			length = 4096
		} else {
			return ""
		}
	}
	buffer := make([]uint16, length+1)
	written, _, _ := procGetWindowTextW.Call(handle, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if written == 0 {
		return ""
	}
	return syscall.UTF16ToString(buffer[:written])
}

func windowClass(handle uintptr) string {
	buffer := make([]uint16, 256)
	written, _, _ := procGetClassNameW.Call(handle, uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if written == 0 {
		return ""
	}
	return syscall.UTF16ToString(buffer[:written])
}

func processExe(pid uint32) string {
	if pid == 0 {
		return ""
	}
	process, _, _ := procOpenProcess.Call(processQueryLimit, 0, uintptr(pid))
	if process == 0 {
		return ""
	}
	defer procCloseHandle.Call(process)
	buffer := make([]uint16, syscall.MAX_PATH)
	size := uint32(len(buffer))
	ok, _, _ := procQueryFullProcessImage.Call(process, 0, uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size == 0 {
		return ""
	}
	return syscall.UTF16ToString(buffer[:size])
}

var (
	enumMu       sync.Mutex
	enumWindows  []Window
	enumCallback = syscall.NewCallback(func(handle uintptr, _ uintptr) uintptr {
		window, err := windowInfo(handle, false)
		if err == nil {
			enumWindows = append(enumWindows, window)
		}
		return 1
	})
)

func enumerateWindows() ([]Window, error) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumWindows = enumWindows[:0]
	if result, _, err := procEnumWindows.Call(enumCallback, 0); result == 0 {
		if err != syscall.Errno(0) {
			return nil, fmt.Errorf("desktop: EnumWindows: %w", err)
		}
	}
	out := make([]Window, len(enumWindows))
	copy(out, enumWindows)
	return out, nil
}

var (
	monitorMu       sync.Mutex
	monitors        []Monitor
	monitorCallback = syscall.NewCallback(func(handle uintptr, _ uintptr, _ uintptr) uintptr {
		if info, err := monitorInfo(handle); err == nil {
			monitors = append(monitors, info)
		}
		return 1
	})
)

func enumerateMonitors() ([]Monitor, error) {
	monitorMu.Lock()
	defer monitorMu.Unlock()
	monitors = monitors[:0]
	if result, _, err := procEnumDisplayMonitors.Call(0, 0, monitorCallback, 0); result == 0 {
		if err != syscall.Errno(0) {
			return nil, fmt.Errorf("desktop: EnumDisplayMonitors: %w", err)
		}
	}
	out := make([]Monitor, len(monitors))
	copy(out, monitors)
	return out, nil
}

func monitorInfo(handle uintptr) (Monitor, error) {
	var info monitorInfoEx
	info.Size = uint32(unsafe.Sizeof(info))
	if ok, _, _ := procGetMonitorInfoW.Call(handle, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return Monitor{}, ErrUnavailable
	}
	dpi := 96
	if err := procGetDpiForMonitor.Find(); err == nil {
		var dpiX, dpiY uint32
		if ok, _, _ := procGetDpiForMonitor.Call(handle, 0, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY))); ok == 0 && dpiX > 0 {
			dpi = int(dpiX)
		}
	}
	device := syscall.UTF16ToString(info.Device[:])
	if device == "" {
		device = fmt.Sprintf("hmon_%x", handle)
	}
	return Monitor{
		ID:      device,
		Bounds:  Rect{X: int(info.Monitor.Left), Y: int(info.Monitor.Top), W: int(info.Monitor.Right - info.Monitor.Left), H: int(info.Monitor.Bottom - info.Monitor.Top)},
		DPI:     dpi,
		Scale:   float64(dpi) / 96.0,
		Primary: info.Flags&monitorInfoPrimary != 0,
	}, nil
}

func (windowsProvider) Capture(rect Rect, opts CaptureOptions) (Image, error) {
	virtual := windowsProvider{}.VirtualBounds()
	clip := intersect(rect, virtual)
	if clip.Empty() {
		return Image{}, ErrUnavailable
	}
	if int64(clip.W)*int64(clip.H) > 80_000_000 {
		return Image{}, fmt.Errorf("desktop: capture area is too large")
	}

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return Image{}, ErrUnavailable
	}
	defer procReleaseDC.Call(0, screenDC)
	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return Image{}, ErrUnavailable
	}
	defer procDeleteDC.Call(memDC)
	bitmap, _, _ := procCreateCompatibleBitmap.Call(screenDC, uintptr(clip.W), uintptr(clip.H))
	if bitmap == 0 {
		return Image{}, ErrUnavailable
	}
	defer procDeleteObject.Call(bitmap)
	previous, _, _ := procSelectObject.Call(memDC, bitmap)
	if previous != 0 {
		defer procSelectObject.Call(memDC, previous)
	}

	ok, _, _ := procBitBlt.Call(memDC, 0, 0, uintptr(clip.W), uintptr(clip.H), screenDC, uintptr(clip.X), uintptr(clip.Y), srcCopy|captureBlt)
	if ok == 0 {
		return Image{}, fmt.Errorf("desktop: BitBlt failed")
	}

	info := bitmapInfo{
		Header: bitmapInfoHeader{
			Size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
			Width:       int32(clip.W),
			Height:      int32(-clip.H),
			Planes:      1,
			BitCount:    32,
			Compression: biRGB,
		},
	}
	pixels := make([]byte, clip.W*clip.H*4)
	lines, _, _ := procGetDIBits.Call(memDC, bitmap, 0, uintptr(clip.H), uintptr(unsafe.Pointer(&pixels[0])), uintptr(unsafe.Pointer(&info)), dibRGBColors)
	if lines == 0 {
		return Image{}, fmt.Errorf("desktop: GetDIBits failed")
	}
	for index := 0; index+3 < len(pixels); index += 4 {
		pixels[index], pixels[index+2] = pixels[index+2], pixels[index]
		pixels[index+3] = 255
	}

	image := Image{
		Bounds: clip,
		Width:  clip.W,
		Height: clip.H,
		Pixels: pixels,
	}
	if opts.Encode {
		encoded, outW, outH, mime, err := Encode(pixels, clip.W, clip.H, opts)
		if err != nil {
			return Image{}, err
		}
		image.Encoded = encoded
		image.EncW = outW
		image.EncH = outH
		image.Format = opts.Format
		image.MimeType = mime
	}
	return image, nil
}

func intersect(a, b Rect) Rect {
	x1 := a.X
	if b.X > x1 {
		x1 = b.X
	}
	y1 := a.Y
	if b.Y > y1 {
		y1 = b.Y
	}
	x2 := a.X + a.W
	if b.X+b.W < x2 {
		x2 = b.X + b.W
	}
	y2 := a.Y + a.H
	if b.Y+b.H < y2 {
		y2 = b.Y + b.H
	}
	if x2 <= x1 || y2 <= y1 {
		return Rect{}
	}
	return Rect{X: x1, Y: y1, W: x2 - x1, H: y2 - y1}
}
