//go:build !windows

package gittest

import (
	"fmt"
	"os"
	"syscall"
)

// checkTemplateOwner refuses a shared-host template directory owned by
// someone else before git init --template copies it in.
func checkTemplateOwner(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("git template %s: missing owner metadata", dir)
	}
	if int(stat.Uid) != os.Getuid() {
		return fmt.Errorf("git template %s is owned by uid %d, not %d", dir, stat.Uid, os.Getuid())
	}
	return nil
}
