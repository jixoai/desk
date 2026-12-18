//go:build !windows

package secure

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// acquireFileLock takes a non-blocking flock on path+".lock". The kernel drops
// the lock when the file descriptor closes, including on process death.
func acquireFileLock(path string, wait time.Duration) (func(), error) {
	lockPath := path + ".lock"
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("secure: open lock %s: %w", lockPath, err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("secure: lock %s: %w", lockPath, err)
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, fmt.Errorf("secure: timed out waiting for lock %s", lockPath)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
