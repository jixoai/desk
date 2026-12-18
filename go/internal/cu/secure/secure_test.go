package secure

import (
	"path/filepath"
	"sync"
	"testing"
)

func TestWithLockSerializesGoroutines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "counter.json")
	counter := 0
	var wg sync.WaitGroup
	for index := 0; index < 50; index++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := WithLock(path, func() error {
				counter++
				return nil
			}); err != nil {
				t.Errorf("WithLock: %v", err)
			}
		}()
	}
	wg.Wait()
	if counter != 50 {
		t.Fatalf("counter = %d, want 50", counter)
	}
}

func TestWithLockReleasesOnReturnAndError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "file.json")
	if err := WithLock(path, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := WithLock(path, func() error { return nil }); err != nil {
		t.Fatalf("second lock: %v", err)
	}
	sentinel := ErrTestFailure
	err := WithLock(path, func() error { return sentinel })
	if err != sentinel {
		t.Fatalf("error = %v, want sentinel", err)
	}
	if err := WithLock(path, func() error { return nil }); err != nil {
		t.Fatalf("lock after error: %v", err)
	}
}

var ErrTestFailure = &testError{}

type testError struct{}

func (*testError) Error() string { return "expected test failure" }
