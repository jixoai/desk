//go:build windows

package desktop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procSendInput = user32.NewProc("SendInput")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	keyEventExtended = 0x0001
	keyEventKeyUp    = 0x0002
	keyEventUnicode  = 0x0004

	mouseMove        = 0x0001
	mouseLeftDown    = 0x0002
	mouseLeftUp      = 0x0004
	mouseRightDown   = 0x0008
	mouseRightUp     = 0x0010
	mouseMiddleDown  = 0x0020
	mouseMiddleUp    = 0x0040
	mouseWheel       = 0x0800
	mouseHWheel      = 0x1000
	mouseAbsolute    = 0x8000
	mouseVirtualDesk = 0x4000

	wheelDelta = 120
)

type mouseInput struct {
	Dx        int32
	Dy        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keyboardInput struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type input struct {
	Type uint32
	Data mouseInput
}

type windowsInput struct {
	mu        sync.Mutex
	mouseDown bool
	pressed   map[uint16]bool
}

func newInput() InputBackend {
	return &windowsInput{pressed: map[uint16]bool{}}
}

func (w *windowsInput) Available() bool { return true }

// ValidateKeys rejects unknown key names before any injection.
func (w *windowsInput) ValidateKeys(keys []string) error {
	_, err := resolveKeys(keys)
	return err
}

func injectionErr(err error, injected bool) error {
	if err == nil {
		return nil
	}
	var existing *InjectionError
	if errors.As(err, &existing) {
		return &InjectionError{Err: existing.Err, Injected: injected || existing.Injected}
	}
	return &InjectionError{Err: err, Injected: injected}
}

func (w *windowsInput) send(in input) error {
	result, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if result == 1 {
		return nil
	}
	if errno, ok := err.(syscall.Errno); ok && errno != 0 {
		return &InjectionError{Err: fmt.Errorf("%w: SendInput: %v", ErrInputDenied, errno), Injected: false}
	}
	return &InjectionError{Err: fmt.Errorf("%w: SendInput was blocked", ErrInputDenied), Injected: false}
}

func mouseEvent(flags uint32, dx, dy int32, data uint32) input {
	var in input
	in.Type = inputMouse
	mi := (*mouseInput)(unsafe.Pointer(&in.Data))
	mi.Dx = dx
	mi.Dy = dy
	mi.MouseData = data
	mi.Flags = flags
	return in
}

func keyEvent(vk uint16, scan uint16, flags uint32) input {
	var in input
	in.Type = inputKeyboard
	kb := (*keyboardInput)(unsafe.Pointer(&in.Data))
	kb.Vk = vk
	kb.Scan = scan
	kb.Flags = flags
	return in
}

func (w *windowsInput) moveTo(point Point) error {
	// Query every time: resolution/topology can change at runtime, and a stale
	// virtual bounds would send the cursor to the wrong physical pixel.
	virtual := (windowsProvider{}).VirtualBounds()
	if virtual.W <= 1 || virtual.H <= 1 {
		return &InjectionError{Err: ErrUnavailable, Injected: false}
	}
	x := int32((int64(point.X-virtual.X) * 65535) / int64(virtual.W-1))
	y := int32((int64(point.Y-virtual.Y) * 65535) / int64(virtual.H-1))
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	if x > 65535 {
		x = 65535
	}
	if y > 65535 {
		y = 65535
	}
	return w.send(mouseEvent(mouseMove|mouseAbsolute|mouseVirtualDesk, x, y, 0))
}

func (w *windowsInput) Click(point Point, button string, count int) error {
	if count < 1 {
		count = 1
	}
	var down, up uint32
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		down, up = mouseLeftDown, mouseLeftUp
	case "right":
		down, up = mouseRightDown, mouseRightUp
	case "middle":
		down, up = mouseMiddleDown, mouseMiddleUp
	default:
		return injectionErr(fmt.Errorf("desktop: unsupported mouse button %q", button), false)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.moveTo(point); err != nil {
		return injectionErr(err, false)
	}
	injected := true // the cursor move reached the desktop
	for index := 0; index < count; index++ {
		w.mouseDown = true
		if err := w.send(mouseEvent(down, 0, 0, 0)); err != nil {
			return injectionErr(err, injected)
		}
		if err := w.send(mouseEvent(up, 0, 0, 0)); err != nil {
			return injectionErr(err, injected)
		}
		w.mouseDown = false
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func (w *windowsInput) TypeText(ctx context.Context, text string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	units := make([]uint16, 0, len(text))
	for _, r := range text {
		if r == '\n' {
			r = '\r'
		}
		units = append(units, utf16Units(r)...)
	}
	injected := false
	inputs := make([]input, 0, 64)
	for index, unit := range units {
		if index%64 == 0 {
			if err := ctx.Err(); err != nil {
				return injectionErr(err, injected)
			}
		}
		inputs = append(inputs,
			keyEvent(0, unit, keyEventUnicode),
			keyEvent(0, unit, keyEventUnicode|keyEventKeyUp),
		)
		if len(inputs) >= 64 {
			sent, err := w.sendBatch(inputs)
			injected = injected || sent
			if err != nil {
				return injectionErr(err, injected)
			}
			inputs = inputs[:0]
		}
	}
	if len(inputs) > 0 {
		sent, err := w.sendBatch(inputs)
		injected = injected || sent
		if err != nil {
			return injectionErr(err, injected)
		}
	}
	return nil
}

func (w *windowsInput) sendBatch(inputs []input) (bool, error) {
	if len(inputs) == 0 {
		return false, nil
	}
	result, _, err := procSendInput.Call(uintptr(len(inputs)), uintptr(unsafe.Pointer(&inputs[0])), unsafe.Sizeof(input{}))
	if uintptr(len(inputs)) == result {
		return true, nil
	}
	message := fmt.Errorf("%w: SendInput was blocked", ErrInputDenied)
	if errno, ok := err.(syscall.Errno); ok && errno != 0 {
		message = fmt.Errorf("%w: SendInput: %v", ErrInputDenied, errno)
	}
	if result > 0 {
		return true, &InjectionError{Err: message, Injected: true}
	}
	return false, &InjectionError{Err: message, Injected: false}
}

func utf16Units(r rune) []uint16 {
	if r <= 0xFFFF {
		return []uint16{uint16(r)}
	}
	value := r - 0x10000
	return []uint16{uint16(0xD800 + (value >> 10)), uint16(0xDC00 + (value & 0x3FF))}
}

func (w *windowsInput) Press(keys []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	specs, err := resolveKeys(keys)
	if err != nil {
		return injectionErr(err, false)
	}
	injected := false
	for _, spec := range specs {
		if err := w.send(keyEvent(spec.vk, 0, spec.flags)); err != nil {
			return injectionErr(err, injected)
		}
		injected = true
		w.pressed[spec.vk] = spec.flags&keyEventExtended != 0
		if err := w.send(keyEvent(spec.vk, 0, spec.flags|keyEventKeyUp)); err != nil {
			return injectionErr(err, injected)
		}
		delete(w.pressed, spec.vk)
	}
	return nil
}

func (w *windowsInput) Hotkey(keys []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	specs, err := resolveKeys(keys)
	if err != nil {
		return injectionErr(err, false)
	}
	if len(specs) == 0 {
		return injectionErr(fmt.Errorf("desktop: hotkey requires at least one key"), false)
	}
	regular := 0
	for _, spec := range specs {
		if !spec.modifier {
			regular++
		}
	}
	if regular == 0 {
		return injectionErr(fmt.Errorf("desktop: hotkey requires a non-modifier key"), false)
	}

	injected := false
	press := func(spec keySpec) error {
		if err := w.send(keyEvent(spec.vk, 0, spec.flags)); err != nil {
			return err
		}
		injected = true
		w.pressed[spec.vk] = spec.flags&keyEventExtended != 0
		return nil
	}
	release := func(spec keySpec) error {
		if err := w.send(keyEvent(spec.vk, 0, spec.flags|keyEventKeyUp)); err != nil {
			return err
		}
		delete(w.pressed, spec.vk)
		return nil
	}

	for _, spec := range specs {
		if spec.modifier {
			if err := press(spec); err != nil {
				return injectionErr(err, injected)
			}
		}
	}
	for _, spec := range specs {
		if !spec.modifier {
			if err := press(spec); err != nil {
				return injectionErr(err, injected)
			}
		}
	}
	for index := len(specs) - 1; index >= 0; index-- {
		if !specs[index].modifier {
			if err := release(specs[index]); err != nil {
				return injectionErr(err, injected)
			}
		}
	}
	for index := len(specs) - 1; index >= 0; index-- {
		if specs[index].modifier {
			if err := release(specs[index]); err != nil {
				return injectionErr(err, injected)
			}
		}
	}
	return nil
}

func (w *windowsInput) Scroll(point Point, direction string, amount int) error {
	if amount < 1 {
		amount = 1
	}
	if amount > 50 {
		amount = 50
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.moveTo(point); err != nil {
		return injectionErr(err, false)
	}
	injected := true
	var flags uint32
	var data int32
	switch strings.ToLower(strings.TrimSpace(direction)) {
	case "up":
		flags, data = mouseWheel, wheelDelta*int32(amount)
	case "down":
		flags, data = mouseWheel, -wheelDelta*int32(amount)
	case "right":
		flags, data = mouseHWheel, wheelDelta*int32(amount)
	case "left":
		flags, data = mouseHWheel, -wheelDelta*int32(amount)
	default:
		return injectionErr(fmt.Errorf("desktop: unsupported scroll direction %q", direction), injected)
	}
	return injectionErr(w.send(mouseEvent(flags, 0, 0, uint32(data))), injected)
}

func (w *windowsInput) Drag(ctx context.Context, from, to Point, duration time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.moveTo(from); err != nil {
		return injectionErr(err, false)
	}
	if err := w.send(mouseEvent(mouseLeftDown, 0, 0, 0)); err != nil {
		return injectionErr(err, true)
	}
	w.mouseDown = true
	injected := true
	steps := int(duration / (16 * time.Millisecond))
	if steps < 8 {
		steps = 8
	}
	if steps > 120 {
		steps = 120
	}
	for step := 1; step <= steps; step++ {
		select {
		case <-ctx.Done():
			_ = w.releaseMouseLocked()
			return injectionErr(ctx.Err(), injected)
		default:
		}
		x := from.X + (to.X-from.X)*step/steps
		y := from.Y + (to.Y-from.Y)*step/steps
		if err := w.moveTo(Point{X: x, Y: y}); err != nil {
			_ = w.releaseMouseLocked()
			return injectionErr(err, injected)
		}
		time.Sleep(16 * time.Millisecond)
	}
	if err := w.send(mouseEvent(mouseLeftUp, 0, 0, 0)); err != nil {
		return injectionErr(err, injected)
	}
	w.mouseDown = false
	return nil
}

func (w *windowsInput) releaseMouseLocked() error {
	if !w.mouseDown {
		return nil
	}
	if err := w.send(mouseEvent(mouseLeftUp, 0, 0, 0)); err != nil {
		return err
	}
	w.mouseDown = false
	return nil
}

// ReleaseAll releases any mouse button or keyboard state this backend left
// behind. It is safe to call after a failed/cancelled action.
func (w *windowsInput) ReleaseAll() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var firstErr error
	if err := w.releaseMouseLocked(); err != nil {
		firstErr = err
	}
	for vk, extended := range w.pressed {
		flags := uint32(0)
		if extended {
			flags |= keyEventExtended
		}
		if err := w.send(keyEvent(vk, 0, flags|keyEventKeyUp)); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		delete(w.pressed, vk)
	}
	return firstErr
}

type keySpec struct {
	vk       uint16
	flags    uint32
	modifier bool
}

var namedKeys = map[string]keySpec{
	"backspace":  {vk: 0x08},
	"tab":        {vk: 0x09},
	"enter":      {vk: 0x0D},
	"return":     {vk: 0x0D},
	"shift":      {vk: 0x10, modifier: true},
	"ctrl":       {vk: 0x11, modifier: true},
	"control":    {vk: 0x11, modifier: true},
	"alt":        {vk: 0x12, modifier: true},
	"pause":      {vk: 0x13},
	"capslock":   {vk: 0x14},
	"esc":        {vk: 0x1B},
	"escape":     {vk: 0x1B},
	"space":      {vk: 0x20},
	"pageup":     {vk: 0x21, flags: keyEventExtended},
	"pagedown":   {vk: 0x22, flags: keyEventExtended},
	"end":        {vk: 0x23, flags: keyEventExtended},
	"home":       {vk: 0x24, flags: keyEventExtended},
	"left":       {vk: 0x25, flags: keyEventExtended},
	"up":         {vk: 0x26, flags: keyEventExtended},
	"right":      {vk: 0x27, flags: keyEventExtended},
	"down":       {vk: 0x28, flags: keyEventExtended},
	"insert":     {vk: 0x2D, flags: keyEventExtended},
	"delete":     {vk: 0x2E, flags: keyEventExtended},
	"win":        {vk: 0x5B, flags: keyEventExtended, modifier: true},
	"meta":       {vk: 0x5B, flags: keyEventExtended, modifier: true},
	"numlock":    {vk: 0x90, flags: keyEventExtended},
	"scrolllock": {vk: 0x91},
}

func init() {
	for index := 0; index < 12; index++ {
		namedKeys[fmt.Sprintf("f%d", index+1)] = keySpec{vk: uint16(0x70 + index)}
	}
	punctuation := map[string]uint16{
		"-": 0xBD, "=": 0xBB, "[": 0xDB, "]": 0xDD, ";": 0xBA,
		"'": 0xDE, ",": 0xBC, ".": 0xBE, "/": 0xBF, "\\": 0xDC, "`": 0xC0,
	}
	for key, vk := range punctuation {
		namedKeys[key] = keySpec{vk: vk}
	}
}

func resolveKeys(keys []string) ([]keySpec, error) {
	specs := make([]keySpec, 0, len(keys))
	for _, key := range keys {
		normalized := strings.ToLower(strings.TrimSpace(key))
		if normalized == "" {
			return nil, fmt.Errorf("desktop: key must be a non-empty string")
		}
		if spec, ok := namedKeys[normalized]; ok {
			specs = append(specs, spec)
			continue
		}
		if len(normalized) == 1 {
			character := normalized[0]
			switch {
			case character >= 'a' && character <= 'z':
				specs = append(specs, keySpec{vk: uint16(character - 'a' + 'A')})
				continue
			case character >= '0' && character <= '9':
				specs = append(specs, keySpec{vk: uint16(character)})
				continue
			}
		}
		return nil, fmt.Errorf("desktop: unsupported key %q", key)
	}
	return specs, nil
}
