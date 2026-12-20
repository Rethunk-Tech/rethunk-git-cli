package lsp

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

// shortTempDir returns a fresh, short-named temp directory, cleaned up when
// t completes. Unlike t.TempDir(), its name does not embed the calling
// test's own name -- needed wherever a path built from it is bound as a
// unix socket, which is capped at ~108 bytes (sun_path) on Linux and can
// overflow once a long test name and privateSocketDir's own "rgit-<uid>"
// subdirectory are both appended to it. The short name lives under
// os.TempDir() ($TMPDIR, else the platform default), not a hardcoded /tmp,
// so a RAM-backed default tmpfs is not the only place a killed test can
// leave a symlink.
var shortTempDirSeq atomic.Uint64

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	link := filepath.Join(os.TempDir(), fmt.Sprintf("rgit-lsp-test-%d-%d", os.Getpid(), shortTempDirSeq.Add(1)))
	if err := os.Symlink(dir, link); err != nil {
		t.Fatalf("create short temp symlink: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
			t.Errorf("remove short temp symlink: %v", err)
		}
	})
	return link
}

func TestShortTempDirHonoursTMPDIRAndCleansUp(t *testing.T) {
	// cannot Parallel because t.Setenv("TMPDIR", ...) below
	root := t.TempDir()
	t.Setenv("TMPDIR", root)

	var link string
	t.Run("create", func(t *testing.T) {
		t.Setenv("TMPDIR", root)
		link = shortTempDir(t)
		if filepath.Dir(link) != root {
			t.Errorf("shortTempDir() parent = %q; want TMPDIR %q", filepath.Dir(link), root)
		}
	})
	if link == "" {
		return
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("shortTempDir() leftover %q after the creating test ended: %v", link, err)
	}
}

// writeStaleLock creates sockPath's lock file already backdated past
// staleLockAge -- the shape trySpawnDaemon's stale-lock recovery path
// exists for: a lock left behind by a process that died before its own
// deferred cleanup ran.
func writeStaleLock(t *testing.T, sockPath string) {
	t.Helper()
	lockPath := sockPath + ".lock"
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-2 * staleLockAge)
	if err := os.Chtimes(lockPath, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
}

// TestAcquireSpawnLock_FreshLockIsLeftAlone covers the "another invocation is
// already spawning" branch: a lock younger than staleLockAge must survive
// untouched, or a burst of concurrent rgit invocations would each clear and
// recreate it instead of the one spawn the lock is meant to serialize.
func TestAcquireSpawnLock_FreshLockIsLeftAlone(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "rgit-test.sock")
	lockPath := sockPath + ".lock"
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// early return -- otherwise this would pass for the wrong reason.
	if lock, ok := acquireSpawnLock(sockPath); ok {
		_ = lock.Close()
	}

	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("lock file removed; want a fresh lock left in place: %v", err)
	}
}

// TestAcquireSpawnLock_StaleLockIsCleared covers the recovery path: a lock
// left behind by a process that died before its own deferred cleanup ran
// must not pin every later invocation to [ts-only] forever.
func TestAcquireSpawnLock_StaleLockIsCleared(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "rgit-test.sock")
	lockPath := sockPath + ".lock"
	writeStaleLock(t, sockPath)

	lock, ok := acquireSpawnLock(sockPath)
	if !ok {
		t.Fatal("acquireSpawnLock() = false; want the stale lock cleared and claimed")
	}
	_ = lock.Close()

	if info, err := os.Stat(lockPath); err != nil || time.Since(info.ModTime()) > staleLockAge {
		t.Errorf("lock file = %v, %v; want a freshly claimed one", info, err)
	}
}

// TestAcquireSpawnLock_SymlinkLockIsNeverAged guards acquireSpawnLock's own
// Lstat: a lock path is a symlink, never a plain lock file, when another
// user in this same world-writable-by-default runtime directory has
// planted one -- privateSocketDir's own doc comment gives the parallel
// reasoning for the socket path itself. Following it (os.Stat) would read
// whatever the symlink points at instead of the lock rgit created, so a
// target backdated past staleLockAge would convince this invocation a
// live lock is abandoned and worth clearing, exactly the confusion the
// fix closes: a lock this function cannot vouch for as a regular file is
// left in place untouched, the same as any other stat failure.
func TestAcquireSpawnLock_SymlinkLockIsNeverAged(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "rgit-test.sock")
	lockPath := sockPath + ".lock"

	target := filepath.Join(t.TempDir(), "old-target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-2 * staleLockAge)
	if err := os.Chtimes(target, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, lockPath); err != nil {
		t.Fatal(err)
	}

	if lock, ok := acquireSpawnLock(sockPath); ok {
		_ = lock.Close()
	}

	if _, err := os.Lstat(lockPath); err != nil {
		t.Errorf("symlink lock removed (%v); want it left in place untouched", err)
	}
}

// TestDialStdio_CloseTearsDownConnectionThenProcess pins the teardown
// order: closing a stdio client must close the connection -- letting
// jsonrpc2's own read goroutine and the pipe's EOF-then-close sequence
// shut down cleanly -- before killing the subprocess, not kill the
// process out from under a connection that was never closed at all. A
// query issued after Close is the observable proof the connection came
// down and not just the process; a kill-only closeFn would leave both the
// jsonrpc2.Conn and the pipes open forever.
//
// Runs against a real, installed stdio server (CONTRIBUTING.md's "prefer
// the real dependency over a double" rule -- a fake transport would only
// prove this package calls its own mock correctly) and is exactly the
// concurrency go test -race exists for: jsonrpc2's own read goroutine is
// still live when Close begins tearing the connection down.
func TestDialStdio_CloseTearsDownConnectionThenProcess(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("live language-server dial skipped under -short")
	}
	const bin = "bash-language-server"
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("%s not on PATH", bin)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.sh")
	src := []byte("foo() {\n  echo hi\n}\n")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	client, degraded := Dial(ctx, "shell", dir)
	if degraded {
		t.Fatal("Dial degraded with bash-language-server on PATH")
	}
	if _, err := client.DocumentSymbols(ctx, path, "shell", src); err != nil {
		t.Fatalf("DocumentSymbols before Close: %v", err)
	}

	// Close's own return is not asserted nil: killAndReap always sends
	// SIGKILL as insurance even after a clean conn.Close-triggered exit,
	// so cmd.Wait() legitimately reports "signal: killed" -- unchanged
	// from this package's prior behaviour and not what this test is
	// pinning. What matters is that the connection came down.
	_ = client.Close()

	if _, err := client.DocumentSymbols(ctx, path, "shell", src); err == nil {
		t.Error("DocumentSymbols after Close = nil error; want one -- the connection should already be closed")
	}
}

// TestDialStdio_CloseLeavesNothingInTMPDIR pins that a one-shot server's
// scratch goes with it: Close SIGKILLs the server, so whatever it put in
// TMPDIR (pyright's pyright-<pid>-* dir) is never removed by the server.
func TestDialStdio_CloseLeavesNothingInTMPDIR(t *testing.T) {
	// cannot Parallel because t.Setenv("TMPDIR", ...) below
	if testing.Short() {
		t.Skip("live language-server dial skipped under -short")
	}
	const bin = "pyright-langserver"
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("%s not on PATH", bin)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.py")
	src := []byte("def foo():\n    return 1\n")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	// dialOneShot directly: Dial would go through the keep-alive broker, whose
	// server (and its scratch dir) deliberately outlives the client's Close.
	client, degraded := dialOneShot(ctx, servers["python"], dir)
	if degraded {
		t.Fatal("dialOneShot degraded with pyright-langserver on PATH")
	}
	if _, err := client.DocumentSymbols(ctx, path, "python", src); err != nil {
		t.Fatalf("DocumentSymbols: %v", err)
	}
	_ = client.Close()

	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("server left %v in TMPDIR", left)
	}
}

// --- the managed socket directory must be trusted, not assumed ---

// TestPrivateSocketDir_CreatesPrivateDirectory covers the ordinary case: a
// fresh, writable base directory gets a 0700 UID-scoped subdirectory
// created under it, and a second call against the same base is idempotent
// (returns the same path, still trusted).
func TestPrivateSocketDir_CreatesPrivateDirectory(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	t.Setenv("XDG_RUNTIME_DIR", shortBase(t))

	dir, ok := privateSocketDir()
	if !ok {
		t.Fatal("privateSocketDir() ok = false; want true for a fresh, owned base directory")
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Error("privateSocketDir() did not create a directory")
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("privateSocketDir() mode = %o; want 0700", perm)
	}

	dir2, ok2 := privateSocketDir()
	if !ok2 || dir2 != dir {
		t.Errorf("privateSocketDir() second call = (%q, %v); want (%q, true)", dir2, ok2, dir)
	}
}

// TestRuntimeDir_EmptyXDGFallsBackToTempDir covers runtimeDir's os.TempDir()
// fallback branch: every other case in this file sets XDG_RUNTIME_DIR to its
// own temp dir, so that branch never actually runs otherwise. An empty
// (unset) XDG_RUNTIME_DIR must resolve the managed socket directory under
// the same place os.TempDir() reports, not silently build every socket path
// relative to "" (the process's own current directory).
//
// This exercises the real, shared os.TempDir() rather than an isolated
// t.TempDir() -- the one thing this branch is actually for -- so the
// directory it creates there is removed afterward rather than left behind.
func TestRuntimeDir_EmptyXDGFallsBackToTempDir(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("TMPDIR", shortBase(t))

	dir, ok := privateSocketDir()
	if !ok {
		t.Fatal("privateSocketDir() ok = false; want true under the os.TempDir() fallback")
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	if got, want := filepath.Dir(dir), filepath.Clean(os.TempDir()); got != want {
		t.Errorf("privateSocketDir() parent = %q; want os.TempDir() %q", got, want)
	}
}

// TestPrivateSocketDir_RejectsLoosePermissions covers the case a predictable
// path in a shared directory exists for: someone (or something) already
// created the expected path with group/other permissions. rgit must not
// trust it merely because it is a directory it owns: permission bits alone
// are not enough on their own to rule out a planted path, but a directory
// this loose is rejected before ownership even needs checking.
func TestPrivateSocketDir_RejectsLoosePermissions(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	base := shortBase(t)
	t.Setenv("XDG_RUNTIME_DIR", base)
	dir := filepath.Join(base, fmt.Sprintf("rgit-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}

	if _, ok := privateSocketDir(); ok {
		t.Error("privateSocketDir() ok = true for a group/other-accessible directory; want false")
	}
}

// TestPrivateSocketDir_RejectsSymlink covers a symlink planted at the exact
// expected path: it must be rejected outright, never followed, regardless
// of what it points at or that path's own permissions.
func TestPrivateSocketDir_RejectsSymlink(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	base := shortBase(t)
	t.Setenv("XDG_RUNTIME_DIR", base)
	dir := filepath.Join(base, fmt.Sprintf("rgit-%d", os.Getuid()))
	realDir := filepath.Join(base, "elsewhere")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, dir); err != nil {
		t.Fatal(err)
	}

	if _, ok := privateSocketDir(); ok {
		t.Error("privateSocketDir() ok = true for a symlink at the expected path; want false")
	}
}

// TestPrivateSocketDir_RejectsNonDirectory covers a plain file occupying the
// expected path.
func TestPrivateSocketDir_RejectsNonDirectory(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	base := shortBase(t)
	t.Setenv("XDG_RUNTIME_DIR", base)
	dir := filepath.Join(base, fmt.Sprintf("rgit-%d", os.Getuid()))
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, ok := privateSocketDir(); ok {
		t.Error("privateSocketDir() ok = true for a plain file at the expected path; want false")
	}
}

// TestPrivateSocketDir_BaseMissingFailsClosed covers the base directory
// itself being unusable (e.g. $XDG_RUNTIME_DIR pointing nowhere): this must
// degrade the caller to [ts-only] rather than panic or propagate an error
// of its own -- the same "fail closed" posture privateSocketDir uses
// throughout.
func TestPrivateSocketDir_BaseMissingFailsClosed(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(shortBase(t), "x"))

	if _, ok := privateSocketDir(); ok {
		t.Error("privateSocketDir() ok = true with a missing base directory; want false (fail closed)")
	}
}

// --- daemon recovery gaps ---

// TestUnlinkDeadSocket_RemovesDeadSocketFile covers the recovery case
// directly: a unix socket special file left behind by a killed daemon
// (SetUnlinkOnClose(false) simulates exactly that -- an ordinary Close
// would already unlink it, masking the case this function exists for)
// must be removed once nothing answers a connection attempt against it,
// or a freshly spawned daemon's own net.Listen on the same path fails
// EADDRINUSE and spawn-on-demand never recovers.
func TestUnlinkDeadSocket_RemovesDeadSocketFile(t *testing.T) {
	// cannot Parallel: asserts a real connect() against a just-closed unix
	// listener fails fast enough to fall inside unlinkDeadSocket's
	// dialBudget window (150ms). Verified flaky under -count=1 alongside
	// this package's other parallel cases (~1 in 15 runs): heavier
	// concurrent scheduling load widens the gap between ln.Close() and the
	// dial attempt enough for a stray connect to land inside it. Running
	// serially keeps that window narrow and the assertion deterministic.
	sockPath := filepath.Join(shortTempDir(t), "rgit-test.sock")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if unixLn, ok := ln.(*net.UnixListener); ok {
		unixLn.SetUnlinkOnClose(false)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	unlinkDeadSocket(t.Context(), sockPath)

	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Errorf("socket file = %v; want removed once nothing answers it", err)
	}
}

// TestUnlinkDeadSocket_LeavesLiveSocketAlone is the other side: a socket a
// live daemon is actually listening on must never be unlinked out from
// under it.
func TestUnlinkDeadSocket_LeavesLiveSocketAlone(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(shortTempDir(t), "rgit-test.sock")
	lsptest.Listen(t, sockPath, lsptest.HangUp)

	unlinkDeadSocket(t.Context(), sockPath)

	if _, err := os.Stat(sockPath); err != nil {
		t.Errorf("socket file = %v; want left in place -- something is listening", err)
	}
}

// A caller-supplied $RGIT_LSP_SOCKET is dialed ahead of the broker, and one
// whose handshake fails is left in place for the broker to take over.
func TestDialCallerSocket(t *testing.T) {
	// cannot Parallel because t.Setenv below
	spec := servers["go"]
	good := filepath.Join(shortTempDir(t), "good.sock")
	lsptest.Listen(t, good, func(conn net.Conn) {
		_ = lsptest.ServeMockLSP(conn, `[]`, lsptest.MockServerHooks{})
	})
	t.Setenv("RGIT_LSP_SOCKET", good)
	client := dialCallerSocket(t.Context(), spec, t.TempDir())
	if client == nil {
		t.Fatal("dialCallerSocket() = nil; want a client on the caller's socket")
	}
	_ = client.Close()

	bad := filepath.Join(shortTempDir(t), "bad.sock")
	lsptest.Listen(t, bad, lsptest.HangUp)
	t.Setenv("RGIT_LSP_SOCKET", bad)
	if client := dialCallerSocket(t.Context(), spec, t.TempDir()); client != nil {
		t.Error("dialCallerSocket() on a closed socket != nil; want nil so the broker serves")
	}
	if _, err := os.Stat(bad); err != nil {
		t.Errorf("caller socket = %v; want left in place", err)
	}
}

func TestPrivateSocketDir_LongRuntimeDirFallsBackToBindablePath(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(t.TempDir(), strings.Repeat("x", 120)))
	dir, ok := privateSocketDir()
	if !ok {
		t.Fatal("privateSocketDir failed")
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := brokerSocketPath(dir, "vscode-json-language-server", "/r")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatalf("bind %s (%d bytes): %v", sock, len(sock), err)
	}
	_ = ln.Close()
	_ = os.Remove(sock)
}

// shortBase is a fresh directory under /tmp, short enough that privateSocketDir
// keeps its subdirectory beside it instead of falling back.
func shortBase(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "t") //nolint:usetesting // t.TempDir lives under the long gate TMPDIR
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
