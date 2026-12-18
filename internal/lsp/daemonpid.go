package lsp

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// stopGrace is how long a stranded daemon gets to honour SIGTERM before
// SIGKILL. It sits on a path that has already spent dialBudget+queryDeadline
// on a failed handshake, so it stays short.
var stopGrace = 500 * time.Millisecond

func pidPath(sockPath string) string { return sockPath + ".pid" }

// writePIDFile records the daemon rgit just spawned at sockPath. The
// temp-then-rename keeps a concurrent reader from ever seeing a partial PID.
func writePIDFile(sockPath string, pid int) {
	_ = util.WriteFileAtomic(pidPath(sockPath), []byte(strconv.Itoa(pid)))
}

// readPID reads a pidfile rgit wrote, ok only for a positive PID.
func readPID(path string) (int, bool) {
	data, err := os.ReadFile(path) //nolint:gosec // a pidfile inside rgit's own verified private directory
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid, err == nil && pid > 0
}

// stopStranded terminates the process rgit recorded at
// sockPath, whose socket answered but failed the handshake: bin is the base name of its argv[0] and args the rest, exactly.
func stopStranded(sockPath, bin string, args []string) {
	defer func() { _ = os.Remove(pidPath(sockPath)) }()
	pid, ok := readPID(pidPath(sockPath))
	if !ok {
		return
	}
	ours := func() bool {
		argv, ok := processArgv(pid)
		return ok && len(argv) > 0 && filepath.Base(argv[0]) == bin &&
			slices.Equal(argv[1:], args)
	}
	if !ours() {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	if proc.Signal(syscall.SIGTERM) != nil {
		return
	}
	for deadline := time.Now().Add(stopGrace); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !ours() {
			return
		}
	}
	if ours() {
		_ = proc.Kill()
	}
}
