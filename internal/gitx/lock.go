package gitx

import "os"

// LockFile takes an exclusive OS lock on f without waiting; closing f releases it.
func LockFile(f *os.File) error { return lockFile(f) }

// LockBusy reports whether err is LockFile finding the lock held.
func LockBusy(err error) bool { return lockBusy(err) }
