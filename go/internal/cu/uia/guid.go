package uia

// guid mirrors the Windows GUID layout. It is kept cross-platform so GUID word
// packing (ARM64 composite ABI) can be unit-tested without Windows.
type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}
