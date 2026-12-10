//go:build windows

package app

import (
	"context"
	"sync/atomic"
)

// notifyDrain is a no-op: Windows has no SIGUSR1, so land there drains only by finishing.
func notifyDrain(context.Context, *atomic.Bool) <-chan struct{} { return nil }
