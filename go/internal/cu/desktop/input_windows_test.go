//go:build windows

package desktop

import (
	"errors"
	"strconv"
	"testing"
	"unsafe"
)

func TestPhysicalInputClassification(t *testing.T) {
	if !physicalKeyboardEvent(0) || physicalKeyboardEvent(llkhfInjected) {
		t.Fatal("keyboard injected flag classification is wrong")
	}
	if !physicalMouseEvent(0) || physicalMouseEvent(llmhfInjected) {
		t.Fatal("mouse injected flag classification is wrong")
	}
	if !keyboardMessageDown(0x0100) || !keyboardMessageDown(0x0104) || keyboardMessageDown(0x0101) {
		t.Fatal("keydown message classification is wrong")
	}
	for _, wparam := range []uintptr{0x0200, 0x0201, 0x0204, 0x0207, 0x020A} {
		if !mouseMessageDown(wparam) {
			t.Fatalf("wparam %#x should notify", wparam)
		}
	}
	if mouseMessageDown(0x0202) {
		t.Fatal("mouse up must not notify")
	}
}

func TestInjectionOccurredRequiresProof(t *testing.T) {
	if InjectionOccurred(nil) {
		t.Fatal("nil error must not count as injected")
	}
	if InjectionOccurred(&InjectionError{Err: errors.New("blocked"), Injected: false}) {
		t.Fatal("explicit injected=false must be not_delivered")
	}
	if !InjectionOccurred(&InjectionError{Err: errors.New("half"), Injected: true}) {
		t.Fatal("explicit injected=true must be uncertain")
	}
	if !InjectionOccurred(errors.New("unknown")) {
		t.Fatal("unknown errors must be treated as injected")
	}
}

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
