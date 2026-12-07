//go:build !windows

package release

import (
	"fmt"
	"os"
)

func checkLocalPath(string) error { return nil }

func mkdirPrivate(path string) error { return os.Mkdir(path, 0700) }

func checkPermissions(path string, info os.FileInfo) error {
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected owner-only permissions: %s", path)
	}
	return nil
}
