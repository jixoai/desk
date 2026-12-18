//go:build windows

package uia

import (
	"context"
	"errors"
	"runtime"
	"syscall"
	"testing"
	"unsafe"
)

// TestCOMVtableSlotConstants pins the interface layouts that are otherwise
// invisible to the fake TreeSource tests. A wrong slot makes real UIA calls hit
// the wrong method (for example AddPattern instead of AddProperty) and can
// silently empty the cache.
func TestCOMVtableSlotConstants(t *testing.T) {
	slots := map[string]struct{ got, want int }{
		"Release":                      {comReleaseSlot, 2},
		"ElementFromHandle":            {automationElementFromHandleSlot, 6},
		"ControlViewWalker":            {automationControlViewWalkerSlot, 14},
		"CreateCacheRequest":           {automationCreateCacheRequestSlot, 20},
		"CacheRequest.AddProperty":     {cacheAddPropertySlot, 3},
		"CacheRequest.SetElementMode":  {cacheSetAutomationElementModeSlot, 11},
		"Element.GetRuntimeId":         {elementGetRuntimeIDSlot, 4},
		"Element.GetCurrentProperty":   {elementGetCurrentPropertyValueSlot, 10},
		"Element.GetCachedProperty":    {elementGetCachedPropertyValueSlot, 12},
		"Element.CurrentBoundingRect":  {elementCurrentBoundingRectSlot, 43},
		"TreeWalker.FirstChild":        {treeWalkerFirstChildSlot, 4},
		"TreeWalker.NextSibling":       {treeWalkerNextSiblingSlot, 6},
		"TreeWalker.FirstChildCached":  {treeWalkerFirstChildBuildSlot, 10},
		"TreeWalker.NextSiblingCached": {treeWalkerNextSiblingBuildSlot, 12},
	}
	for name, slot := range slots {
		if slot.got != slot.want {
			t.Fatalf("%s slot = %d, want %d", name, slot.got, slot.want)
		}
	}
}

// TestUIAPropertyIDConstants pins the UIA_*PropertyId values used for states
// and actions. A wrong ID reads an unrelated property (often VT_EMPTY), which
// the fake tree tests cannot detect.
func TestUIAPropertyIDConstants(t *testing.T) {
	properties := map[string]struct{ got, want int32 }{
		"BoundingRectangle":         {propBoundingRectangle, 30001},
		"ControlType":               {propControlType, 30003},
		"Name":                      {propName, 30005},
		"HasKeyboardFocus":          {propHasKeyboardFocus, 30008},
		"IsKeyboardFocusable":       {propIsKeyboardFocusable, 30009},
		"IsEnabled":                 {propIsEnabled, 30010},
		"AutomationId":              {propAutomationID, 30011},
		"ClassName":                 {propClassName, 30012},
		"IsPassword":                {propIsPassword, 30019},
		"IsOffscreen":               {propIsOffscreen, 30022},
		"IsRequiredForForm":         {propIsRequiredForForm, 30025},
		"IsExpandCollapseAvailable": {propIsExpandCollapseAvailable, 30028},
		"IsInvokeAvailable":         {propIsInvokePatternAvailable, 30031},
		"IsScrollAvailable":         {propIsScrollPatternAvailable, 30034},
		"IsScrollItemAvailable":     {propIsScrollItemAvailable, 30035},
		"IsSelectionItemAvailable":  {propIsSelectionItemAvailable, 30036},
		"IsToggleAvailable":         {propIsTogglePatternAvailable, 30041},
		"IsValueAvailable":          {propIsValuePatternAvailable, 30043},
		"ValueValue":                {propValueValue, 30045},
		"ValueIsReadOnly":           {propIsReadOnly, 30046},
		"ExpandCollapseState":       {propExpandCollapseState, 30070},
		"SelectionItemIsSelected":   {propSelectionItemIsSelected, 30079},
		"ToggleState":               {propToggleState, 30086},
	}
	for name, property := range properties {
		if property.got != property.want {
			t.Fatalf("%s property id = %d, want %d", name, property.got, property.want)
		}
	}
}

// TestComCallIndexesVtable builds an in-memory fake COM object whose vtable
// returns its own slot index, proving comCall indexes the vtable exactly.
func TestComCallIndexesVtable(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the synthetic stdcall vtable is only defined for windows/amd64")
	}
	const slotCount = 32
	table := make([]uintptr, slotCount)
	for index := 0; index < slotCount; index++ {
		slot := index
		table[index] = syscall.NewCallback(func(a, b, c, d uintptr) uintptr {
			return uintptr(slot)
		})
	}
	var object [1]unsafe.Pointer
	object[0] = unsafe.Pointer(&table[0])
	obj := unsafe.Pointer(&object[0])
	for index := 0; index < 20; index++ {
		if got := int(comCall(obj, index)); got != index {
			t.Fatalf("comCall slot %d returned %d", index, got)
		}
	}
}

func testElement() element {
	return element{p: unsafe.Pointer(new(byte))}
}

// TestWalkFirstLevelReleasesOnceOnSiblingUnavailable covers the path that
// previously double-released the current element when GetNextSiblingElement
// returned UIA_E_ELEMENTNOTAVAILABLE.
func TestWalkFirstLevelReleasesOnceOnSiblingUnavailable(t *testing.T) {
	releases, visits := 0, 0
	ops := elementOps{
		first: func() (element, error) { return testElement(), nil },
		next: func(element) (element, error) {
			return element{}, ErrNoTarget
		},
		release: func(element) { releases++ },
		visit:   func(element) { visits++ },
	}
	if err := walkFirstLevel(context.Background(), ops, 10); err != nil {
		t.Fatalf("walk = %v", err)
	}
	if releases != 1 {
		t.Fatalf("releases = %d, want 1", releases)
	}
	if visits != 1 {
		t.Fatalf("visits = %d, want 1", visits)
	}
}

func TestWalkFirstLevelReleasesOnceOnContextCancel(t *testing.T) {
	releases := 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ops := elementOps{
		first:   func() (element, error) { return testElement(), nil },
		next:    func(element) (element, error) { return element{}, nil },
		release: func(element) { releases++ },
		visit:   func(element) { t.Fatal("cancelled walk must not visit") },
	}
	if err := walkFirstLevel(ctx, ops, 10); err == nil {
		t.Fatal("cancelled walk must return an error")
	}
	if releases != 1 {
		t.Fatalf("releases = %d, want 1", releases)
	}
}

func TestWalkFirstLevelPropagatesFirstError(t *testing.T) {
	ops := elementOps{
		first:   func() (element, error) { return element{}, ErrNoTarget },
		next:    func(element) (element, error) { return element{}, nil },
		release: func(element) { t.Fatal("nothing to release") },
		visit:   func(element) { t.Fatal("nothing to visit") },
	}
	if err := walkFirstLevel(context.Background(), ops, 10); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("walk err = %v", err)
	}
}

func TestRectFromBoundsRoundsToNearestPixel(t *testing.T) {
	rect := rectFromBounds(10.6, 20.4, 30.5, 40.5)
	if rect == nil {
		t.Fatal("expected a rectangle")
	}
	if rect.X != 11 || rect.Y != 20 || rect.W != 31 || rect.H != 41 {
		t.Fatalf("rect = %+v", rect)
	}
	if got := rectFromBounds(0, 0, 0.4, 10); got != nil {
		t.Fatalf("sub-pixel width must round to empty: %+v", got)
	}
	if got := rectFromBounds(-32000, 0, 10, 10); got != nil {
		t.Fatalf("sentinel rectangle must be dropped: %+v", got)
	}
}
