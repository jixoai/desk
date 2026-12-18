//go:build windows

package secure

import (
	"fmt"
	"os/exec"
	"os/user"
	"strings"
)

// applyUserOnlyACL removes inherited ACEs and grants full control only to the
// current user. Windows ACLs are the equivalent of 0700/0600.
func applyUserOnlyACL(path string, directory bool) error {
	current, err := user.Current()
	if err != nil {
		return fmt.Errorf("resolve current user: %w", err)
	}
	identity := strings.TrimSpace(current.Username)
	if identity == "" {
		return fmt.Errorf("current user has no username")
	}
	rights := "(F)"
	if directory {
		rights = "(OI)(CI)(F)"
	}
	output, err := exec.Command("icacls.exe", path, "/inheritance:r", "/grant:r", identity+":"+rights).CombinedOutput()
	if err != nil {
		return fmt.Errorf("icacls %s: %w: %s", path, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func syncDir(string) {
	// Windows cannot fsync a directory handle through os.File; rename is atomic
	// on NTFS and the file itself was fsynced before the rename.
}
