package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

type landDryRunRepo struct {
	Path   string   `json:"path"`
	Order  int      `json:"order"`
	Status string   `json:"status"`
	Detail string   `json:"detail,omitempty"`
	Route  string   `json:"route,omitempty"`
	Gate   string   `json:"gate,omitempty"`
	Ahead  []string `json:"ahead"`
}

// landDryRun prints, in run order, what a land would do to each repo, and changes nothing: no catch-up, gate or push.
func landDryRun(repos []string, asJSON bool, d landDeps) exitcode.Code {
	ordered := orderRepos(repos)
	d.ab = &landAB{}
	if d.sha == "" {
		ordered = orderByPins(ordered, pinDeps(ordered, d))
	}
	// Each repo may need a rules lookup, so they run d.jobs at once; plan keeps run order.
	plan := make([]landDryRunRepo, len(ordered))
	slots := make(chan struct{}, max(d.jobs, 1))
	var wg sync.WaitGroup
	for i, r := range ordered {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			plan[i] = dryRunRepo(r, d)
			plan[i].Order = i + 1
		})
	}
	wg.Wait()
	if asJSON {
		_ = json.NewEncoder(d.stdout).Encode(struct {
			Repos []landDryRunRepo `json:"repos"`
		}{plan})
		return exitcode.Success
	}
	for _, p := range plan {
		if p.Status != "would-land" {
			fmt.Fprintf(d.stdout, "%d. %s: skipped (%s)\n", p.Order, p.Path, p.Detail)
			continue
		}
		fmt.Fprintf(d.stdout, "%d. %s: would %s (gate: %s; %d ahead)\n", p.Order, p.Path, p.Route, p.Gate, len(p.Ahead))
		for _, c := range p.Ahead {
			fmt.Fprintf(d.stdout, "   %s\n", c)
		}
	}
	return exitcode.Success
}

func dryRunRepo(r string, d landDeps) landDryRunRepo {
	p := landDryRunRepo{Path: r, Ahead: []string{}}
	skip := func(why string) landDryRunRepo {
		p.Status, p.Detail = "skipped", why
		return p
	}
	repo, err := toplevel(r, d)
	if err != nil {
		return skip("not a git repo")
	}
	p.Path = repo
	def, ok := defaultBranchChecked(repo, d)
	if !ok {
		return skip("cannot determine default branch")
	}
	why, behind, first := landPreconditions(repo, def, d, true)
	if why != "" {
		return skip(why)
	}
	ahead := "@{u}..HEAD"
	if first != "" {
		ahead = "HEAD"
	}
	log, err := d.git.run(repo, "log", "--format=%h %s", ahead)
	if err != nil {
		return skip("no upstream")
	}
	log = strings.TrimSpace(log)
	if !d.noGate {
		names, err := untrackedNames(repo, d)
		if err != nil {
			return skip("cannot list untracked files")
		}
		if names != "" {
			return skip("untracked files (" + names + "); add or ignore them first")
		}
	}
	p.Ahead = strings.Split(log, "\n")
	remote := pushRemote(repo, def, d)
	var rules []string
	// A first push creates the branch, and landPreconditions has already refused a rule against that.
	if slug := slugFromOrigin(gitLine(repo, d, "config", "--get", "remote."+remote+".url")); slug != "" && first == "" {
		rules = lookupRules(slug, def, d)
	}
	needPR, mergeQueue := rulesNeedPR(rules)
	switch {
	case mergeQueue:
		p.Route = "queue"
	case needPR:
		p.Route = "PR"
	default:
		p.Route = "push"
	}
	p.Gate = "would run"
	switch {
	case d.noGate:
		p.Gate = "skipped (--no-gate)"
	case behind > 0:
		p.Gate = fmt.Sprintf("would run (after rebasing onto %d upstream commits)", behind)
	case d.wouldReuse != nil && d.wouldReuse(repo, headSHA(repo, d)):
		p.Gate = "would reuse pass"
	}
	p.Status = "would-land"
	return p
}
