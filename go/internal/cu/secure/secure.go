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
// same secure directory. The lock is a sibling file created with O_EXCL. A
// stale lock (holder died) is reclaimed after staleAfter.
func WithLock(path string, fn func() error) error {
	if err := EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	lockPath := path + ".lock"
	deadline := time.Now().Add(3 * time.Second)
	for {
		file, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(file, "%d %d\n", os.Getpid(), time.Now().UnixNano())
			_ = file.Close()
			defer func() { _ = os.Remove(lockPath) }()
			return fn()
		}
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("secure: lock %s: %w", path, err)
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > 30*time.Second {
			// Best effort: the holder is presumed dead. A racing remover is harmless.
			_ = os.Remove(lockPath)
			continue
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("secure: timed out waiting for lock %s", path)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
