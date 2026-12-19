// Package secure creates user-private directories and writes files atomically.
//
// POSIX uses 0700/0600. Windows has no equivalent mode bits, so the directory
// is protected with an explicit ACL that grants only the current user; files
// then inherit that ACL. Files are written through a temp file in the same
// directory followed by rename, so a crash cannot leave a truncated file.
package secure

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// EnsurePrivateDir creates path (and parents) and restricts it to the current
// user. It is safe to call repeatedly.
func EnsurePrivateDir(path string) error {
	if path == "" {
		return errors.New("secure: empty directory path")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("secure: create %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("secure: chmod %s: %w", path, err)
	}
	if err := applyUserOnlyACL(path, true); err != nil {
		return fmt.Errorf("secure: protect %s: %w", path, err)
	}
	return nil
}

// WriteFileAtomic writes data to path via temp file + rename and fsyncs both
// the file and (best effort) its directory.
func WriteFileAtomic(path string, data []byte) error {
	if path == "" {
		return errors.New("secure: empty file path")
	}
	dir := filepath.Dir(path)
	if err := EnsurePrivateDir(dir); err != nil {
		return err
	}

	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return fmt.Errorf("secure: random temp suffix: %w", err)
	}
	temp := filepath.Join(dir, fmt.Sprintf(".%s.%d.%s.tmp", filepath.Base(path), os.Getpid(), hex.EncodeToString(suffix[:])))

	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("secure: create temp for %s: %w", path, err)
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(temp)
	}
	if _, err := file.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("secure: write temp for %s: %w", path, err)
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("secure: fsync temp for %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("secure: close temp for %s: %w", path, err)
	}
	if err := os.Chmod(temp, 0o600); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("secure: chmod temp for %s: %w", path, err)
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return fmt.Errorf("secure: rename temp to %s: %w", path, err)
	}
	syncDir(dir)
	return nil
}

// ReadFile returns the file contents and whether it exists.
func ReadFile(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// WithLock serializes read-modify-write sequences between processes sharing the
// same secure directory. An in-process mutex serializes goroutines; an OS file
// lock (released automatically if the holder dies) serializes processes.
func WithLock(path string, fn func() error) error {
	return WithLockTimeout(path, 10*time.Second, fn)
}

// WithLockTimeout is WithLock with a bounded wait for the cross-process lock.
// Lease-bearing callers use a wait shorter than their TTL so a stuck lock is a
// fail-closed error before the lease silently expires.
func WithLockTimeout(path string, wait time.Duration, fn func() error) error {
	if wait <= 0 {
		wait = 10 * time.Second
	}
	if err := EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	local := localLock(path)
	if !acquireLocalLock(local, wait) {
		return fmt.Errorf("secure: timed out waiting for local lock %s", path)
	}
	defer local.Unlock()

	release, err := acquireFileLock(path, wait)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// acquireLocalLock bounds same-process contention too. Without it a hung
// operation holding the local mutex would block lease renewals indefinitely,
// even though the cross-process lock has a wait bound.
func acquireLocalLock(lock *sync.Mutex, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if lock.TryLock() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

var lockRegistry sync.Map

func localLock(path string) *sync.Mutex {
	value, _ := lockRegistry.LoadOrStore(path, &sync.Mutex{})
	return value.(*sync.Mutex)
}
