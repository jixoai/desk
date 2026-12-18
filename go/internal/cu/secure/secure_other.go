//go:build !windows

package secure

import "os"

func applyUserOnlyACL(string, bool) error { return nil }

func syncDir(path string) {
	dir, err := os.Open(path)
	if err != nil {
		return
	}
	defer dir.Close()
	_ = dir.Sync()
}
