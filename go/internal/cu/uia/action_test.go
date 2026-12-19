package uia

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type fakeDriver struct {
	calls            []string
	state            int32
	fail             error
	failAcquire      bool
	scrollHorizontal []int32
	scrollVertical   []int32
}

func (d *fakeDriver) invoke() error {
	d.calls = append(d.calls, "invoke")
	return d.fail
}
func (d *fakeDriver) selectItem() error {
	d.calls = append(d.calls, "select")
	return d.fail
}
func (d *fakeDriver) toggle() error {
	d.calls = append(d.calls, "toggle")
	return d.fail
}
func (d *fakeDriver) expandCollapseState() (int32, error) {
	d.calls = append(d.calls, "state")
	return d.state, d.fail
}
func (d *fakeDriver) expand() error {
	d.calls = append(d.calls, "expand")
	return d.fail
}
func (d *fakeDriver) collapse() error {
	d.calls = append(d.calls, "collapse")
	return d.fail
}
func (d *fakeDriver) scroll(horizontal, vertical int32) error {
	d.calls = append(d.calls, "scroll")
	d.scrollHorizontal = append(d.scrollHorizontal, horizontal)
	d.scrollVertical = append(d.scrollVertical, vertical)
	return d.fail
}
func (d *fakeDriver) scrollIntoView() error {
	d.calls = append(d.calls, "scroll_into_view")
	return d.fail
}
func (d *fakeDriver) setValue(text string) error {
	d.calls = append(d.calls, "set_value:"+text)
	return d.fail
}

type fakeAccess struct {
	driver    *fakeDriver
	err       error
	names     []string
	onAcquire func()
}

func (a *fakeAccess) acquire(name string) (patternDriver, error) {
	a.names = append(a.names, name)
	if a.err != nil {
		return nil, a.err
	}
	if a.onAcquire != nil {
		a.onAcquire()
	}
	return a.driver, nil
}

func TestWalkToNthUsesObservationDFOrder(t *testing.T) {
	children := map[int][]int{0: {1, 2}, 1: {3, 4}, 2: {5}}
	releases := map[int]int{}
	ops := nthOps[int]{
		first: func(parent int) (int, error) {
			if values := children[parent]; len(values) > 0 {
				return values[0], nil
			}
			return -1, nil
		},
		next: func(current int) (int, error) {
			for _, values := range children {
				for index, value := range values {
					if value == current {
						if index+1 < len(values) {
							return values[index+1], nil
						}
						return -1, nil
					}
				}
			}
			return -1, nil
		},
		release: func(current int) { releases[current]++ },
		valid:   func(current int) bool { return current >= 0 },
	}
	root := 0
	cases := []struct {
		index int
		want  int
	}{{0, 1}, {1, 3}, {2, 4}, {3, 2}, {4, 5}}
	for _, tc := range cases {
		releases = map[int]int{}
		got, err := walkToNth(context.Background(), ops, root, tc.index)
		if err != nil || got != tc.want {
			t.Fatalf("index %d = %d, %v; want %d", tc.index, got, err, tc.want)
		}
		for element, count := range releases {
			if count > 1 {
				t.Fatalf("element %d released %d times", element, count)
			}
		}
	}
	if _, err := walkToNth(context.Background(), ops, root, 5); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("missing ordinal err = %v", err)
	}
}

func TestWalkToNthPropagatesSiblingFailure(t *testing.T) {
	ops := nthOps[int]{
		first: func(parent int) (int, error) {
			if parent == 0 {
				return 1, nil
			}
			return -1, nil
		},
		next: func(int) (int, error) {
			return -1, ErrNoTarget
		},
		release: func(int) {},
		valid:   func(current int) bool { return current >= 0 },
	}
	if _, err := walkToNth(context.Background(), ops, 0, 2); !errors.Is(err, ErrNoTarget) {
		t.Fatalf("err = %v", err)
	}
}

func TestWalkToNthHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	released := 0
	ops := nthOps[int]{
		first:   func(int) (int, error) { return 1, nil },
		next:    func(int) (int, error) { return -1, nil },
		release: func(int) { released++ },
		valid:   func(current int) bool { return current >= 0 },
	}
	if _, err := walkToNth(ctx, ops, 0, 0); err == nil {
		t.Fatal("cancelled walk returned no error")
	}
	if released != 0 {
		t.Fatalf("released = %d", released)
	}
}

func TestScrollAmountsUseCorrectWindowsEnum(t *testing.T) {
	cases := []struct {
		direction  string
		horizontal int32
		vertical   int32
	}{
		{"up", scrollAmountNoAmount, scrollAmountSmallDecrement},
		{"down", scrollAmountNoAmount, scrollAmountSmallIncrement},
		{"left", scrollAmountSmallDecrement, scrollAmountNoAmount},
		{"right", scrollAmountSmallIncrement, scrollAmountNoAmount},
	}
	for _, tc := range cases {
		horizontal, vertical, err := scrollAmounts(tc.direction)
		if err != nil {
			t.Fatalf("%s: %v", tc.direction, err)
		}
		if horizontal != tc.horizontal || vertical != tc.vertical {
			t.Fatalf("%s = (%d,%d), want (%d,%d)", tc.direction, horizontal, vertical, tc.horizontal, tc.vertical)
		}
	}
	if _, _, err := scrollAmounts("diagonal"); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("invalid direction err = %v", err)
	}
	if scrollAmountLargeDecrement != 0 || scrollAmountSmallDecrement != 1 || scrollAmountNoAmount != 2 ||
		scrollAmountLargeIncrement != 3 || scrollAmountSmallIncrement != 4 {
		t.Fatal("ScrollAmount enum values do not match UIA")
	}
}

func TestGUIDWordsPackBothHalves(t *testing.T) {
	value := guid{Data1: 0x11223344, Data2: 0x5566, Data3: 0x7788, Data4: [8]byte{0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x00}}
	first, second := guidWords(value)
	if first != 0x7788556611223344 {
		t.Fatalf("first word = 0x%016x", first)
	}
	if second != 0x00ffeeddccbbaa99 {
		t.Fatalf("second word = 0x%016x", second)
	}
}

func TestIdentityMatchesRequiresRoleSensitiveAndStableFields(t *testing.T) {
	node := Node{Role: "button", Name: "Save", ClassName: "Button", AutomationID: "1"}
	if !identityMatches(node, ActionIdentity{Role: "button", Name: "Save", ClassName: "Button"}) {
		t.Fatal("matching identity rejected")
	}
	if identityMatches(node, ActionIdentity{Role: "button", Name: "Save", ClassName: "Other"}) {
		t.Fatal("class mismatch accepted")
	}
	if identityMatches(node, ActionIdentity{Role: "button", Name: "Save", Sensitive: true}) {
		t.Fatal("sensitive mismatch accepted")
	}
	if identityMatches(node, ActionIdentity{Role: "edit"}) {
		t.Fatal("role mismatch accepted")
	}
	if identityMatches(Node{Role: "button"}, ActionIdentity{Role: "button"}) {
		t.Fatal("element without stable identity accepted")
	}
	if !identityMatches(Node{Role: "button", AutomationID: "7"}, ActionIdentity{Role: "button", AutomationID: "7"}) {
		t.Fatal("automation id identity rejected")
	}
}

func TestExecutePatternClickAndSetValue(t *testing.T) {
	t.Run("click-invoke", func(t *testing.T) {
		driver := &fakeDriver{}
		result, err := executePattern(context.Background(), Node{Role: "button", Actions: []string{"invoke"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "click"})
		if err != nil || result == nil || !result.Injected || result.Pattern != "invoke" {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if len(driver.calls) != 1 || driver.calls[0] != "invoke" {
			t.Fatalf("calls = %+v", driver.calls)
		}
	})
	t.Run("click-select-fallback", func(t *testing.T) {
		driver := &fakeDriver{}
		result, err := executePattern(context.Background(), Node{Role: "list_item", Actions: []string{"select"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "click"})
		if err != nil || result == nil || result.Pattern != "select" || !result.Injected {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if driver.calls[0] != "select" {
			t.Fatalf("calls = %+v", driver.calls)
		}
	})
	t.Run("set-value", func(t *testing.T) {
		driver := &fakeDriver{}
		result, err := executePattern(context.Background(), Node{Role: "edit", Sensitive: true, Actions: []string{"set_value"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "set_value", Text: "secret"})
		if err != nil || result == nil || !result.Injected || !result.Sensitive {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if len(driver.calls) != 1 || driver.calls[0] != "set_value:secret" {
			t.Fatalf("calls = %+v", driver.calls)
		}
	})
	t.Run("acquire-failure-not-injected", func(t *testing.T) {
		access := &fakeAccess{err: fmt.Errorf("%w: gone", ErrNoTarget)}
		result, err := executePattern(context.Background(), Node{Role: "button", Actions: []string{"invoke"}}, access, ActionRequest{Action: "click"})
		if result != nil || !errors.Is(err, ErrNoTarget) {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("method-failure-is-injected", func(t *testing.T) {
		driver := &fakeDriver{fail: ErrProtocol}
		result, err := executePattern(context.Background(), Node{Role: "button", Actions: []string{"invoke"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "click"})
		if result == nil || !result.Injected || !errors.Is(err, ErrProtocol) {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
}

func TestExecutePatternInvokeMappings(t *testing.T) {
	cases := []struct {
		pattern  string
		action   string
		call     string
		reported string
	}{
		{"invoke", "invoke", "invoke", "invoke"},
		{"click", "invoke", "invoke", "invoke"},
		{"select", "select", "select", "select"},
		{"toggle", "toggle", "toggle", "toggle"},
		{"scroll_into_view", "scroll_into_view", "scroll_into_view", "scroll_into_view"},
	}
	for _, tc := range cases {
		t.Run(tc.pattern, func(t *testing.T) {
			driver := &fakeDriver{}
			result, err := executePattern(context.Background(), Node{Role: "button", Actions: []string{tc.action}}, &fakeAccess{driver: driver}, ActionRequest{Action: "invoke", Pattern: tc.pattern})
			if err != nil || result == nil || !result.Injected || result.Pattern != tc.reported {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			if len(driver.calls) != 1 || driver.calls[0] != tc.call {
				t.Fatalf("calls = %+v", driver.calls)
			}
		})
	}
	t.Run("set_value-rejected", func(t *testing.T) {
		driver := &fakeDriver{}
		result, err := executePattern(context.Background(), Node{Role: "edit", Actions: []string{"set_value"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "invoke", Pattern: "set_value"})
		if result != nil || !errors.Is(err, ErrNotSupported) {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if len(driver.calls) != 0 {
			t.Fatalf("calls = %+v", driver.calls)
		}
	})
	t.Run("disabled-rejected", func(t *testing.T) {
		driver := &fakeDriver{}
		result, err := executePattern(context.Background(), Node{Role: "button", States: []string{"disabled"}, Actions: []string{"invoke"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "click"})
		if result != nil || !errors.Is(err, ErrNotSupported) {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if len(driver.calls) != 0 {
			t.Fatalf("disabled element reached a Pattern: %+v", driver.calls)
		}
	})
}

func TestExecutePatternExpandCollapseAndScroll(t *testing.T) {
	t.Run("expand", func(t *testing.T) {
		driver := &fakeDriver{state: expandCollapseStateCollapsed}
		result, err := executePattern(context.Background(), Node{Role: "tree_item", Actions: []string{"expand_collapse"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "invoke", Pattern: "expand_collapse"})
		if err != nil || result == nil || !result.Injected {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if driver.calls[len(driver.calls)-1] != "expand" {
			t.Fatalf("calls = %+v", driver.calls)
		}
	})
	t.Run("collapse", func(t *testing.T) {
		driver := &fakeDriver{state: expandCollapseStateExpanded}
		_, err := executePattern(context.Background(), Node{Role: "tree_item", Actions: []string{"expand_collapse"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "invoke", Pattern: "expand_collapse"})
		if err != nil {
			t.Fatal(err)
		}
		if driver.calls[len(driver.calls)-1] != "collapse" {
			t.Fatalf("calls = %+v", driver.calls)
		}
	})
	t.Run("scroll", func(t *testing.T) {
		driver := &fakeDriver{}
		result, err := executePattern(context.Background(), Node{Role: "pane", Actions: []string{"scroll"}}, &fakeAccess{driver: driver}, ActionRequest{Action: "scroll", Direction: "down", Amount: 3})
		if err != nil || result == nil || !result.Injected {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		if len(driver.calls) != 3 {
			t.Fatalf("calls = %+v", driver.calls)
		}
		for index := range driver.calls {
			if driver.scrollHorizontal[index] != scrollAmountNoAmount || driver.scrollVertical[index] != scrollAmountSmallIncrement {
				t.Fatalf("scroll %d = (%d,%d)", index, driver.scrollHorizontal[index], driver.scrollVertical[index])
			}
		}
	})
	t.Run("scroll-acquire-failure", func(t *testing.T) {
		access := &fakeAccess{err: ErrNotSupported}
		result, err := executePattern(context.Background(), Node{Role: "pane", Actions: []string{"scroll"}}, access, ActionRequest{Action: "scroll", Direction: "up", Amount: 1})
		if result != nil || !errors.Is(err, ErrNotSupported) {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("scroll-cancelled-before-call-not-injected", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		driver := &fakeDriver{}
		access := &fakeAccess{driver: driver, onAcquire: cancel}
		result, err := executePattern(ctx, Node{Role: "pane", Actions: []string{"scroll"}}, access, ActionRequest{Action: "scroll", Direction: "down", Amount: 1})
		if err == nil {
			t.Fatal("cancelled scroll returned no error")
		}
		if result == nil || result.Injected {
			t.Fatalf("cancelled-before-call result = %+v", result)
		}
		if len(driver.calls) != 0 {
			t.Fatalf("scroll was called after cancellation: %+v", driver.calls)
		}
	})
}
