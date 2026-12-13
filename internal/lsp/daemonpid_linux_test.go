package lsp

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// standInArgs launches sh as a stand-in daemon whose argv names sockPath,
// the way a broker's does. ignoreTERM makes it survive SIGTERM so
// only the SIGKILL escalation can stop it.
func standInArgs(ignoreTERM bool, sockPath string) []string {
	// Ends once the test binary is gone (SIGKILLed by a timeout or gate), when
	// t.Cleanup never runs; sh keeps its original $PPID after being orphaned.
	script := "while kill -0 $PPID 2>/dev/null; do sleep 0.05; done"
	if ignoreTERM {
		script = "trap '' TERM; " + script
	}
	return []string{"-c", script, sockPath}
}

func startStandIn(t *testing.T, ignoreTERM bool, sockPath string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", standInArgs(ignoreTERM, sockPath)...) //nolint:gosec // test uses the internal stand-in server spec with a fixture socket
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
	// Serial: it shortens the package-wide grace the parallel tests read.
	t.Cleanup(func() { stopGrace = 500 * time.Millisecond })
	stopGrace = 20 * time.Millisecond
	sockPath := filepath.Join(t.TempDir(), "rgit-test.sock")
	cmd := startStandIn(t, true, sockPath)
	waitTERMIgnored(t, cmd.Process.Pid)
	writePIDFile(sockPath, cmd.Process.Pid)

	stopStranded(sockPath, "sh", standInArgs(true, sockPath))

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
	other := startStandIn(t, false, filepath.Join(dir, "other.sock"))
	writePIDFile(sockPath, other.Process.Pid)

	stopStranded(sockPath, "sh", standInArgs(false, sockPath))

	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("unrelated process signalled: %v", err)
	}
	if _, err := os.Stat(pidPath(sockPath)); !os.IsNotExist(err) {
		t.Errorf("pidfile = %v; want removed", err)
	}
}
