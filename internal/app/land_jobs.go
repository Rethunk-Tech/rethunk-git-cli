package app

import (
	"context"
	"encoding/json"
	"io"
	"sync"
)

// landRun lands the ordered repos, up to d.jobs at once. A repo waits for the repos it pins; an
// umbrella waits for every repo ordered before it.
type landRun struct {
	ctx      context.Context //nolint:containedctx // per-run bag, bound to the run's signal context
	ordered  []string
	deps     map[string][]string
	d        landDeps
	finished []chan struct{}
	slots    chan struct{}
	results  []landResult

	// mu guards the verdict fields and redRepos; addMu keeps each repo's result and --stream line whole.
	mu                                      sync.Mutex
	addMu                                   sync.Mutex
	redRepos                                map[string]bool
	subRed                                  bool
	red, caughtUpFail, blocked, notEnqueued bool
}

func newLandRun(ctx context.Context, ordered []string, deps map[string][]string, d landDeps) *landRun {
	if d.jobs > 1 && len(ordered) > 1 {
		// One lock for both streams, so concurrent repos write whole lines and whole --stream objects.
		var outMu sync.Mutex
		d.stdout = &lockedWriter{mu: &outMu, w: d.stdout}
		d.stderr = &lockedWriter{mu: &outMu, w: d.stderr}
	}
	r := &landRun{
		ctx: ctx, ordered: ordered, deps: deps, d: d,
		finished: make([]chan struct{}, len(ordered)),
		slots:    make(chan struct{}, max(d.jobs, 1)),
		results:  make([]landResult, len(ordered)),
		redRepos: map[string]bool{},
	}
	for i := range r.finished {
		r.finished[i] = make(chan struct{})
	}
	return r
}

func (l *landRun) landAll() {
	if l.d.stream {
		// Tells a reader that start lines follow, so a repo without one is still queued.
		_, _ = io.WriteString(l.d.stdout, "{\"starts\":true}\n")
	}
	var wg sync.WaitGroup
	for i, repo := range l.ordered {
		// Slots go out in order, so --jobs 1 lands exactly as one at a time did; a waiting repo
		// only ever waits on earlier ones, which hold slots already, so this cannot deadlock.
		l.slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-l.slots }()
			defer close(l.finished[i])
			for _, j := range l.waitsOf(i, repo) {
				<-l.finished[j]
			}
			l.add(i, l.landRepo(repo))
		})
	}
	wg.Wait()
}

// waitsOf is the indexes of the earlier repos repo must see finished first.
func (l *landRun) waitsOf(i int, repo string) []int {
	var waits []int
	if isUmbrella(repo) {
		for j := range i {
			waits = append(waits, j)
		}
		return waits
	}
	for _, dep := range l.deps[repo] {
		for j := range i {
			if l.ordered[j] == dep {
				waits = append(waits, j)
			}
		}
	}
	return waits
}

func (l *landRun) add(i int, res landResult) {
	l.addMu.Lock()
	defer l.addMu.Unlock()
	l.results[i] = res
	if l.d.stream {
		_ = json.NewEncoder(l.d.stdout).Encode(landStreamLine{Repo: jsonResults([]landResult{res})[0]})
	}
}

func skipped(repo, why string) landResult {
	return landResult{Repo: repo, Kind: landSkipped, Lines: []string{repo + ": skipped (" + why + ")"}}
}

func (l *landRun) landRepo(r string) landResult {
	if l.d.draining != nil && l.d.draining.Load() {
		return skipped(r, "draining")
	}
	od := l.d
	od.known = resolveKnown(r, l.d)
	if l.d.stream {
		// One Encode is one Write, so the shared lock keeps the line whole.
		od.onStart = func(path, step string) {
			_ = json.NewEncoder(l.d.stdout).Encode(landStartLine{Start: landStart{Path: path, Step: step}})
		}
	}
	if l.d.sha == "" {
		failed, fetched := catchUp(l.ctx, r, od)
		od.fetched = fetched
		l.mu.Lock()
		l.caughtUpFail = l.caughtUpFail || failed
		l.mu.Unlock()
	}
	l.mu.Lock()
	skipSub := l.subRed && isUmbrella(r)
	pinned := redDep(l.deps[r], l.redRepos)
	l.mu.Unlock()
	if skipSub {
		// An umbrella pushed past a red submodule can point at a commit that never reached its remote.
		return skipped(r, "a submodule repo is red")
	}
	if pinned != "" {
		// The consumer's pin names a commit of a repo that was not pushed, so the remote could never resolve it.
		return skipped(r, "pinned repo "+pinned+" is red")
	}
	res := landOne(r, od)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.blocked = l.blocked || skipNeedsAction(res)
	l.notEnqueued = l.notEnqueued || res.NotEnqueued
	if res.Kind == landRed {
		l.red = true
		l.redRepos[r] = true
		l.subRed = l.subRed || !isUmbrella(r)
	}
	return res
}
