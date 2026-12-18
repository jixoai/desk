//go:build windows

package desktop

import (
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

var (
	procGetLastInputInfo = user32.NewProc("GetLastInputInfo")
)

type lastInputInfo struct {
	Size uint32
	Time uint32
}

type hookRegistry struct {
	once sync.Once
	mu   sync.Mutex
	next int
	subs map[int]func()
	last int64
}

var inputHooks = &hookRegistry{subs: map[int]func(){}}

// lastInjectedAt suppresses the monitor's own SendInput events: GetLastInputInfo
// counts injected input as user input, so changes within this window are treated
// as ours.
var lastInjectedAt int64

func noteInjectedInput() {
	atomic.StoreInt64(&lastInjectedAt, time.Now().UnixNano())
}

func notifyUserInput() {
	now := time.Now().UnixNano()
	last := atomic.LoadInt64(&inputHooks.last)
	if now-last < int64(500*time.Millisecond) {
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
	inputHooks.once.Do(startInputMonitor)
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

func startInputMonitor() {
	go func() {
		var lastSeen uint32
		info := lastInputInfo{Size: uint32(unsafe.Sizeof(lastInputInfo{}))}
		if ok, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&info))); ok != 0 {
			lastSeen = info.Time
		}
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			info.Time = 0
			if ok, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
				continue
			}
			if info.Time == lastSeen {
				continue
			}
			lastSeen = info.Time
			if time.Since(time.Unix(0, atomic.LoadInt64(&lastInjectedAt))) < 400*time.Millisecond {
				continue
			}
			notifyUserInput()
		}
	}()
}
