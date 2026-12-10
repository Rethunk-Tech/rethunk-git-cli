package lsp

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

// standInSpec launches sh as a stand-in daemon whose argv names sockPath,
// the way gopls's -listen flag does. ignoreTERM makes it survive SIGTERM so
// only the SIGKILL escalation can stop it.
func standInSpec(ignoreTERM bool) serverSpec {
	script := "while :; do sleep 0.05; done"
	if ignoreTERM {
		script = "trap '' TERM; " + script
	}
	return serverSpec{name: "test", bin: "sh", daemonArgs: func(sockPath string) []string {
		return []string{"-c", script, sockPath}
	}}
}

func startStandIn(t *testing.T, spec serverSpec, sockPath string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), spec.bin, spec.daemonArgs(sockPath)...) //nolint:gosec // test uses the internal stand-in server spec with a fixture socket
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// waitTERMIgnored blocks until the shell has installed its trap, so SIGTERM
// cannot land before it and end the process on the first signal.
func waitTERMIgnored(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		status, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
		for line := range strings.SplitSeq(string(status), "\n") {
			if mask, ok := strings.CutPrefix(line, "SigIgn:"); ok {
				bits, _ := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
				if bits&(1<<(syscall.SIGTERM-1)) != 0 {
					return
				}
			}
		}
	}
	t.Fatal("stand-in never ignored SIGTERM")
}

func TestStopStrandedDaemon_EscalatesToKill(t *testing.T) {
	t.Parallel()
	sockPath := filepath.Join(t.TempDir(), "rgit-test.sock")
	spec := standInSpec(true)
	cmd := startStandIn(t, spec, sockPath)
	waitTERMIgnored(t, cmd.Process.Pid)
	writePIDFile(sockPath, cmd.Process.Pid)

	stopStrandedDaemon(spec, sockPath)

	var exitErr *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exitErr) {
		t.Fatalf("Wait() = %v; want the stand-in killed", err)
	}
	ws, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		t.Fatalf("stand-in exit status = %T; want syscall.WaitStatus", exitErr.Sys())
	}
	if !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
		t.Errorf("stand-in exit = %v; want SIGKILL after ignoring SIGTERM", ws)
	}
	if _, err := os.Stat(pidPath(sockPath)); !os.IsNotExist(err) {
		t.Errorf("pidfile = %v; want removed", err)
	}
}

// A PID recorded for this socket but now held by a process with a different
// argv is a recycled PID, and must survive.
func TestStopStrandedDaemon_RecycledPIDIsLeftAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "rgit-test.sock")
	other := startStandIn(t, standInSpec(false), filepath.Join(dir, "other.sock"))
	writePIDFile(sockPath, other.Process.Pid)

	stopStrandedDaemon(standInSpec(false), sockPath)

	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("unrelated process signalled: %v", err)
	}
	if _, err := os.Stat(pidPath(sockPath)); !os.IsNotExist(err) {
		t.Errorf("pidfile = %v; want removed", err)
	}
}

// A handshake that fails on the managed socket stops the daemon behind it,
// not only the socket file.
func TestDialSocket_HandshakeFailureStopsStrandedDaemon(t *testing.T) {
	// cannot Parallel because t.Setenv("XDG_RUNTIME_DIR", ...) below
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	// The 150ms default dial budget lapses on a CPU-starved CI runner before
	// the connect runs; the dial is skipped then and no daemon is ever stopped.
	t.Setenv("RGIT_LSP_DIAL_TIMEOUT", "10s")
	spec := standInSpec(false)
	spec.name = "test-handshake-stop"

	sockPath, ok := defaultSocketPath(spec.name)
	if !ok {
		t.Fatal("defaultSocketPath() ok = false; want true for a fresh, owned temp dir")
	}
	lsptest.Listen(t, sockPath, lsptest.HangUp)
	cmd := startStandIn(t, spec, sockPath)
	writePIDFile(sockPath, cmd.Process.Pid)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, degraded := dialSocket(ctx, spec, t.TempDir()); !degraded {
		t.Error("dialSocket() degraded = false; want true after a handshake failure")
	}

	// A stopped daemon is a zombie until the cleanup's Wait reaps it, and a
	// zombie reads as an empty cmdline; a second Wait here would race that one.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, alive := processArgv(cmd.Process.Pid); !alive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon behind the failed handshake is still running")
		}
	}
}

func TestDialSocket_CancelledHandshakePreservesDaemon(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	t.Setenv("RGIT_LSP_SOCKET", "")
	t.Setenv("RGIT_LSP_DIAL_TIMEOUT", "10s")
	spec := standInSpec(false)
	spec.name = "test-cancel"
	sockPath, ok := defaultSocketPath(spec.name)
	if !ok {
		t.Fatal("defaultSocketPath() failed")
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	cmd := startStandIn(t, spec, sockPath)
	writePIDFile(sockPath, cmd.Process.Pid)
	repo, _ := gittest.New(t.Context(), t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	accepted := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			defer func() { _ = conn.Close() }()
			var b [1]byte
			_, acceptErr = conn.Read(b[:])
		}
		cancel()
		accepted <- acceptErr
	}()
	client, degraded := dialSocket(ctx, spec, repo)
	if err := <-accepted; err != nil {
		t.Fatalf("read handshake: %v", err)
	}
	if client != nil || !degraded {
		t.Errorf("dialSocket() = (%v, %v); want (nil, true)", client, degraded)
	}
	if _, alive := processArgv(cmd.Process.Pid); !alive {
		t.Error("daemon stopped after caller cancellation")
	}
	for _, path := range []string{sockPath, pidPath(sockPath)} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s removed after caller cancellation: %v", path, err)
		}
	}
}
