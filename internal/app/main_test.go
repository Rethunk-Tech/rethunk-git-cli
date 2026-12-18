package app

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv("RGIT_TEST_LAND_SIGINT_DIR"); dir != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := Run(ctx, "test", []string{"-C", dir, "land"}, os.Stdout, os.Stderr)
		stop()
		os.Exit(int(code))
	}
	if os.Getenv("RGIT_TEST_SETTINGS_CACHE") != "" {
		settingsCachePeer(settingsCacheRel)
		os.Exit(0)
	}
	// Keep find's declaration cache and other XDG caches out of the developer's own.
	cache, err := os.MkdirTemp("", "rgit-app-cache-*")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("XDG_CACHE_HOME", cache)
	code := lsptest.RunWithoutManagedDaemon(m)
	_ = os.RemoveAll(cache)
	removeFixtures()
	os.Exit(code)
}
