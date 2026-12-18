//go:build windows

package desktop

import (
	"strconv"
	"testing"
	"unsafe"
)

func TestInputStructMatchesWindowsABI(t *testing.T) {
	expectedSize := uintptr(40)
	expectedOffset := uintptr(8)
	if strconv.IntSize == 32 {
		expectedSize = 28
		expectedOffset = 4
	}
	if size := unsafe.Sizeof(input{}); size != expectedSize {
		t.Fatalf("INPUT size = %d, want %d", size, expectedSize)
	}
	if offset := unsafe.Offsetof(input{}.Data); offset != expectedOffset {
		t.Fatalf("INPUT union offset = %d, want %d", offset, expectedOffset)
	}
}

func TestResolveKeysCoversContractKeys(t *testing.T) {
	cases := map[string]uint16{
		"enter": 0x0D,
		"ctrl":  0x11,
		"shift": 0x10,
		"alt":   0x12,
		"esc":   0x1B,
		"space": 0x20,
		"left":  0x25,
		"f12":   0x7B,
		"s":     'S',
		"7":     '7',
	}
	for key, vk := range cases {
		specs, err := resolveKeys([]string{key})
		if err != nil {
			t.Fatalf("resolve %q: %v", key, err)
		}
		if len(specs) != 1 || specs[0].vk != vk {
			t.Fatalf("resolve %q = %+v", key, specs)
		}
	}
	if _, err := resolveKeys([]string{"not-a-key"}); err == nil {
		t.Fatal("unknown key must be rejected")
	}
}

func TestResolveKeysMarksExtendedKeys(t *testing.T) {
	specs, err := resolveKeys([]string{"left", "home"})
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range specs {
		if spec.flags&keyEventExtended == 0 {
			t.Fatalf("extended key missing flag: %+v", spec)
		}
	}
}
