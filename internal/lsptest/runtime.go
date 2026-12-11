package lsptest

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// RunWithoutManagedDaemon runs m with $XDG_RUNTIME_DIR pointed at a fresh
// directory whose rgit-<uid> subdirectory is group/world-readable, which
// rgit refuses to trust. Every dial then fails closed to [ts-only] instead
// of reaching the machine's shared gopls daemon or spawning one that
// outlives the run. A test that wants a daemon sets its own
// XDG_RUNTIME_DIR or RGIT_LSP_SOCKET with t.Setenv.
func RunWithoutManagedDaemon(m *testing.M) int {
	// One fixed per-user directory, shared by every test binary and never
	// removed: a per-run directory leaks whenever a run is killed before its
	// defer fires.
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("rgit-test-runtime-%d", os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "lsptest:", err)
		return 1
	}
	untrusted := filepath.Join(dir, fmt.Sprintf("rgit-%d", os.Getuid()))
	if err := os.MkdirAll(untrusted, 0o755); err != nil { //nolint:gosec // fixture intentionally creates an untrusted world-readable runtime directory
		fmt.Fprintln(os.Stderr, "lsptest:", err)
		return 1
	}
	if err := os.Chmod(untrusted, 0o755); err != nil { //nolint:gosec // fixture must remain world-readable to exercise fail-closed trust checks
		fmt.Fprintln(os.Stderr, "lsptest:", err)
		return 1
	}
	if err := os.Setenv("XDG_RUNTIME_DIR", dir); err != nil {
		fmt.Fprintln(os.Stderr, "lsptest:", err)
		return 1
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	if testing.Short() {
		stubs, err := os.MkdirTemp("", "rgit-test-stubs-")
		if err != nil {
			fmt.Fprintln(os.Stderr, "lsptest:", err)
			return 1
		}
		defer func() { _ = os.RemoveAll(stubs) }()
		for _, name := range ServerBinaries {
			if err := os.WriteFile(filepath.Join(stubs, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // executable test stub
				fmt.Fprintln(os.Stderr, "lsptest:", err)
				return 1
			}
		}
		if err := os.Setenv("PATH", stubs+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
			fmt.Fprintln(os.Stderr, "lsptest:", err)
			return 1
		}
	}
	return m.Run()
}

// ServerBinaries is every language-server binary rgit can dial. Under -short
// RunWithoutManagedDaemon shadows each with an exit-1 stub, since the
// untrusted runtime directory only stops the brokered servers, not a
// one-shot spawn. lsptest cannot import lsp, so a test there pins this list
// to lsp.Servers().
var ServerBinaries = []string{
	"bash-language-server", "gopls", "marksman", "pyright-langserver", "rust-analyzer",
	"vscode-css-language-server", "vscode-html-language-server", "vscode-json-language-server",
	"vtsls", "yaml-language-server",
}
