//go:build !windows

package app

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestNotifyDrainEndsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var draining atomic.Bool
	done := notifyDrain(ctx, &draining)
	cancel()
	<-done
	if draining.Load() {
		t.Fatal("draining set without a signal")
	}
}
