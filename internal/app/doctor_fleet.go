package app

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/prereq"
)

// fleetClones is where the fleet's canonical clones live (<root>/<Org>/<repo>).
const fleetClones = "/usr/local/src/com.github"

// fleetTool is an installed tool whose source clone doctor compares against. install is the
// documented reinstall command ("%s" is the clone path); empty when the clone documents none.
type fleetTool struct{ bin, org, repo, install string }

var fleetTools = []fleetTool{
	{"rgit", "Rethunk-Tech", "rethunk-git-cli", "make install (in %s)"},
	{"repo-ops", "Rethunk-Tech", "repo-ops", "uv tool install --reinstall git+file://%s"},
	{"gate", "Rethunk-Tech", "gate", ""},
	{"canon", "Rethunk-Tech", "canon", ""},
	{"bosun", "Rethunk-Tech", "bosun", ""},
}

var reSemver3 = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

func parseSemver(s string) (v [3]int, ok bool) {
	m := reSemver3.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

// fleetLagChecks warns (an OK check carrying the message, like withGHAuth) for each tool whose
// installed --version is older than its clone's newest v* tag. A tool or clone that is missing,
// or a version that does not parse, is skipped silently.
func fleetLagChecks(ctx context.Context, root string, tools []fleetTool) []prereq.Check {
	type slot struct {
		check prereq.Check
		hit   bool
	}
	slots := make([]slot, len(tools))
	var wg sync.WaitGroup
	for i, t := range tools {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, ok := fleetLagCheck(ctx, root, t)
			if ok {
				slots[i] = slot{check: c, hit: true}
			}
		}()
	}
	wg.Wait()
	var out []prereq.Check
	for _, s := range slots {
		if s.hit {
			out = append(out, s.check)
		}
	}
	return out
}

func fleetLagCheck(ctx context.Context, root string, t fleetTool) (prereq.Check, bool) {
	bin, err := exec.LookPath(t.bin)
	if err != nil {
		return prereq.Check{}, false
	}
	clone := filepath.Join(root, t.org, t.repo)
	tags, err := exec.CommandContext(ctx, "git", "-C", clone, "tag", "--list", "v*", "--sort=-v:refname").Output() //nolint:gosec // clone is a fixed fleet path joined with a table entry
	if err != nil {
		return prereq.Check{}, false
	}
	newest, _, _ := strings.Cut(strings.TrimSpace(string(tags)), "\n")
	ver, err := exec.CommandContext(ctx, bin, "--version").Output() //nolint:gosec // bin is the path exec.LookPath returned
	if err != nil {
		return prereq.Check{}, false
	}
	have, ok1 := parseSemver(string(ver))
	want, ok2 := parseSemver(newest)
	if !ok1 || !ok2 || have == want || !lessSemver(have, want) {
		return prereq.Check{}, false
	}
	msg := fmt.Sprintf("v%d.%d.%d installed, clone at %s", have[0], have[1], have[2], newest)
	if t.install != "" {
		msg += ": reinstall with " + fmt.Sprintf(t.install, clone)
	}
	return prereq.Check{Name: t.bin + " (lags clone)", OK: true, Detail: msg}, true
}

func lessSemver(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
