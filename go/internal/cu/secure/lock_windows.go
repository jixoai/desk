//go:build windows

package secure

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// acquireFileLock takes an exclusive byte-range lock on path+".lock". Windows
// releases the lock when the handle closes, including on process death, so a
// crashed holder cannot leave a permanent residual lock.
func acquireFileLock(path string, wait time.Duration) (func(), error) {
	lockPath := path + ".lock"
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("secure: open lock %s: %w", lockPath, err)
	}
	handle := windows.Handle(file.Fd())
	overlapped := new(windows.Overlapped)
	deadline := time.Now().Add(wait)
	for {
		err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
		if err == nil {
			return func() {
				_ = windows.UnlockFileEx(handle, 0, 1, 0, overlapped)
				_ = file.Close()
			}, nil
		}
		if err != windows.ERROR_LOCK_VIOLATION && err != windows.ERROR_IO_PENDING {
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
