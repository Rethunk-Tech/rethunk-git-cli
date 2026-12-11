package gitx

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// HasStash reports whether the repository has a stash ref.
func (r *Repo) HasStash(ctx context.Context) (bool, error) {
	_, ok, err := r.OpAndStash(ctx)
	return ok, err
}

// SparseCheckout reports whether git's sparse-checkout configuration is true.
func (r *Repo) SparseCheckout(ctx context.Context) (bool, error) {
	args := []string{"config", "--bool", "--get", "core.sparseCheckout"}
	res, err := r.run(ctx, nil, args...)
	if err != nil {
		return false, err
	}
	switch res.ExitCode {
	case 0:
		switch strings.TrimSpace(string(res.Stdout)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		default:
			return false, fmt.Errorf("git config core.sparseCheckout returned invalid value %q", strings.TrimSpace(string(res.Stdout)))
		}
	case 1:
		return false, nil
	default:
		return false, gitError(args, res)
	}
}

// Status is what one `git status --porcelain=v2 --branch` reports: the
// branch identity and the staged and unstaged path lists.
type Status struct {
	// Head is the branch name, "(detached)" on a detached HEAD.
	Head string
	// OID is HEAD's full object id, "(initial)" on an unborn branch.
	OID string
	// Upstream is the tracking ref's name; empty when none is configured or
	// its ref is gone (git then prints no ahead/behind line).
	Upstream string
	Ahead    int
	Behind   int
	// Staged and Unstaged are the paths whose index differs from HEAD and
	// whose worktree differs from the index. An unmerged path is in both.
	// Untracked files are in neither.
	Staged, Unstaged []string
}

// Status runs one `git status --porcelain=v2 --branch -z` with renames off
// and untracked files skipped, so no path-quoting rules apply.
func (r *Repo) Status(ctx context.Context) (*Status, error) {
	out, err := r.checked(ctx, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=no", "--no-renames")
	if err != nil {
		return nil, err
	}
	return parseStatusV2(out), nil
}

func parseStatusV2(out []byte) *Status {
	st := &Status{}
	upstream, hasAB := "", false
	for _, rec := range SplitNUL(out) {
		if rest, ok := strings.CutPrefix(rec, "# "); ok {
			key, val, _ := strings.Cut(rest, " ")
			switch key {
			case "branch.head":
				st.Head = val
			case "branch.oid":
				st.OID = val
			case "branch.upstream":
				upstream = val
			case "branch.ab":
				hasAB = true
				a, b, _ := strings.Cut(val, " ")
				st.Ahead, _ = strconv.Atoi(strings.TrimPrefix(a, "+"))
				st.Behind, _ = strconv.Atoi(strings.TrimPrefix(b, "-"))
			}
			continue
		}
		// "1 XY" has 8 fields before the path, "u XY" has 10.
		n := 9
		if strings.HasPrefix(rec, "u ") {
			n = 11
		} else if !strings.HasPrefix(rec, "1 ") {
			continue
		}
		f := strings.SplitN(rec, " ", n)
		if len(f) != n || len(f[1]) != 2 {
			continue
		}
		xy, path := f[1], f[n-1]
		if xy[0] != '.' {
			st.Staged = append(st.Staged, path)
		}
		if xy[1] != '.' {
			st.Unstaged = append(st.Unstaged, path)
		}
	}
	if hasAB {
		st.Upstream = upstream
	}
	return st
}
