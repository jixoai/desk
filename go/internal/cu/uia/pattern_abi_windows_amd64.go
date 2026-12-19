//go:build windows && amd64

package uia

import "unsafe"

const patternActionsSupported = true

// callGetCurrentPattern passes the 16-byte PATTERNID GUID by reference, which
// is the Windows x64 variadic/method ABI convention for a composite larger than
// 8 bytes (a pointer to caller-allocated storage).
func callGetCurrentPattern(object unsafe.Pointer, iid *guid, out *unsafe.Pointer) uintptr {
	return comCall(object, elementGetCurrentPatternSlot,
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(out)))
}
