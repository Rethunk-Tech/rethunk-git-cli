package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

// settingsCacheRel is the cache file under the peer's working directory, so no path crosses the environment.
var settingsCacheRel = filepath.Join("rgit", "github-settings.json")

// settingsCachePeer is the second rgit process: it reports whether the cache's lock is held, and
// when it is free saves an entry of its own.
func settingsCachePeer(path string) {
	c := newGHSettingsCache(nil, path)
	f, err := os.OpenFile(c.lockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = gitx.LockFile(f)
	_ = f.Close()
	if gitx.LockBusy(err) {
		fmt.Println("busy")
		return
	}
	c.update("acme/peer", func(rs *ghRepoSettings) { rs.SquashMerge = &ghFlagEntry{Read: c.now(), Allowed: true} })
	fmt.Println("free")
}

// A second process is held out while one loads, mutates and saves the settings file, and its own save
// afterwards keeps the first one's entry.
func TestSettingsCacheLocksAcrossProcesses(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	path := filepath.Join(home, settingsCacheRel)
	peer := func() string {
		cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // re-runs this test binary
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "RGIT_TEST_SETTINGS_CACHE=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("peer: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	c := newGHSettingsCache(nil, path)
	during := ""
	c.update("acme/demo", func(rs *ghRepoSettings) {
		rs.SquashMerge = &ghFlagEntry{Read: c.now(), Allowed: true}
		during = peer()
	})
	if during != "busy" {
		t.Errorf("peer during the update saw the lock %q; want busy", during)
	}
	if after := peer(); after != "free" {
		t.Fatalf("peer after the update saw the lock %q; want free", after)
	}
	if repos := c.load().Repos; repos["acme/demo"] == nil || repos["acme/peer"] == nil {
		t.Errorf("repos = %v; want both processes' entries", repos)
	}
}
