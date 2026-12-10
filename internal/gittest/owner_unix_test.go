//go:build !windows

package gittest

import (
	"os"
	"syscall"
	"testing"
)

func TestCheckTemplateOwnerRefusesForeign(t *testing.T) {
	t.Parallel()
	uid := os.Getuid()
	if uid == 0 {
		dir := t.TempDir()
		if err := os.Chown(dir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if err := checkTemplateOwner(dir); err == nil {
			t.Fatal("checkTemplateOwner = nil for a foreign-owned dir; want refuse")
		}
		return
	}
	for _, p := range []string{"/usr", "/bin", "/etc"} {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) == uid {
			continue
		}
		if err := checkTemplateOwner(p); err == nil {
			t.Fatalf("checkTemplateOwner(%s) = nil; want refuse", p)
		}
		return
	}
	t.Skip("no foreign-owned directory among /usr /bin /etc")
}
