//go:build !windows

package app

import (
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// notifyDrain sets draining on SIGUSR1, so land finishes the repo in flight and starts no more.
func notifyDrain(draining *atomic.Bool) {
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	go func() {
		<-usr1
		draining.Store(true)
	}()
}
