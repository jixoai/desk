//go:build windows && arm64

package uia

import "unsafe"

const patternActionsSupported = true

// callGetCurrentPattern passes the 16-byte PATTERNID GUID by value in two
// general-purpose registers (x1/x2) with the out pointer in x3, matching the
// Windows ARM64 composite ABI. Passing a pointer here (the x64 form) would make
// every Pattern acquisition fail or write through a bogus pointer.
func callGetCurrentPattern(object unsafe.Pointer, iid *guid, out *unsafe.Pointer) uintptr {
	first, second := guidWords(*iid)
	return comCall(object, elementGetCurrentPatternSlot,
		uintptr(first),
		uintptr(second),
		uintptr(unsafe.Pointer(out)))
}
