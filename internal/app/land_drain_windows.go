package app

import "sync/atomic"

// notifyDrain is a no-op: Windows has no SIGUSR1, so land there drains only by finishing.
func notifyDrain(*atomic.Bool) {}
