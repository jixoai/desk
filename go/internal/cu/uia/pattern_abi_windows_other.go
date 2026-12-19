//go:build windows && !amd64 && !arm64

package uia

import "unsafe"

// Pattern actions are only implemented for windows/amd64 and windows/arm64.
// Other Windows architectures advertise no Pattern capability and fail closed.
const patternActionsSupported = false

// callGetCurrentPattern is unsupported on this architecture. Returning E_NOTIMPL
// produces a typed protocol failure instead of calling through a wrong ABI.
func callGetCurrentPattern(unsafe.Pointer, *guid, *unsafe.Pointer) uintptr {
	return uintptr(uint32(0x80004001))
}
