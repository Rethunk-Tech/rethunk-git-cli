package app

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

const releaseRunHelp = `usage: rgit release run [--push] [--dry-run] [--minor REPO]... REPO...

Releases the named repos in the order of rgit release plan, leaves first. Per layer, each repo
with commits since its newest tag gets "rgit release vNEXT --no-push" (gate, local tag, nothing
published). Before the next layer, "repo-ops apply --local-tags" runs in each dependent of a
released repo (it bumps the pins to the unpushed local tag and commits them); it is skipped
with a note when repo-ops is not on PATH. The first red gate or failed step stops the run with
everything done so far left local. Without --push nothing is pushed. With --push, after the
whole chain is green, each released repo is pushed in layer order, one at a time, never forced.

NEXT is the newest tag with its patch raised; --minor REPO raises the minor instead (repeatable).
A major bump (--major, or a /vN module path change) stays a human release: run it by hand.
A cycle, or a repo that is not a git repo, is refused. --dry-run prints the ordered release,
apply and push actions and changes nothing.
`

// planLayers groups repos into dependency layers, leaves first; ok is false on a cycle.
func planLayers(repos []*planRepo, edges map[*planRepo][]*planRepo) ([][]*planRepo, bool) {
	done := map[*planRepo]bool{}
	var layers [][]*planRepo
	for len(done) < len(repos) {
		var batch []*planRepo
		for _, p := range repos {
			if !done[p] && !slices.ContainsFunc(edges[p], func(o *planRepo) bool { return !done[o] }) {
				batch = append(batch, p)
			}
		}
		if len(batch) == 0 {
			return nil, false
		}
		for _, p := range batch {
			done[p] = true
		}
		layers = append(layers, batch)
	}
	return layers, true
}

// nextTag raises the newest local or remote tag by a patch, or a minor when minor is set.
func nextTag(p *planRepo, minor bool) string {
	v, _ := semverOf(newestTag([]string{p.local, p.remote}))
	if minor {
		return fmt.Sprintf("v%d.%d.0", v[0], v[1]+1)
	}
	return fmt.Sprintf("v%d.%d.%d", v[0], v[1], v[2]+1)
}

// commitsSinceTag counts commits after the newest local or remote tag; with no tag every commit counts.
// A remote-only tag whose object is missing locally is not counted from root (needs fetch).
func commitsSinceTag(p *planRepo, d landDeps) int {
	rng := "HEAD"
	if t := newestTag([]string{p.local, p.remote}); t != "" {
		rng = t + "..HEAD"
		if t != p.local && p.remoteObj != "" {
			if _, err := d.git.run(p.top, "merge-base", "--is-ancestor", p.remoteObj, "HEAD"); err != nil {
				return 0
			}
			rng = p.remoteObj + "..HEAD"
		}
	}
	out, err := d.git.run(p.top, "rev-list", "--count", rng)
	n, _ := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0
	}
	return n
}

type runOpts struct {
	names, minors []string
	push, dry     bool
}

// parseRunArgs reads the run flags; ok is false when the run should end with code (help or a usage error).
func parseRunArgs(args []string, d landDeps) (o runOpts, code exitcode.Code, ok bool) {
	bad := func(msg string) (runOpts, exitcode.Code, bool) {
		fmt.Fprintln(d.stderr, "rgit release run: "+msg)
		return o, exitcode.InvalidUsage, false
	}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-h" || a == "--help":
			fmt.Fprint(d.stdout, releaseRunHelp)
			return o, exitcode.Success, false
		case a == "--push":
			o.push = true
		case a == "--dry-run":
			o.dry = true
		case a == "--major":
			return bad("a major release stays human: run rgit release vN.0.0 by hand")
		case a == "--minor":
			if i+1 >= len(args) {
				return bad("--minor needs a repo name")
			}
			i++
			o.minors = append(o.minors, args[i])
		case strings.HasPrefix(a, "-"):
			return bad(fmt.Sprintf("unrecognized argument %q", a))
		default:
			o.names = append(o.names, a)
		}
	}
	return o, exitcode.Success, true
}

func runReleaseRun(ctx context.Context, dir string, args []string, d landDeps) exitcode.Code {
	usage := func(msg string) exitcode.Code {
		fmt.Fprintln(d.stderr, "rgit release run: "+msg)
		return exitcode.InvalidUsage
	}
	o, code, ok := parseRunArgs(args, d)
	if !ok {
		return code
	}
	names, minors, push, dry := o.names, o.minors, o.push, o.dry
	if len(names) == 0 {
		return usage("no repos named")
	}
	repos, edges, err := loadPlanGraph(dir, names, d)
	if err != nil {
		return usage(err.Error())
	}
	layers, ok := planLayers(repos, edges)
	if !ok {
		return usage("refused: the repos form a dependency cycle (see rgit release plan)")
	}
	for _, m := range minors {
		if !slices.ContainsFunc(repos, func(p *planRepo) bool { return p.name == m }) {
			return usage("--minor " + m + " names no listed repo")
		}
	}
	hasApply := true
	if _, err := exec.LookPath("repo-ops"); err != nil {
		hasApply = false
		fmt.Fprintln(d.stdout, "note: repo-ops is not on PATH; pins are not bumped between layers")
	}

	var released []*planRepo
	tags := map[*planRepo]string{}
	for _, layer := range layers {
		var layerReleased []*planRepo
		for _, p := range layer {
			// A dry run cannot see the pin-bump commit repo-ops would add, so it lists every dependent.
			if commitsSinceTag(p, d) == 0 && (!dry || len(edges[p]) == 0) {
				fmt.Fprintf(d.stdout, "skip %s: no commits since %s\n", p.name, p.local)
				continue
			}
			tags[p] = nextTag(p, slices.Contains(minors, p.name))
			fmt.Fprintf(d.stdout, "release %s %s --no-push\n", p.name, tags[p])
			if dry {
				layerReleased = append(layerReleased, p)
				released = append(released, p)
				continue
			}
			if code := runReleaseWith(ctx, "", []string{"--repo", p.top, "--no-push", tags[p]}, d); code != exitcode.Success {
				fmt.Fprintf(d.stderr, "rgit release run: stopped at %s: release %s failed (exit %d); earlier work stays local\n", p.name, tags[p], int(code))
				return code
			}
			layerReleased = append(layerReleased, p)
			released = append(released, p)
		}
		if hasApply {
			if code := applyDependents(ctx, repos, edges, layerReleased, dry, d); code != exitcode.Success {
				return code
			}
		}
	}
	if !push {
		return exitcode.Success
	}
	return pushReleased(ctx, released, tags, dry, d)
}

// pushReleased pushes each released repo's tag in order through a plain release, stopping at the first failure.
func pushReleased(ctx context.Context, released []*planRepo, tags map[*planRepo]string, dry bool, d landDeps) exitcode.Code {
	for _, p := range released {
		fmt.Fprintf(d.stdout, "push %s %s\n", p.name, tags[p])
		if dry {
			continue
		}
		if code := runReleaseWith(ctx, "", []string{"--repo", p.top, tags[p]}, d); code != exitcode.Success {
			fmt.Fprintf(d.stderr, "rgit release run: stopped at %s: push of %s failed (exit %d)\n", p.name, tags[p], int(code))
			return code
		}
	}
	return exitcode.Success
}

// applyDependents runs repo-ops apply --local-tags in each repo that depends on a repo released in this layer.
func applyDependents(ctx context.Context, repos []*planRepo, edges map[*planRepo][]*planRepo, layerReleased []*planRepo, dry bool, d landDeps) exitcode.Code {
	for _, p := range repos {
		if !slices.ContainsFunc(edges[p], func(o *planRepo) bool { return slices.Contains(layerReleased, o) }) {
			continue
		}
		fmt.Fprintf(d.stdout, "apply %s: repo-ops apply --local-tags\n", p.name)
		if dry {
			continue
		}
		cmd := exec.CommandContext(ctx, "repo-ops", "apply", "--local-tags")
		cmd.Dir, cmd.Stdout, cmd.Stderr = p.top, d.stdout, d.stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(d.stderr, "rgit release run: stopped at %s: repo-ops apply failed: %v; earlier work stays local\n", p.name, err)
			return exitcode.GitFailure
		}
	}
	return exitcode.Success
}
