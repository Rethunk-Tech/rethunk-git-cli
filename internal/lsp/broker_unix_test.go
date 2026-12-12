//go:build !windows

package lsp

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hangGuard bounds every wait below; nothing passes by waiting it out.
const hangGuard = 60 * time.Second

type brokerFixture struct {
	spec     serverSpec
	root     string
	log      string
	sockPath string
}

// newBrokerFixture points the runtime directory at a private one and makes
// this test binary the language server. Cannot Parallel: it sets env.
func newBrokerFixture(t *testing.T) brokerFixture {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", shortTempDir(t))
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("RGIT_LSP_DIAL_TIMEOUT", hangGuard.String())
	t.Setenv("RGIT_LSP_QUERY_TIMEOUT", hangGuard.String())
	fx := brokerFixture{
		spec: serverSpec{name: "fake", bin: os.Args[0]},
		root: t.TempDir(),
		log:  filepath.Join(t.TempDir(), "fake-lsp.log"),
	}
	t.Setenv(fakeLSPEnv, fx.log)
	dir, ok := privateSocketDir()
	if !ok {
		t.Fatal("privateSocketDir() ok = false for a fresh temp dir")
	}
	fx.sockPath = brokerSocketPath(dir, fx.spec.name, fx.root)
	t.Cleanup(func() {
		pidFiles, _ := filepath.Glob(filepath.Join(dir, "*.pid"))
		for _, pf := range pidFiles {
			data, _ := os.ReadFile(pf) //nolint:gosec // pidfile in the test's own runtime dir
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return fx
}

func (fx brokerFixture) dial(t *testing.T) *Client {
	t.Helper()
	client, degraded := dialStdio(t.Context(), fx.spec, fx.root)
	if degraded || client == nil {
		t.Fatalf("dialStdio() = %v, degraded=%v; want a client", client, degraded)
	}
	return client
}

// symbol asks client for the one symbol of a.md holding text.
func (fx brokerFixture) symbol(t *testing.T, client *Client, text string) (string, error) {
	t.Helper()
	syms, err := client.DocumentSymbols(t.Context(), filepath.Join(fx.root, "a.md"), "markdown", []byte(text))
	if err != nil {
		return "", err
	}
	if len(syms) != 1 {
		t.Fatalf("DocumentSymbols() = %v; want one symbol", syms)
	}
	return syms[0].Name, nil
}

func (fx brokerFixture) logLines(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(fx.log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (fx brokerFixture) awaitSocketGone(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(hangGuard); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Lstat(fx.sockPath); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("broker socket still present")
		}
	}
}

func TestBroker_SecondSessionReusesServerAndSeesItsOwnText(t *testing.T) {
	fx := newBrokerFixture(t)
	for _, text := range []string{"one", "two"} {
		client := fx.dial(t)
		got, err := fx.symbol(t, client, text)
		if err != nil {
			t.Fatal(err)
		}
		if got != text {
			t.Errorf("symbol = %q; want %q, the text this session sent", got, text)
		}
		if err := client.Close(); err != nil {
			t.Errorf("Close() = %v", err)
		}
	}
	if got := fx.logLines(t); got != "start\n" {
		t.Errorf("server log = %q; want one start and no double-open", got)
	}
}

// At the cap, a new root's dial stops the least recently used broker and
// gets a resident one of its own.
func TestBroker_AtCapStopsTheLeastRecentlyUsed(t *testing.T) {
	fx := newBrokerFixture(t)
	maxBrokers = 2
	t.Cleanup(func() { maxBrokers = 8 })
	dir := filepath.Dir(fx.sockPath)

	second := fx
	second.root = t.TempDir()
	second.sockPath = brokerSocketPath(dir, fx.spec.name, second.root)
	third := fx
	third.root = t.TempDir()
	third.sockPath = brokerSocketPath(dir, fx.spec.name, third.root)

	for _, f := range []brokerFixture{fx, second, fx} {
		client := f.dial(t)
		_ = client.Close()
	}
	// second is now the least recently used.
	client := third.dial(t)
	_ = client.Close()
	second.awaitSocketGone(t)
	for _, f := range []brokerFixture{fx, third} {
		if _, err := os.Lstat(f.sockPath); err != nil {
			t.Errorf("broker socket %s = %v; want it kept", f.sockPath, err)
		}
	}
}

func TestBroker_IdleShutdown(t *testing.T) {
	fx := newBrokerFixture(t)
	t.Setenv("RGIT_LSP_IDLE_TIMEOUT", "20ms")
	client := fx.dial(t)
	if _, err := fx.symbol(t, client, "one"); err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
	fx.awaitSocketGone(t)
	if _, err := os.Lstat(pidPath(fx.sockPath)); !os.IsNotExist(err) {
		t.Errorf("pidfile = %v; want removed with the socket", err)
	}
}

func TestBroker_WorkspaceRemovedEndsBrokerAndCwdIsNeutral(t *testing.T) {
	fx := newBrokerFixture(t)
	t.Setenv("RGIT_LSP_SOCKET_CHECK", "20ms")
	client := fx.dial(t)
	defer func() { _ = client.Close() }()
	data, err := os.ReadFile(pidPath(fx.sockPath))
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(data))
	if cwd, err := os.Readlink("/proc/" + pid + "/cwd"); err != nil || cwd != "/" {
		t.Errorf("broker cwd = %q, %v; want /", cwd, err)
	}
	if err := os.RemoveAll(fx.root); err != nil {
		t.Fatal(err)
	}
	fx.awaitSocketGone(t)
}

func TestBroker_CrashedOrHungServerDegradesThenRespawns(t *testing.T) {
	for _, text := range []string{"crash", "hang"} {
		t.Run(text, func(t *testing.T) {
			fx := newBrokerFixture(t)
			if text == "hang" {
				// The broker reads its deadline from the env it starts with.
				t.Setenv("RGIT_LSP_QUERY_TIMEOUT", "200ms")
			}
			client := fx.dial(t)
			if got, err := fx.symbol(t, client, text); err == nil {
				t.Fatalf("symbol = %q, nil; want an error", got)
			}
			_ = client.Close()
			fx.awaitSocketGone(t)

			t.Setenv("RGIT_LSP_QUERY_TIMEOUT", hangGuard.String())
			client = fx.dial(t)
			if got, err := fx.symbol(t, client, "after"); err != nil || got != "after" {
				t.Errorf("symbol after respawn = %q, %v; want \"after\"", got, err)
			}
			_ = client.Close()
			if got := fx.logLines(t); got != "start\nstart\n" {
				t.Errorf("server log = %q; want a second start", got)
			}
		})
	}
}

func TestBroker_StaleSocketIsReplaced(t *testing.T) {
	fx := newBrokerFixture(t)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", fx.sockPath)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false) //nolint:forcetypeassert // a unix listen returns a UnixListener
	_ = ln.Close()

	client := fx.dial(t)
	if got, err := fx.symbol(t, client, "one"); err != nil || got != "one" {
		t.Errorf("symbol = %q, %v; want \"one\"", got, err)
	}
	_ = client.Close()
}

func TestBroker_UntrustedRuntimeDirSpawnsNoBroker(t *testing.T) {
	fx := newBrokerFixture(t)
	dir := filepath.Dir(fx.sockPath)
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the untrusted mode is the case under test
		t.Fatal(err)
	}
	client := fx.dial(t)
	if got, err := fx.symbol(t, client, "one"); err != nil || got != "one" {
		t.Errorf("symbol = %q, %v; want \"one\"", got, err)
	}
	_ = client.Close()
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("untrusted runtime dir holds %v; want nothing written", entries)
	}
}
