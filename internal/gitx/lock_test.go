package gitx

import (
	"path/filepath"
	"testing"
)

func TestLockContentionMatchesStderrAfterRelease(t *testing.T) {
	t.Parallel()
	lock := filepath.Join(t.TempDir(), "index.lock")
	held := &GitError{Stderr: []byte("fatal: Unable to create '" + filepath.ToSlash(lock) + "': File exists.")}
	if !lockContention(held, lock) {
		t.Error("stderr naming the released lock: want contention")
	}
	if lockContention(&GitError{Stderr: []byte("fatal: bad object")}, lock) {
		t.Error("unrelated error: want no contention")
	}
}
