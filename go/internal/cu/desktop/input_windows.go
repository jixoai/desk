//go:build windows

package desktop

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procSendInput    = user32.NewProc("SendInput")
	procGetAsyncKey  = user32.NewProc("GetAsyncKeyState")
	procGetCursorPos = user32.NewProc("GetCursorPos")
	procSetCursorPos = user32.NewProc("SetCursorPos")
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
	virtual   Rect
}

func newInput() InputBackend {
	return &windowsInput{pressed: map[uint16]bool{}, virtual: windowsProvider{}.VirtualBounds()}
}

func (w *windowsInput) Available() bool { return true }

func (w *windowsInput) send(in input) error {
	result, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if result == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno != 0 {
			return fmt.Errorf("desktop: SendInput: %w", errno)
		}
		return fmt.Errorf("desktop: SendInput was blocked")
	}
	noteInjectedInput()
	return nil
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
	virtual := w.virtual
	if virtual.W <= 1 || virtual.H <= 1 {
		virtual = windowsProvider{}.VirtualBounds()
		w.virtual = virtual
	}
	if virtual.W <= 1 || virtual.H <= 1 {
		return ErrUnavailable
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
		return fmt.Errorf("desktop: unsupported mouse button %q", button)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.moveTo(point); err != nil {
		return err
	}
	for index := 0; index < count; index++ {
		w.mouseDown = true
		if err := w.send(mouseEvent(down, 0, 0, 0)); err != nil {
			return err
		}
		if err := w.send(mouseEvent(up, 0, 0, 0)); err != nil {
			return err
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
	inputs := make([]input, 0, 64)
	for index, unit := range units {
		if index%64 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		inputs = append(inputs,
			keyEvent(0, unit, keyEventUnicode),
			keyEvent(0, unit, keyEventUnicode|keyEventKeyUp),
		)
		if len(inputs) >= 64 {
			if err := w.sendBatch(inputs); err != nil {
				return err
			}
			inputs = inputs[:0]
		}
	}
	if len(inputs) > 0 {
		return w.sendBatch(inputs)
	}
	return nil
}

func (w *windowsInput) sendBatch(inputs []input) error {
	if len(inputs) == 0 {
		return nil
	}
	result, _, err := procSendInput.Call(uintptr(len(inputs)), uintptr(unsafe.Pointer(&inputs[0])), unsafe.Sizeof(input{}))
	if uintptr(len(inputs)) != result {
		if errno, ok := err.(syscall.Errno); ok && errno != 0 {
			return fmt.Errorf("desktop: SendInput: %w", errno)
		}
		return fmt.Errorf("desktop: SendInput was blocked")
	}
	noteInjectedInput()
	return nil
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
		return err
	}
	for _, spec := range specs {
		if err := w.send(keyEvent(spec.vk, 0, spec.flags)); err != nil {
			return err
		}
		if err := w.send(keyEvent(spec.vk, 0, spec.flags|keyEventKeyUp)); err != nil {
			return err
		}
	}
	return nil
}

func (w *windowsInput) Hotkey(keys []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	specs, err := resolveKeys(keys)
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		return fmt.Errorf("desktop: hotkey requires at least one key")
	}
	modifiers, regular := 0, 0
	for _, spec := range specs {
		if spec.modifier {
			modifiers++
		} else {
			regular++
		}
	}
	if regular == 0 {
		return fmt.Errorf("desktop: hotkey requires a non-modifier key")
	}
	_ = modifiers
	for _, spec := range specs {
		if !spec.modifier {
			continue
		}
		if err := w.send(keyEvent(spec.vk, 0, spec.flags)); err != nil {
			return err
		}
	}
	for _, spec := range specs {
		if spec.modifier {
			continue
		}
		if err := w.send(keyEvent(spec.vk, 0, spec.flags)); err != nil {
			return err
		}
	}
	for index := len(specs) - 1; index >= 0; index-- {
		spec := specs[index]
		if spec.modifier {
			continue
		}
		if err := w.send(keyEvent(spec.vk, 0, spec.flags|keyEventKeyUp)); err != nil {
			return err
		}
	}
	for index := len(specs) - 1; index >= 0; index-- {
		spec := specs[index]
		if !spec.modifier {
			continue
		}
		if err := w.send(keyEvent(spec.vk, 0, spec.flags|keyEventKeyUp)); err != nil {
			return err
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
		return err
	}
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
		return fmt.Errorf("desktop: unsupported scroll direction %q", direction)
	}
	return w.send(mouseEvent(flags, 0, 0, uint32(data)))
}

func (w *windowsInput) Drag(ctx context.Context, from, to Point, duration time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.moveTo(from); err != nil {
		return err
	}
	if err := w.send(mouseEvent(mouseLeftDown, 0, 0, 0)); err != nil {
		return err
	}
	w.mouseDown = true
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
			_ = w.send(mouseEvent(mouseLeftUp, 0, 0, 0))
			w.mouseDown = false
			return ctx.Err()
		default:
		}
		x := from.X + (to.X-from.X)*step/steps
		y := from.Y + (to.Y-from.Y)*step/steps
		if err := w.moveTo(Point{X: x, Y: y}); err != nil {
			_ = w.send(mouseEvent(mouseLeftUp, 0, 0, 0))
			w.mouseDown = false
			return err
		}
		time.Sleep(16 * time.Millisecond)
	}
	if err := w.send(mouseEvent(mouseLeftUp, 0, 0, 0)); err != nil {
		w.mouseDown = false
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
	if w.mouseDown {
		w.mouseDown = false
		if err := w.send(mouseEvent(mouseLeftUp, 0, 0, 0)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for vk, extended := range w.pressed {
		flags := uint32(0)
		if extended {
			flags |= keyEventExtended
		}
		if err := w.send(keyEvent(vk, 0, flags|keyEventKeyUp)); err != nil && firstErr == nil {
			firstErr = err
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
	for _, key := range []string{"-", "=", "[", "]", ";", "'", ",", ".", "/", "\\", "`"} {
		switch key {
		case "-":
			namedKeys[key] = keySpec{vk: 0xBD}
		case "=":
			namedKeys[key] = keySpec{vk: 0xBB}
		case "[":
			namedKeys[key] = keySpec{vk: 0xDB}
		case "]":
			namedKeys[key] = keySpec{vk: 0xDD}
		case ";":
			namedKeys[key] = keySpec{vk: 0xBA}
		case "'":
			namedKeys[key] = keySpec{vk: 0xDE}
		case ",":
			namedKeys[key] = keySpec{vk: 0xBC}
		case ".":
			namedKeys[key] = keySpec{vk: 0xBE}
		case "/":
			namedKeys[key] = keySpec{vk: 0xBF}
		case "\\":
			namedKeys[key] = keySpec{vk: 0xDC}
		case "`":
			namedKeys[key] = keySpec{vk: 0xC0}
		}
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
