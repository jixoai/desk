//go:build windows

package uia

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	oleaut32 = windows.NewLazySystemDLL("oleaut32.dll")

	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procVariantClear     = oleaut32.NewProc("VariantClear")
)

const (
	clsctxInprocServer = 0x1

	// UI Automation property ids used by the read-only observer.
	propControlType               = 30003
	propName                      = 30005
	propHasKeyboardFocus          = 30008
	propIsKeyboardFocusable       = 30009
	propIsEnabled                 = 30010
	propAutomationID              = 30011
	propClassName                 = 30012
	propIsPassword                = 30019
	propIsOffscreen               = 30022
	propIsRequiredForForm         = 30025
	propIsInvokePatternAvailable  = 30031
	propIsExpandCollapseAvailable = 30035
	propIsValuePatternAvailable   = 30043
	propIsReadOnly                = 30046
	propIsScrollPatternAvailable  = 30053
	propIsScrollItemAvailable     = 30055
	propIsSelectionItemAvailable  = 30061
	propIsTogglePatternAvailable  = 30075
	propSelectionItemIsSelected   = 30079
	propExpandCollapseState       = 30070
	propToggleState               = 30086
	propValueValue                = 30045

	// AutomationElementMode_Full keeps pattern/property access available; the
	// read-only observer only reads properties and never invokes a pattern.
	automationElementModeFull = 1

	// UIA error codes.
	uiaElementNotAvailable = 0x80040201
	uiaNoClickablePoint    = 0x80040202
	uiaProxyNotLoaded      = 0x80040203
	uiaEnotSupported       = 0x80040204
	eAccessDenied          = 0x80070005
	rpcChangedMode         = 0x80010106
	sFalse                 = 1
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var clsidCUIAutomation = guid{
	Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201,
	Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e},
}

var iidIUIAutomation = guid{
	Data1: 0x30cbe57d, Data2: 0xd9d0, Data3: 0x452a,
	Data4: [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee},
}

type rect32 struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

// variant mirrors the x64/x86 VARIANT layout sufficiently for the property
// types UIA returns to the read-only observer.
type variant struct {
	VT   uint16
	R1   uint16
	R2   uint16
	R3   uint16
	Val  uintptr
	Val2 uintptr
}

const (
	vtEmpty = 0
	vtI4    = 3
	vtR8    = 5
	vtBSTR  = 8
	vtBool  = 11
)

type safeArrayBound struct {
	Elements uint32
	Lower    int32
}

type safeArray struct {
	Dims     uint16
	Features uint16
	ElemSize uint32
	Locks    uint32
	Data     unsafe.Pointer
	Elements uint32
	Bounds   [1]safeArrayBound
}

type element struct {
	p unsafe.Pointer
}

func (e element) valid() bool { return e.p != nil }

func (e element) release() {
	if e.p != nil {
		comRelease(e.p)
	}
}

type automation struct{ p unsafe.Pointer }

func (a automation) release() {
	if a.p != nil {
		comRelease(a.p)
	}
}

type treeWalker struct{ p unsafe.Pointer }

func (w treeWalker) release() {
	if w.p != nil {
		comRelease(w.p)
	}
}

type cacheRequest struct{ p unsafe.Pointer }

func (c cacheRequest) release() {
	if c.p != nil {
		comRelease(c.p)
	}
}

func comRelease(obj unsafe.Pointer) {
	if obj == nil {
		return
	}
	comCall(obj, 2)
}

func comCall(obj unsafe.Pointer, index int, args ...uintptr) uintptr {
	vtbl := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Pointer(uintptr(vtbl) + uintptr(index)*unsafe.Sizeof(uintptr(0))))
	callArgs := make([]uintptr, 0, len(args)+1)
	callArgs = append(callArgs, uintptr(obj))
	callArgs = append(callArgs, args...)
	ret, _, _ := syscall.SyscallN(fn, callArgs...)
	return ret
}

func hresult(ret uintptr) int32 { return int32(uint32(ret)) }

func failed(ret uintptr) bool { return hresult(ret) < 0 }

func mapHRESULT(hr int32) error {
	switch uint32(hr) {
	case eAccessDenied:
		return fmt.Errorf("%w: the target window is at a higher integrity level", ErrAccessDenied)
	case uiaElementNotAvailable, uiaNoClickablePoint, uiaProxyNotLoaded:
		return fmt.Errorf("%w: element unavailable (0x%08x)", ErrNoTarget, uint32(hr))
	case uiaEnotSupported:
		return fmt.Errorf("%w: the provider does not support this call (0x%08x)", ErrNotSupported, uint32(hr))
	case rpcChangedMode:
		return fmt.Errorf("%w: wrong COM apartment (0x%08x)", ErrUnavailable, uint32(hr))
	default:
		return fmt.Errorf("%w: HRESULT 0x%08x", ErrProtocol, uint32(hr))
	}
}

// initializeCOM initializes a multithreaded apartment on the current locked OS
// thread. The returned release function must run on the same thread.
func initializeCOM() (func(), error) {
	err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
	if err == nil {
		return windows.CoUninitialize, nil
	}
	var errno windows.Errno
	if errors.As(err, &errno) {
		switch uint32(errno) {
		case sFalse:
			// The thread was already initialized; CoUninitialize still balances
			// this successful call.
			return windows.CoUninitialize, nil
		case rpcChangedMode:
			// Another component initialized this thread with an STA. UIA works
			// in either apartment, but the caller must not uninitialize it.
			return func() {}, nil
		}
	}
	return nil, fmt.Errorf("%w: CoInitializeEx failed: %v", ErrUnavailable, err)
}

func createAutomation() (automation, error) {
	var out unsafe.Pointer
	ret, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&out)),
	)
	if failed(ret) || out == nil {
		return automation{}, mapHRESULT(hresult(ret))
	}
	return automation{p: out}, nil
}

// elementFromHandle attaches UIA to the target HWND only. The desktop root
// element is never requested, so observation cannot scan other applications.
func (a automation) elementFromHandle(hwnd uintptr) (element, error) {
	var out unsafe.Pointer
	ret := comCall(a.p, 6, hwnd, uintptr(unsafe.Pointer(&out)))
	if failed(ret) || out == nil {
		return element{}, mapHRESULT(hresult(ret))
	}
	return element{p: out}, nil
}

func (a automation) controlViewWalker() (treeWalker, error) {
	var out unsafe.Pointer
	ret := comCall(a.p, 14, uintptr(unsafe.Pointer(&out)))
	if failed(ret) || out == nil {
		return treeWalker{}, mapHRESULT(hresult(ret))
	}
	return treeWalker{p: out}, nil
}

func (a automation) createCacheRequest() (cacheRequest, error) {
	var out unsafe.Pointer
	ret := comCall(a.p, 20, uintptr(unsafe.Pointer(&out)))
	if failed(ret) || out == nil {
		return cacheRequest{}, mapHRESULT(hresult(ret))
	}
	return cacheRequest{p: out}, nil
}

func (c cacheRequest) addProperty(id int32) error {
	ret := comCall(c.p, 4, uintptr(id))
	if failed(ret) {
		return mapHRESULT(hresult(ret))
	}
	return nil
}

func (c cacheRequest) setFullMode() error {
	ret := comCall(c.p, 11, automationElementModeFull)
	if failed(ret) {
		return mapHRESULT(hresult(ret))
	}
	return nil
}

func (w treeWalker) firstChild(parent element, cache *cacheRequest) (element, error) {
	var out unsafe.Pointer
	var ret uintptr
	if cache != nil {
		ret = comCall(w.p, 11, uintptr(parent.p), uintptr(cache.p), uintptr(unsafe.Pointer(&out)))
	} else {
		ret = comCall(w.p, 5, uintptr(parent.p), uintptr(unsafe.Pointer(&out)))
	}
	if failed(ret) {
		return element{}, mapHRESULT(hresult(ret))
	}
	return element{p: out}, nil
}

func (w treeWalker) nextSibling(current element, cache *cacheRequest) (element, error) {
	var out unsafe.Pointer
	var ret uintptr
	if cache != nil {
		ret = comCall(w.p, 13, uintptr(current.p), uintptr(cache.p), uintptr(unsafe.Pointer(&out)))
	} else {
		ret = comCall(w.p, 7, uintptr(current.p), uintptr(unsafe.Pointer(&out)))
	}
	if failed(ret) {
		return element{}, mapHRESULT(hresult(ret))
	}
	return element{p: out}, nil
}

func clearVariant(v *variant) {
	if v == nil {
		return
	}
	_, _, _ = procVariantClear.Call(uintptr(unsafe.Pointer(v)))
}

func (e element) property(id int32, cached bool) (variant, bool) {
	var v variant
	index := 10 // GetCurrentPropertyValue
	if cached {
		index = 12 // GetCachedPropertyValue
	}
	ret := comCall(e.p, index, uintptr(id), uintptr(unsafe.Pointer(&v)))
	if failed(ret) {
		clearVariant(&v)
		return variant{}, false
	}
	if v.VT == vtEmpty {
		clearVariant(&v)
		return variant{}, false
	}
	return v, true
}

func (e element) boolProperty(id int32, cached bool) bool {
	v, ok := e.property(id, cached)
	if !ok {
		return false
	}
	defer clearVariant(&v)
	return v.VT == vtBool && int16(v.Val) != 0
}

func (e element) intProperty(id int32, cached bool) (int32, bool) {
	v, ok := e.property(id, cached)
	if !ok {
		return 0, false
	}
	defer clearVariant(&v)
	if v.VT != vtI4 {
		return 0, false
	}
	return int32(v.Val), true
}

func (e element) stringProperty(id int32, cached bool) string {
	v, ok := e.property(id, cached)
	if !ok {
		return ""
	}
	defer clearVariant(&v)
	if v.VT != vtBSTR {
		return ""
	}
	ptr := *(*unsafe.Pointer)(unsafe.Pointer(&v.Val))
	if ptr == nil {
		return ""
	}
	return windows.UTF16PtrToString((*uint16)(ptr))
}

// boundingRect reads the physical-pixel rectangle directly (the cached
// variant form is a SAFEARRAY, which the observer does not need).
func (e element) boundingRect() *Rect {
	var r rect32
	ret := comCall(e.p, 43, uintptr(unsafe.Pointer(&r)))
	if failed(ret) {
		return nil
	}
	width := int(r.Right - r.Left)
	height := int(r.Bottom - r.Top)
	if width <= 0 || height <= 0 {
		return nil
	}
	// Minimized/offscreen providers often report sentinel rectangles far outside
	// the virtual desktop. Treat those as "no bounds" instead of normalizing
	// values that cannot point at anything visible.
	if r.Left <= -30000 || r.Top <= -30000 || r.Right >= 30000 || r.Bottom >= 30000 {
		return nil
	}
	return &Rect{X: int(r.Left), Y: int(r.Top), W: width, H: height}
}

// runtimeID returns a bounded textual runtime id used only for the internal
// generation signature. It is never serialized.
func (e element) runtimeID() string {
	var raw unsafe.Pointer
	ret := comCall(e.p, 4, uintptr(unsafe.Pointer(&raw)))
	if failed(ret) || raw == nil {
		return ""
	}
	array := (*safeArray)(raw)
	if array.Dims != 1 || array.Elements == 0 || array.Elements > 64 || array.Data == nil {
		return ""
	}
	values := unsafe.Slice((*int32)(array.Data), int(array.Elements))
	parts := make([]string, len(values))
	for index, value := range values {
		parts[index] = fmt.Sprint(value)
	}
	return strings.Join(parts, ".")
}
