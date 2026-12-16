package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// gateResult is the file `gate --result FILE` writes about one invocation.
type gateResult struct {
	Code  int    `json:"code"`
	Head  string `json:"head"`
	Error string `json:"error"`
	Gates []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Log    string `json:"log"`
	} `json:"gates"`
}

// failed names the gates with status failed; a cancelled or skipped peer is not a failure.
func (r *gateResult) failed() (names []string, log string) {
	for _, g := range r.Gates {
		if g.Status == "failed" {
			names = append(names, g.Name)
			if log == "" {
				log = g.Log
			}
		}
	}
	return names, log
}

// reused reports that gate took a stored pass instead of running.
func (r *gateResult) reused() bool {
	if r.Code != 0 || len(r.Gates) == 0 {
		return false
	}
	for _, g := range r.Gates {
		if g.Status != "reused" {
			return false
		}
	}
	return true
}

var errGateNoResult = errors.New("rgit land needs a gate that supports --result (see `gate --help`)")

// gateFlagProbe caches whether gate has --result, checked once per process: an older gate would fail on
// the flag with a confusing usage error.
var gateFlagProbe struct {
	sync.Mutex
	known, has bool
}

// gateHasResultFlag runs the probe under ctx, so an interrupt or a hung gate cannot stall land here.
func gateHasResultFlag(ctx context.Context) bool {
	gateFlagProbe.Lock()
	defer gateFlagProbe.Unlock()
	if !gateFlagProbe.known {
		cmd, _, cancel := boundedCommand(ctx, childTimeout, "gate", "--help")
		defer cancel()
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return false
		}
		gateFlagProbe.known, gateFlagProbe.has = true, err == nil && bytes.Contains(out, []byte("--result"))
	}
	return gateFlagProbe.has
}

// runGateCmd runs a bare gate in dir and lets gate decide pass reuse. The result is read from this
// invocation's own --result file, never from an older record; nil when gate wrote none.
func runGateCmd(ctx context.Context, dir string, pushFollows bool) (string, *gateResult, error) {
	if !gateHasResultFlag(ctx) {
		return "", nil, errGateNoResult
	}
	tmp, err := os.MkdirTemp("", "rgit-gate-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	resultPath := filepath.Join(tmp, "result.json")
	// --fuzz: a local gate skips the fuzz gate, and a pre-push hook runs it,
	// so land gates with it for the hook's pass to match.
	args := []string{"-C", dir, "--fuzz", "--result", resultPath}
	// A pre-push hook that runs gate turns --isolate on by itself, and gate
	// reuses only a pass that ran the same way, so gate here as the hook
	// will and the push does not run everything a second time. Without a push
	// no hook runs, so there is nothing to match.
	if pushFollows && hasPrePushHook(ctx, dir) {
		args = append(args, "--isolate")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "gate", args...) //nolint:gosec // argv is constructed by rgit, never a shell string
	cmd.WaitDelay = childWaitDelay
	cmd.Stdin = nil
	// lets a repo's gate tell a land from a worker's run, e.g. to admit it past a build-tree cap
	cmd.Env = append(os.Environ(), "RGIT_LAND=1")
	var captured bytes.Buffer
	pr, pw := io.Pipe()
	outW := &lockedWriter{mu: new(sync.Mutex), w: &captured}
	cmd.Stdout = outW
	cmd.Stderr = io.MultiWriter(outW, pw)
	lim := newGateDeadline(ctx, cancel)
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		scanGateWait(pr, lim)
	}()
	runErr := cmd.Run()
	_ = pw.Close()
	<-scanned
	out, runErr := lim.finish(captured.Bytes(), runErr)
	var res *gateResult
	if b, rerr := os.ReadFile(resultPath); rerr == nil { //nolint:gosec // path in our own temp dir
		var r gateResult
		if json.Unmarshal(b, &r) == nil {
			res = &r
		}
	}
	if runErr != nil && res == nil {
		runErr = fmt.Errorf("gate wrote no result file: %w", runErr)
	}
	return out, res, runErr
}

// gateReuseListed reads `gate --json`'s top-level reuse: whether a bare run would reuse a stored pass of head.
func gateReuseListed(ctx context.Context, dir, head string) bool {
	cmd, _, cancel := boundedCommand(ctx, childTimeout, "gate", "-C", dir, "--fuzz", "--json")
	defer cancel()
	out, _ := cmd.Output()
	var listing struct {
		Reuse *struct {
			Head string `json:"head"`
		} `json:"reuse"`
	}
	if json.Unmarshal(out, &listing) != nil || listing.Reuse == nil {
		return false
	}
	return listing.Reuse.Head == strings.TrimSpace(head)
}

// gateResults keeps each dir's latest result for the gate seam, so a verdict is read from the run that produced it.
type gateResults struct {
	mu sync.Mutex
	m  map[string]*gateResult
}

func (g *gateResults) set(dir string, r *gateResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]*gateResult{}
	}
	g.m[dir] = r
}

func (g *gateResults) get(dir string) *gateResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[dir]
}
