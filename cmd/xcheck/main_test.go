//go:build rgit_xcheck

package main

import (
	"errors"
	"os/exec"
	"testing"
)

// -strict must fail when no corpus file was measured.
func TestStrictFailsOnMissingCorpusFile(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "run", "-tags", "rgit_xcheck", ".", "-strict", "-root", ".", "/nonexistent/file.go")
	err := cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != 1 {
		t.Fatalf("err = %v; want exit 1", err)
	}
}
