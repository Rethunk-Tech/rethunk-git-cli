// Command rgit is git commit --only at symbol granularity when targets are named.
// See AGENTS.md for the governing invariant and docs/USAGE.md for the full
// command reference.
//
// Everything beyond process wiring lives in internal/app so it can be tested
// without building a binary.
package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/app"
)

// version is overridden at build time:
//
//	go build -ldflags "-X main.version=vX.Y.Z"
//
// Plain `go build`/`go install ./cmd/rgit` (docs/INSTALL.md's second and
// third documented paths) pass no such ldflags, so this stays "dev" until
// resolveVersion falls back to the toolchain's own embedded VCS metadata.
var version = "dev"

func main() {
	info, ok := debug.ReadBuildInfo()
	resolved := resolveVersion(version, info, ok)

	// Notified, not ignored: a SIGPIPE from any fd (a language-server socket, a
	// git child that closed stdin) must surface as an EPIPE write error, and
	// only a closed stdout or stderr ends the run. An ignored disposition
	// survives exec, so hooks and git would start with SIGPIPE off; a handled
	// one resets to the default in the child.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(ctx)
	pipe := &pipeState{cancel: cancel}
	code := app.Run(ctx, resolved, os.Args[1:], &pipeWriter{w: os.Stdout, st: pipe}, &pipeWriter{w: os.Stderr, st: pipe, mute: true})
	stop() // not deferred: os.Exit would skip it
	cancel()
	if pipe.broken.Load() {
		os.Exit(exitSIGPIPE)
	}
	os.Exit(int(code))
}

// exitSIGPIPE is 128+SIGPIPE, what a shell reports for a reader that went away.
const exitSIGPIPE = 141

// pipeState records that stdout or stderr hit EPIPE and cancels the run.
type pipeState struct {
	broken atomic.Bool
	cancel context.CancelFunc
}

// pipeWriter reports a broken stdout or stderr to its pipeState. After the
// pipe broke, a muted writer (stderr) drops output so the exit is silent.
type pipeWriter struct {
	w    io.Writer
	st   *pipeState
	mute bool
}

func (p *pipeWriter) Write(b []byte) (int, error) {
	if p.mute && p.st.broken.Load() {
		return len(b), nil
	}
	n, err := p.w.Write(b)
	if errors.Is(err, syscall.EPIPE) {
		p.st.broken.Store(true)
		p.st.cancel()
	}
	return n, err
}

// resolveVersion returns what rgit --version should report. The ldflags
// value wins whenever `make build`/`make install`/cmd/rgit-install set one
// (Makefile:12-14, cmd/rgit-install/main.go's ldflags helper) -- this never
// overrides it, so those two paths report exactly what they already report.
//
// Absent that, `go build`/`go install ./cmd/rgit` still get something truthful
// instead of the bare "dev" default: runtime/debug.ReadBuildInfo exposes the
// same VCS data the go tool embeds automatically from within a git checkout
// (`go version -m` on a plain build shows vcs.revision, vcs.time, and
// vcs.modified populated with no ldflags at all). Only vcs.revision and
// vcs.modified are used here -- vcs.time adds nothing git describe doesn't
// already convey via the revision itself.
//
// The dirty-suffix spelling ("-dirty") and the 7-character abbreviation
// match `git describe --tags --always --dirty`, which is what
// cmd/rgit-install's gitVersion (and Makefile's VERSION) already produce --
// deliberately the same shape either install path reports, not a second
// format.
func resolveVersion(ldflags string, info *debug.BuildInfo, ok bool) string {
	if ldflags != "" && ldflags != "dev" {
		return ldflags
	}
	if !ok || info == nil {
		return ldflags
	}

	// `go install ...@vX.Y.Z` builds from the module proxy rather than a
	// checkout, so the go tool stamps no vcs.* settings at all and the
	// revision path below finds nothing -- that install reported "dev" for a
	// precisely known release. Main.Version is the only thing that path
	// carries, so it is read first.
	//
	// An untagged local build instead gets a synthesized pseudo-version
	// ("v0.0.0-20260816043017-f5d09e331c0e"), which is skipped: the
	// abbreviated revision below says the same thing in the shape `git
	// describe` produces, which is what every other install path prints.
	if v := info.Main.Version; v != "" && v != "(devel)" && !strings.HasPrefix(v, "v0.0.0-") {
		return v
	}

	const shortHashLen = 7
	var revision string
	var modified bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if revision == "" {
		// No VCS metadata (e.g. built outside a git checkout, or with
		// -buildvcs=false) -- nothing truthful to report beyond the ldflags
		// default.
		return ldflags
	}
	if len(revision) > shortHashLen {
		revision = revision[:shortHashLen]
	}
	if modified {
		revision += "-dirty"
	}
	return revision
}
