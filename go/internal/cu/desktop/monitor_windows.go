//go:build windows

package desktop

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	procSetWindowsHookEx  = user32.NewProc("SetWindowsHookExW")
	procCallNextHookEx    = user32.NewProc("CallNextHookEx")
	procUnhookWindowsHook = user32.NewProc("UnhookWindowsHookEx")
	procGetMessage        = user32.NewProc("GetMessageW")
	procTranslateMessage  = user32.NewProc("TranslateMessage")
	procDispatchMessage   = user32.NewProc("DispatchMessageW")
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14

	llkhfInjected = 0x10
	llmhfInjected = 0x01
)

type keyboardLLHook struct {
	VkCode    uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type mouseLLHook struct {
	Point     point32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type message struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Point   point32
	Private uint32
}

type hookRegistry struct {
	once  sync.Once
	ready chan struct{}
	err   error
	mu    sync.Mutex
	next  int
	subs  map[int]func()
	last  int64
}

var inputHooks = &hookRegistry{ready: make(chan struct{}), subs: map[int]func(){}}

// uintptrToPointer reinterprets an LPARAM supplied by Windows without a direct
// uintptr→unsafe.Pointer conversion (which go vet rejects even inside a
// callback where the pointer is valid for the duration of the call).
func uintptrToPointer(value uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&value))
}

func keyboardHookAt(lparam uintptr) *keyboardLLHook {
	return (*keyboardLLHook)(uintptrToPointer(lparam))
}

func mouseHookAt(lparam uintptr) *mouseLLHook {
	return (*mouseLLHook)(uintptrToPointer(lparam))
}

// physicalKeyboardEvent reports whether a low-level keyboard event came from a
// real device. Injected events carry LLKHF_INJECTED.
func physicalKeyboardEvent(flags uint32) bool { return flags&llkhfInjected == 0 }

// physicalMouseEvent reports whether a low-level mouse event came from a real
// device. Injected events carry LLMHF_INJECTED.
func physicalMouseEvent(flags uint32) bool { return flags&llmhfInjected == 0 }

func keyboardMessageDown(wparam uintptr) bool {
	return wparam == 0x0100 || wparam == 0x0104 // WM_KEYDOWN / WM_SYSKEYDOWN
}

func mouseMessageDown(wparam uintptr) bool {
	switch wparam {
	case 0x0200, 0x0201, 0x0204, 0x0207, 0x020A:
		return true
	default:
		return false
	}
}

var (
	keyboardHookCallback = syscall.NewCallback(func(code uintptr, wparam uintptr, lparam uintptr) uintptr {
		if int32(code) >= 0 && keyboardMessageDown(wparam) {
			if physicalKeyboardEvent(keyboardHookAt(lparam).Flags) {
				notifyUserInput()
			}
		}
		previous, _, _ := procCallNextHookEx.Call(0, code, wparam, lparam)
		return previous
	})
	mouseHookCallback = syscall.NewCallback(func(code uintptr, wparam uintptr, lparam uintptr) uintptr {
		if int32(code) >= 0 && mouseMessageDown(wparam) {
			if physicalMouseEvent(mouseHookAt(lparam).Flags) {
				notifyUserInput()
			}
		}
		previous, _, _ := procCallNextHookEx.Call(0, code, wparam, lparam)
		return previous
	})
)

func notifyUserInput() {
	now := time.Now().UnixNano()
	last := atomic.LoadInt64(&inputHooks.last)
	if now-last < int64(250*time.Millisecond) {
		return
	}
	atomic.StoreInt64(&inputHooks.last, now)

	inputHooks.mu.Lock()
	callbacks := make([]func(), 0, len(inputHooks.subs))
	for _, callback := range inputHooks.subs {
		callbacks = append(callbacks, callback)
	}
	inputHooks.mu.Unlock()
	for _, callback := range callbacks {
		callback()
	}
}

type windowsInputMonitor struct{}

func newInputMonitor() InputMonitor { return windowsInputMonitor{} }

func (windowsInputMonitor) Subscribe(callback func()) (func(), error) {
	if callback == nil {
		return func() {}, nil
	}
	inputHooks.once.Do(startInputHooks)
	<-inputHooks.ready
	if inputHooks.err != nil {
		return nil, inputHooks.err
	}
	inputHooks.mu.Lock()
	id := inputHooks.next
	inputHooks.next++
	inputHooks.subs[id] = callback
	inputHooks.mu.Unlock()
	return func() {
		inputHooks.mu.Lock()
		delete(inputHooks.subs, id)
		inputHooks.mu.Unlock()
	}, nil
}

func startInputHooks() {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// Low-level hooks are desktop-wide; the final argument is the thread id
		// and must be 0. The callback runs on this thread, which pumps messages
		// below.
		keyboard, _, keyboardErr := procSetWindowsHookEx.Call(uintptr(whKeyboardLL), keyboardHookCallback, 0, 0)
		mouse, _, mouseErr := procSetWindowsHookEx.Call(uintptr(whMouseLL), mouseHookCallback, 0, 0)
		if keyboard == 0 || mouse == 0 {
			if keyboard != 0 {
				procUnhookWindowsHook.Call(keyboard)
			}
			if mouse != 0 {
				procUnhookWindowsHook.Call(mouse)
			}
			inputHooks.err = fmt.Errorf("desktop: install low-level input hooks: %v / %v", keyboardErr, mouseErr)
			close(inputHooks.ready)
			return
		}
		close(inputHooks.ready)

		var msg message
		for {
			result, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(result) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessage.Call(uintptr(unsafe.Pointer(&msg)))
		}
		procUnhookWindowsHook.Call(keyboard)
		procUnhookWindowsHook.Call(mouse)
	}()
}
