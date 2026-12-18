package app

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

const releasePlanHelp = `usage: rgit release plan REPO...

Read-only release order for the named repos. A Go require line or package.json dependency
that names another listed repo (its go.mod module path without a /vN suffix, or its
package.json name) is an edge. Prints the topological levels (leaves first), each repo's
newest local tag and whether it is on the remote, every pin that lags the newest tag of the
repo it names (remote or local-only), and "push X before Y" for each edge. Writes nothing.
Exit 1 when any pin lags or the graph has a cycle, else 0.
`

type planRepo struct {
	name, top, module, pkg string
	deps                   map[string]string // dependency name or module -> pinned spec
	local, remote          string            // newest vX.Y.Z tags; "" when none
	remoteObj              string            // object of remote, when ls-remote named it
	resolved               map[string]string // other repo name -> pinned spec
}

var (
	reSemver     = regexp.MustCompile(`v?(\d+)\.(\d+)(?:\.(\d+))?`)
	reGoVSuffix  = regexp.MustCompile(`/v\d+$`)
	reGoModLine  = regexp.MustCompile(`^(?:require\s+)?(\S+)\s+(v\d\S*)`)
	reGoModStart = regexp.MustCompile(`^\s*module\s+(\S+)`)
)

// semverOf parses the leading vN.M(.P) of s.
func semverOf(s string) ([3]int, bool) {
	m := reSemver.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range 3 {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

func semverLess(a, b string) bool {
	x, _ := semverOf(a)
	y, _ := semverOf(b)
	return slices.Compare(x[:], y[:]) < 0
}

func newestTag(tags []string) string {
	best := ""
	for _, t := range tags {
		if _, ok := semverOf(t); ok && releaseTagRe.MatchString(t) && (best == "" || semverLess(best, t)) {
			best = t
		}
	}
	return best
}

func loadPlanRepo(repo string, d landDeps) (*planRepo, error) {
	top, err := toplevel(repo, d)
	if err != nil {
		return nil, fmt.Errorf("%s is not a git repo", repo)
	}
	p := &planRepo{name: filepath.Base(top), top: top, deps: map[string]string{}, resolved: map[string]string{}}
	if b, err := util.ReadFileInRoot(top, "go.mod"); err == nil {
		inBlock := false
		for line := range strings.SplitSeq(string(b), "\n") {
			line = strings.TrimSpace(line)
			switch {
			case reGoModStart.MatchString(line):
				p.module = reGoVSuffix.ReplaceAllString(reGoModStart.FindStringSubmatch(line)[1], "")
			case line == "require (":
				inBlock = true
			case line == ")":
				inBlock = false
			case inBlock || strings.HasPrefix(line, "require "):
				if m := reGoModLine.FindStringSubmatch(line); m != nil {
					p.deps[reGoVSuffix.ReplaceAllString(m[1], "")] = m[2]
				}
			}
		}
	}
	if b, err := util.ReadFileInRoot(top, "package.json"); err == nil {
		var pj struct {
			Name string            `json:"name"`
			Deps map[string]string `json:"dependencies"`
			Dev  map[string]string `json:"devDependencies"`
			Peer map[string]string `json:"peerDependencies"`
			Opt  map[string]string `json:"optionalDependencies"`
		}
		if json.Unmarshal(b, &pj) == nil {
			p.pkg = pj.Name
			for _, m := range []map[string]string{pj.Deps, pj.Dev, pj.Peer, pj.Opt} {
				maps.Copy(p.deps, m)
			}
		}
	}
	def, ok := defaultBranchChecked(top, d)
	if !ok {
		def = ""
	}
	out, _ := d.git.run(top, "tag", "--list", "v*")
	p.local = newestTag(strings.Fields(out))
	remote := upstreamRemote(top, def, d)
	if out, err := d.git.run(top, "ls-remote", "--tags", "--refs", remote); err == nil {
		var tags []string
		sha := map[string]string{}
		for line := range strings.SplitSeq(out, "\n") {
			if obj, ref, ok := strings.Cut(strings.TrimSpace(line), "\trefs/tags/"); ok {
				tags = append(tags, ref)
				sha[ref] = obj
			}
		}
		p.remote = newestTag(tags)
		p.remoteObj = sha[p.remote]
	}
	return p, nil
}

// pinLags says why spec of a dependency lags newest, or "".
func pinLags(spec, newest string) string {
	if newest == "" || strings.HasPrefix(spec, "link:") || strings.HasPrefix(spec, "file:") || strings.HasPrefix(spec, "workspace:") {
		return ""
	}
	if strings.Contains(spec, "-") && strings.HasPrefix(spec, "v") {
		return "pinned to pre-release or pseudo-version " + spec
	}
	if _, ref, ok := strings.Cut(spec, "#"); ok {
		spec = ref
		if _, isVer := semverOf(ref); !isVer {
			return "pinned to ref " + ref + ", not a tag"
		}
	}
	if _, ok := semverOf(spec); ok && semverLess(spec, newest) {
		return "pinned " + spec
	}
	return ""
}

func runReleasePlan(dir string, args []string, d landDeps) exitcode.Code {
	if len(args) == 0 {
		fmt.Fprint(d.stderr, releasePlanHelp)
		return exitcode.InvalidUsage
	}
	if slices.Contains(args, "-h") || slices.Contains(args, "--help") {
		fmt.Fprint(d.stdout, releasePlanHelp)
		return exitcode.Success
	}
	repos, edges, err := loadPlanGraph(dir, args, d)
	if err != nil {
		fmt.Fprintln(d.stderr, "rgit release plan: "+err.Error())
		return exitcode.GitFailure
	}
	cyclic := printPlanLevels(repos, edges, d)
	printPlanTags(repos, d)
	lagging := printPlanPins(repos, edges, d)
	if cyclic || lagging {
		return exitcode.LandRed
	}
	return exitcode.Success
}

// printPlanLevels prints the topological levels and reports whether a cycle remains.
func printPlanLevels(repos []*planRepo, edges map[*planRepo][]*planRepo, d landDeps) bool {
	done := map[*planRepo]bool{}
	for level := 0; len(done) < len(repos); level++ {
		var names []string
		var batch []*planRepo
		for _, p := range repos {
			if !done[p] && !slices.ContainsFunc(edges[p], func(o *planRepo) bool { return !done[o] }) {
				batch = append(batch, p)
				names = append(names, p.name)
			}
		}
		if len(batch) == 0 {
			var rest []string
			for _, p := range repos {
				if !done[p] {
					rest = append(rest, p.name)
				}
			}
			fmt.Fprintln(d.stdout, "cycle: "+strings.Join(rest, ", "))
			return true
		}
		for _, p := range batch {
			done[p] = true
		}
		fmt.Fprintf(d.stdout, "level %d: %s\n", level, strings.Join(names, ", "))
	}
	return false
}

func printPlanTags(repos []*planRepo, d landDeps) {
	for _, p := range repos {
		switch {
		case p.local == "" && p.remote == "":
			fmt.Fprintf(d.stdout, "tag %s: none\n", p.name)
		case p.local == "" || (p.remote != "" && semverLess(p.local, p.remote)):
			fmt.Fprintf(d.stdout, "tag %s: newest %s on the remote only\n", p.name, p.remote)
		case p.remote == p.local:
			fmt.Fprintf(d.stdout, "tag %s: %s pushed\n", p.name, p.local)
		default:
			fmt.Fprintf(d.stdout, "tag %s: %s local only (not pushed)\n", p.name, p.local)
		}
	}
}

// printPlanPins prints lagging pins and push-before lines and reports whether any pin lags.
func printPlanPins(repos []*planRepo, edges map[*planRepo][]*planRepo, d landDeps) bool {
	fail := false
	for _, p := range repos {
		for _, o := range edges[p] {
			newest, where := newestTag([]string{o.local, o.remote}), "pushed"
			if newest != "" && newest != o.remote {
				where = "local only"
			}
			if why := pinLags(p.resolved[o.name], newest); why != "" {
				fmt.Fprintf(d.stdout, "lag %s: %s on %s; newest %s (%s)\n", p.name, why, o.name, newest, where)
				fail = true
			}
			fmt.Fprintf(d.stdout, "push %s before %s\n", o.name, p.name)
		}
	}
	return fail
}

// loadPlanGraph loads the named repos and their dependency edges (dependent -> dependencies).
func loadPlanGraph(dir string, args []string, d landDeps) ([]*planRepo, map[*planRepo][]*planRepo, error) {
	var repos []*planRepo
	for _, a := range args {
		if dir != "" {
			a = underDir(dir, a)
		}
		p, err := loadPlanRepo(a, d)
		if err != nil {
			return nil, nil, err
		}
		repos = append(repos, p)
	}
	byKey := map[string]*planRepo{}
	for _, p := range repos {
		for _, k := range []string{p.module, p.pkg} {
			if k != "" {
				byKey[k] = p
			}
		}
	}
	edges := map[*planRepo][]*planRepo{} // dependent -> dependencies, in listed order
	for _, p := range repos {
		for _, k := range slices.Sorted(maps.Keys(p.deps)) {
			if o := byKey[k]; o != nil && o != p && !slices.Contains(edges[p], o) {
				edges[p] = append(edges[p], o)
				p.resolved[o.name] = p.deps[k]
			}
		}
	}
	return repos, edges, nil
}
