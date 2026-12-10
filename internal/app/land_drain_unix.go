//go:build !windows

package app

import (
	"context"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// notifyDrain sets draining on SIGUSR1, so land finishes the repo in flight and starts no more.
// The registration ends with ctx; the returned channel closes once it has.
func notifyDrain(ctx context.Context, draining *atomic.Bool) <-chan struct{} {
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer signal.Stop(usr1)
		select {
		case <-usr1:
			draining.Store(true)
		case <-ctx.Done():
		}
	}()
	return done
}
