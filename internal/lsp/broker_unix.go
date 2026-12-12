//go:build !windows

package lsp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.lsp.dev/jsonrpc2"
)

// A broker is rgit re-executed as a small daemon that owns one stdio language
// server for one workspace root and serves it on a unix socket in the private
// runtime directory, so later invocations skip the server's spawn and
// handshake. It speaks just enough LSP toward rgit for Client to work
// unchanged: it answers initialize itself and runs each documentSymbol as one
// didOpen/documentSymbol/didClose exchange with the server.

const (
	brokerEnv = "RGIT_LSP_BROKER"
	brokerArg = "rgit-lsp-broker"
	// brokerListenFD is where spawnBroker hands over the bound listener.
	brokerListenFD = 3

	brokerSockPrefix = "rgit-broker-"

	defaultBrokerIdle = 30 * time.Minute
	// brokerFirstAccept is the least a fresh broker waits for its spawner,
	// whose connection is already queued on the listener.
	brokerFirstAccept = time.Minute
	// brokerSocketCheck is how often a broker confirms its socket is still
	// the one at its path; a broker nothing can dial exits.
	defaultBrokerSocketCheck = 5 * time.Second
	// brokerExitGrace bounds teardown of a server that will not die cleanly.
	brokerExitGrace = 5 * time.Second
)

// maxBrokers caps live brokers per user; past it a dial stops the least
// recently used one to make room.
var maxBrokers = 8

func init() { //nolint:gochecknoinits // the broker is this binary re-executed; it must take over before main parses argv
	if os.Getenv(brokerEnv) == "" || len(os.Args) != 5 || os.Args[1] != brokerArg {
		return
	}
	os.Exit(runBroker(os.Args[2], os.Args[3], os.Args[4]))
}

func brokerIdle() time.Duration { return durationEnv("RGIT_LSP_IDLE_TIMEOUT", defaultBrokerIdle) }

func brokerSocketPath(dir, serverName, repoRoot string) string {
	sum := sha256.Sum256([]byte(repoRoot))
	return filepath.Join(dir, brokerSockPrefix+serverName+"-"+hex.EncodeToString(sum[:8])+".sock")
}

// brokerSpec is the part of a serverSpec a broker needs, carried in its argv.
type brokerSpec struct {
	Bin         string         `json:"bin"`
	Args        []string       `json:"args,omitempty"`
	InitOptions map[string]any `json:"initOptions,omitempty"`
	// Warmup is serverSpec.warmup.
	Warmup time.Duration `json:"warmup,omitempty"`
}

func brokerArgs(spec serverSpec, repoRoot, sockPath string) ([]string, error) {
	raw, err := json.Marshal(brokerSpec{Bin: spec.bin, Args: spec.stdioArgs, InitOptions: spec.initOptions, Warmup: spec.warmup})
	if err != nil {
		return nil, err
	}
	return []string{brokerArg, sockPath, repoRoot, string(raw)}, nil
}

// dialBroker returns spec's resident server for repoRoot, starting its broker
// when none answers. final=false means no broker was reached and nothing was
// waited on, so the caller may still spawn a server of its own; final=true
// with a nil client is a degraded dial.
func dialBroker(ctx context.Context, spec serverSpec, repoRoot string) (client *Client, final bool) {
	dir, ok := privateSocketDir()
	if !ok {
		return nil, false
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, false
	}
	sockPath := brokerSocketPath(dir, spec.name, repoRoot)
	args, err := brokerArgs(spec, repoRoot, sockPath)
	if err != nil {
		return nil, false
	}

	dialer := net.Dialer{Timeout: dialBudget()}
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		if ctx.Err() != nil {
			return nil, true
		}
		if !verifyPrivateDir(dir) || !spawnBroker(ctx, exe, args, sockPath) {
			return nil, false
		}
		if conn, err = dialer.DialContext(ctx, "unix", sockPath); err != nil {
			return nil, true
		}
	}

	handshakeCtx, cancel := context.WithTimeout(ctx, dialBudget()+queryDeadline())
	defer cancel()
	client, err = newClient(handshakeCtx, conn, repoRoot, nil)
	if err != nil {
		if ctx.Err() == nil {
			// The broker accepts only once its server has initialized, so a
			// handshake that fails here is a hung or dying one.
			stopStranded(sockPath, filepath.Base(exe), args)
			_ = os.Remove(sockPath)
		}
		return nil, true
	}
	return client, true
}

// spawnBroker binds sockPath itself and hands the listener to a detached
// broker, so the socket accepts connections before the broker has even
// started and the caller never polls for it. ok means sockPath now has a
// listener behind it.
func spawnBroker(ctx context.Context, exe string, args []string, sockPath string) (ok bool) {
	lock, locked := acquireSpawnLock(sockPath)
	if !locked {
		return false
	}
	defer func() {
		_ = lock.Close()
		_ = os.Remove(sockPath + ".lock")
	}()

	if liveBrokers(filepath.Dir(sockPath)) >= maxBrokers && !evictLRUBroker(filepath.Dir(sockPath)) {
		return false
	}
	unlinkDeadSocket(ctx, sockPath)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", sockPath)
	if err != nil {
		// Another invocation's broker bound it between the dial and the lock.
		return errors.Is(err, syscall.EADDRINUSE)
	}
	ul, isUnix := ln.(*net.UnixListener)
	if !isUnix {
		_ = ln.Close()
		return false
	}
	// The broker owns the socket file from here; closing this copy of the
	// listener must not unlink it.
	ul.SetUnlinkOnClose(false)
	f, err := ul.File()
	_ = ul.Close()
	if err != nil {
		_ = os.Remove(sockPath)
		return false
	}
	defer func() { _ = f.Close() }()

	cmd := exec.CommandContext(context.WithoutCancel(ctx), exe, args...) //nolint:gosec // rgit's own binary; argv is built from the internal server registry
	cmd.Env = append(os.Environ(), brokerEnv+"=1")
	// The workspace reaches the server through workspaceFolders, so neither
	// the broker nor its server needs the workspace as cwd; holding it there
	// blocks removing a worktree.
	cmd.Dir = "/"
	cmd.ExtraFiles = []*os.File{f}
	// Its own session, so a Ctrl-C aimed at this invocation does not take the
	// broker down with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = os.Remove(sockPath)
		return false
	}
	writePIDFile(sockPath, cmd.Process.Pid)
	_ = cmd.Process.Release()
	return true
}

// liveBrokers counts brokers in dir whose recorded process still exists,
// clearing the files a dead one left behind.
func liveBrokers(dir string) int {
	pidFiles, _ := filepath.Glob(filepath.Join(dir, brokerSockPrefix+"*.sock.pid"))
	n := 0
	for _, pf := range pidFiles {
		data, err := os.ReadFile(pf) //nolint:gosec // a pidfile inside rgit's own verified private directory
		pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if err == nil && convErr == nil && pid > 0 && !pidDead(pid) {
			n++
			continue
		}
		_ = os.Remove(pf)
		_ = os.Remove(strings.TrimSuffix(pf, ".pid"))
	}
	return n
}

// evictLRUBroker stops the broker whose pidfile was touched longest ago, so a
// new root can have one at the cap. Only a process whose argv is a broker for
// that very socket is signalled, and kill never reaches another user's.
// SIGTERM ends it the way an idle-out does (runBroker's deferred cleanup).
func evictLRUBroker(dir string) bool {
	pidFiles, _ := filepath.Glob(filepath.Join(dir, brokerSockPrefix+"*.sock.pid"))
	var oldest string
	var oldestAt time.Time
	for _, pf := range pidFiles {
		if info, err := os.Stat(pf); err == nil && (oldest == "" || info.ModTime().Before(oldestAt)) {
			oldest, oldestAt = pf, info.ModTime()
		}
	}
	if oldest == "" {
		return false
	}
	sockPath := strings.TrimSuffix(oldest, ".pid")
	data, err := os.ReadFile(oldest) //nolint:gosec // a pidfile inside rgit's own verified private directory
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || convErr != nil || pid <= 0 {
		return false
	}
	isBroker := func() bool {
		argv, ok := processArgv(pid)
		return ok && len(argv) == 5 && argv[1] == brokerArg && argv[2] == sockPath
	}
	if !isBroker() {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil || proc.Signal(syscall.SIGTERM) != nil {
		return false
	}
	for deadline := time.Now().Add(brokerExitGrace); isBroker() && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	if isBroker() {
		_ = proc.Kill()
	}
	_ = os.Remove(oldest)
	_ = os.Remove(sockPath)
	return true
}

// touchPIDFile stamps sockPath's pidfile with now: its mtime is the broker's
// last use, which evictLRUBroker orders by.
func touchPIDFile(sockPath string) {
	now := time.Now()
	_ = os.Chtimes(pidPath(sockPath), now, now)
}

// runBroker is the broker process: it starts the server, then serves the
// inherited listener until the server dies or hangs, the socket is replaced,
// or no client has been connected for brokerIdle.
func runBroker(sockPath, repoRoot, specJSON string) int {
	_ = os.Unsetenv(brokerEnv)
	var bs brokerSpec
	if err := json.Unmarshal([]byte(specJSON), &bs); err != nil {
		return 2
	}
	ln, err := net.FileListener(os.NewFile(brokerListenFD, sockPath))
	if err != nil {
		return 2
	}
	ul, isUnix := ln.(*net.UnixListener)
	if !isUnix {
		return 2
	}
	own, err := os.Stat(sockPath) //nolint:gosec // argv written by spawnBroker, a path in the private runtime directory
	if err != nil {
		return 2
	}
	ownsSocket := func() bool {
		now, statErr := os.Stat(sockPath) //nolint:gosec // as above
		return statErr == nil && os.SameFile(own, now)
	}
	// A newer broker may have taken the path after this one was written off;
	// its files are not this one's to remove.
	defer func() {
		if ownsSocket() {
			_ = os.Remove(sockPath)          //nolint:gosec // as above
			_ = os.Remove(pidPath(sockPath)) //nolint:gosec // as above
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	child, degraded := dialOneShot(ctx, serverSpec{bin: bs.Bin, stdioArgs: bs.Args, initOptions: bs.InitOptions}, repoRoot)
	if degraded {
		cancel()
		return 1
	}
	defer func() {
		time.AfterFunc(brokerExitGrace, func() { os.Exit(1) })
		cancel()
		_ = child.Close()
	}()

	b := &broker{child: child.conn, locks: map[string]*sync.Mutex{}, warmup: bs.Warmup, stop: func() { _ = ul.Close() }}
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		<-term
		b.stop()
	}()
	go func() {
		<-child.conn.Done()
		b.stop()
	}()
	go func() {
		for range time.Tick(durationEnv("RGIT_LSP_SOCKET_CHECK", defaultBrokerSocketCheck)) {
			if _, statErr := os.Stat(repoRoot); !ownsSocket() || os.IsNotExist(statErr) { //nolint:gosec // argv written by spawnBroker
				b.stop()
			}
		}
	}()

	// The idle timeout is the accept deadline, armed only while no client is
	// connected, so it can never fire with a client attached.
	var mu sync.Mutex
	active := 0
	_ = ul.SetDeadline(time.Now().Add(max(brokerIdle(), brokerFirstAccept)))
	for {
		conn, err := ul.Accept()
		if err != nil {
			return 0
		}
		touchPIDFile(sockPath)
		mu.Lock()
		active++
		_ = ul.SetDeadline(time.Time{})
		mu.Unlock()
		go func() {
			b.serve(conn)
			mu.Lock()
			active--
			if active == 0 {
				_ = ul.SetDeadline(time.Now().Add(brokerIdle()))
			}
			mu.Unlock()
		}()
	}
}

type broker struct {
	child jsonrpc2.Conn
	// stop ends the broker; the next invocation starts a fresh one.
	stop func()
	// warmup stretches the per-query limit for a server that loads lazily.
	warmup time.Duration

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

type docParams struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
}

func docURI(params jsonrpc2.RawMessage) string {
	var p docParams
	_ = json.Unmarshal(params, &p)
	return p.TextDocument.URI
}

// serve answers one rgit connection until it closes. A didOpen is held here,
// not forwarded: the server sees it only inside query, so a client that dies
// mid-request leaves no document open in the server.
func (b *broker) serve(nc net.Conn) {
	conn := jsonrpc2.NewConn(jsonrpc2.NewStream(nc))
	opened := map[string]json.RawMessage{}
	conn.Go(context.Background(), func(ctx context.Context, req *jsonrpc2.Request) (any, error) {
		switch req.Method() {
		case "initialize":
			return json.RawMessage(`{"capabilities":{}}`), nil
		case "textDocument/didOpen":
			opened[docURI(req.Params())] = append(json.RawMessage(nil), req.Params()...)
		case "textDocument/didClose":
			delete(opened, docURI(req.Params()))
		case "textDocument/documentSymbol":
			uri := docURI(req.Params())
			open, ok := opened[uri]
			if !ok {
				return nil, jsonrpc2.NewError(jsonrpc2.InvalidParams, "document not open")
			}
			// Release the read loop: one invocation queries many files over
			// this connection at once.
			jsonrpc2.Async(ctx)
			return b.query(context.WithoutCancel(ctx), uri, open, req.Params())
		default:
			if req.IsCall() {
				return nil, jsonrpc2.ErrMethodNotFound
			}
		}
		return nil, nil //nolint:nilnil // a notification has no reply
	})
	<-conn.Done()
	_ = conn.Close()
}

// query runs one open/documentSymbol/close exchange against the server. The
// per-URI lock keeps two invocations verifying different text of one file
// (index against worktree) from reading each other's document.
func (b *broker) query(ctx context.Context, uri string, open json.RawMessage, params jsonrpc2.RawMessage) (any, error) {
	b.mu.Lock()
	l := b.locks[uri]
	if l == nil {
		l = &sync.Mutex{}
		b.locks[uri] = l
	}
	b.mu.Unlock()
	l.Lock()
	defer l.Unlock()

	ctx, cancel := context.WithTimeout(ctx, max(queryDeadline(), b.warmup))
	defer cancel()
	if err := b.child.Notify(ctx, "textDocument/didOpen", open); err != nil {
		b.stop()
		return nil, err
	}
	var result json.RawMessage
	_, err := b.child.Call(ctx, "textDocument/documentSymbol", params, &result)
	var closing docParams
	closing.TextDocument.URI = uri
	closeErr := b.child.Notify(ctx, "textDocument/didClose", closing)
	if ctx.Err() != nil || closeErr != nil {
		// A hung server, or one that may still hold this document open and
		// answer the next query with its text: neither is kept.
		b.stop()
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}
