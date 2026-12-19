//go:build windows && !amd64 && !arm64 && !386

package uia

import "unsafe"

// callGetCurrentPattern is unsupported on this architecture. Returning E_NOTIMPL
// produces a typed protocol failure instead of calling through a wrong ABI.
func callGetCurrentPattern(unsafe.Pointer, *guid, *unsafe.Pointer) uintptr {
	return uintptr(uint32(0x80004001))
}
