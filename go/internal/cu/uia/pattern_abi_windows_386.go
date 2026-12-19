//go:build windows && 386

package uia

import (
	"encoding/binary"
	"unsafe"
)

// callGetCurrentPattern passes the 16-byte GUID by value on the 32-bit stack.
func callGetCurrentPattern(object unsafe.Pointer, iid *guid, out *unsafe.Pointer) uintptr {
	second := binary.LittleEndian.Uint32(iid.Data4[0:4])
	third := binary.LittleEndian.Uint32(iid.Data4[4:8])
	combined := uint32(iid.Data2) | uint32(iid.Data3)<<16
	return comCall(object, elementGetCurrentPatternSlot,
		uintptr(iid.Data1),
		uintptr(combined),
		uintptr(second),
		uintptr(third),
		uintptr(unsafe.Pointer(out)))
}
