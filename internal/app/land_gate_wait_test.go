package app

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunGateCmdQueueWaitDoesNotConsumeRunLimit(t *testing.T) {
	origGate, origWait := gateTimeout, gateWaitTimeout
	// Two seconds leaves a loaded host time to start bash outside the queue wait.
	gateTimeout = 2 * time.Second
	gateWaitTimeout = time.Minute
	t.Cleanup(func() {
		gateTimeout, gateWaitTimeout = origGate, origWait
	})
	installFakeGate(t, "2.5", "0")

	_, res, err := runGateCmd(t.Context(), t.TempDir(), false)
	if err != nil {
		t.Fatalf("queue wait longer than gateTimeout must not kill the run: %v", err)
	}
	if res == nil || res.Code != 0 {
		t.Fatalf("gate result: %+v", res)
	}
}

func TestRunGateCmdWaitLimitKillsQueue(t *testing.T) {
	origGate, origWait := gateTimeout, gateWaitTimeout
	gateTimeout = time.Minute
	gateWaitTimeout = 80 * time.Millisecond
	t.Cleanup(func() {
		gateTimeout, gateWaitTimeout = origGate, origWait
	})
	installFakeGate(t, "1", "0")

	out, _, err := runGateCmd(t.Context(), t.TempDir(), false)
	if err == nil {
		t.Fatal("stuck queue must hit gateWaitTimeout")
	}
	var lim *landLimitError
	if !errors.As(err, &lim) || lim.name != "gate wait" {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(out, "land limit") {
		t.Fatalf("output %q", out)
	}
}

func TestRunGateCmdRunLimitStillKills(t *testing.T) {
	origGate, origWait := gateTimeout, gateWaitTimeout
	gateTimeout = 80 * time.Millisecond
	gateWaitTimeout = time.Minute
	t.Cleanup(func() {
		gateTimeout, gateWaitTimeout = origGate, origWait
	})
	installFakeGate(t, "0", "1")

	_, _, err := runGateCmd(t.Context(), t.TempDir(), false)
	if err == nil {
		t.Fatal("long run must hit gateTimeout")
	}
	var lim *landLimitError
	if !errors.As(err, &lim) || lim.name != "gate" {
		t.Fatalf("got %v", err)
	}
}

func installFakeGate(t *testing.T, waitSec, runSec string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "gate")
	body := `#!/usr/bin/env bash
set -euo pipefail
if [[ "${1:-}" == --help ]]; then
  printf '%s\n' '  --result FILE'
  exit 0
fi
result=""
while [[ $# -gt 0 ]]; do
  if [[ "$1" == --result ]]; then
    result="$2"
    shift 2
    continue
  fi
  shift
done
if [[ -n "${FAKE_GATE_WAIT:-}" && "${FAKE_GATE_WAIT}" != 0 ]]; then
  printf '%s\n' "gate: waiting for another gate in /repo (pid 9)" >&2
  sleep "$FAKE_GATE_WAIT"
  printf '%s\n' "gate: waited ${FAKE_GATE_WAIT}s for another gate in /repo (pid 9)" >&2
fi
if [[ -n "$result" ]]; then
  printf '%s\n' '{"code":0,"head":"h","gates":[{"name":"t","status":"ok"}]}' >"$result"
fi
sleep "${FAKE_GATE_RUN:-0}"
exit 0
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GATE_WAIT", waitSec)
	t.Setenv("FAKE_GATE_RUN", runSec)
	gateFlagProbe.Lock()
	gateFlagProbe.known, gateFlagProbe.has = false, false
	gateFlagProbe.Unlock()
}

// TestScanGateWaitSkipsLongLinesAndDrains pins that a gate line longer than
// any buffer neither stops the scan (a later wait line still re-arms) nor
// leaves the pipe unread, which would block the gate's own stderr writes.
func TestScanGateWaitSkipsLongLinesAndDrains(t *testing.T) {
	t.Parallel()
	pr, pw := io.Pipe()
	d := newGateDeadline(func() {})
	t.Cleanup(func() { d.timer.Stop() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		scanGateWait(pr, d)
	}()
	long := strings.Repeat("x", 200<<10) + "\n"
	for _, s := range []string{long, "gate: waiting for another gate\n", long, "tail without newline"} {
		if _, err := io.WriteString(pw, s); err != nil {
			t.Fatalf("write failed: %v", err)
		}
	}
	_ = pw.Close()
	<-done
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.kind != "gate wait" {
		t.Fatalf("kind = %q; the wait line after a long line must re-arm", d.kind)
	}
}
