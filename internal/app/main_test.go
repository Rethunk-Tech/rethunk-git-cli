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
	code := lsptest.RunWithoutManagedDaemon(m)
	removeFixtures()
	os.Exit(code)
}
