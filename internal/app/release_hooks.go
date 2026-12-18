package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// releaseSpec is what .rgit.toml says about one release: the plain [release] table, or the
// [release.COMPONENT] table a prefixed component tag (cli-v1.2.3) names.
type releaseSpec struct {
	// TagPrefix goes before the vX.Y.Z argument to make the tag.
	TagPrefix string `toml:"tag-prefix"`
	// Paths are the directories whose version sites and CHANGELOG.md the release bumps;
	// none means the repo root.
	Paths   []string `toml:"paths"`
	Hook    []string `toml:"hook"`
	Prepare []string `toml:"prepare"`
	// Sites are extra version files bumped in the release commit; paths are repo-root relative.
	Sites []releaseSite `toml:"sites"`
}

// loadReleaseSpec reads the release table for component ("" is plain [release], which has no
// tag-prefix or paths) from the repo's .rgit.toml; no file means an empty plain spec. Unknown
// keys and wrong types are errors, as is a component the file does not define.
func loadReleaseSpec(top, component string) (releaseSpec, error) {
	b, err := util.ReadFileInRoot(top, ".rgit.toml")
	if os.IsNotExist(err) {
		b, err = nil, nil
	}
	if err != nil {
		return releaseSpec{}, err
	}
	var raw struct {
		Release map[string]any `toml:"release"`
	}
	if err := toml.Unmarshal(b, &raw); err != nil {
		return releaseSpec{}, fmt.Errorf(".rgit.toml: %w", err)
	}
	// Plain keys and component tables share [release]; split them, then decode each strictly.
	plain, tables := map[string]any{}, map[string]any{}
	for k, v := range raw.Release {
		if _, ok := v.(map[string]any); ok {
			tables[k] = v
		} else {
			plain[k] = v
		}
	}
	for name, t := range tables {
		if _, err := decodeReleaseSpec(t); err != nil {
			return releaseSpec{}, fmt.Errorf("[release.%s]: %w", name, err)
		}
	}
	plainSpec, err := decodeReleaseSpec(plain)
	if err != nil {
		return releaseSpec{}, err
	}
	if component == "" {
		if plainSpec.TagPrefix != "" || plainSpec.Paths != nil {
			return releaseSpec{}, errors.New(".rgit.toml: tag-prefix and paths belong in a [release.COMPONENT] table")
		}
		return plainSpec, nil
	}
	t, ok := tables[component]
	if !ok {
		return releaseSpec{}, fmt.Errorf("unknown component %q: no [release.%s] in .rgit.toml", component, component)
	}
	spec, _ := decodeReleaseSpec(t)
	if spec.TagPrefix == "" {
		return releaseSpec{}, fmt.Errorf("[release.%s]: tag-prefix is required", component)
	}
	for _, p := range spec.Paths {
		if c := path.Clean(p); path.IsAbs(p) || c == ".." || strings.HasPrefix(c, "../") {
			return releaseSpec{}, fmt.Errorf("[release.%s]: path %q must stay inside the repo", component, p)
		}
	}
	return spec, nil
}

// decodeReleaseSpec strictly decodes one parsed table.
func decodeReleaseSpec(table any) (releaseSpec, error) {
	b, err := toml.Marshal(table)
	if err != nil {
		return releaseSpec{}, fmt.Errorf(".rgit.toml: %w", err)
	}
	var spec releaseSpec
	if err := toml.NewDecoder(bytes.NewReader(b)).DisallowUnknownFields().Decode(&spec); err != nil {
		if sm, ok := errors.AsType[*toml.StrictMissingError](err); ok {
			return releaseSpec{}, fmt.Errorf(".rgit.toml: unknown key\n%s", sm.String())
		}
		return releaseSpec{}, fmt.Errorf(".rgit.toml: %w", err)
	}
	return spec, nil
}

// remoteTagCommit is the peeled commit named by ls-remote --tags for tag, or the object
// itself when the remote has no peeled line.
func remoteTagCommit(out, tag string) string {
	want := "refs/tags/" + tag
	direct, peeled := "", ""
	for line := range strings.SplitSeq(out, "\n") {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue
		}
		switch ref {
		case want + "^{}":
			peeled = sha
		case want:
			direct = sha
		}
	}
	if peeled != "" {
		return peeled
	}
	return direct
}

// remoteTagPointsAt is true when ls-remote names commit, either peeled or as a tag object we can peel.
func remoteTagPointsAt(top, out, tag, commit string, d landDeps) bool {
	obj := remoteTagCommit(out, tag)
	if obj == "" {
		return false
	}
	if obj == commit {
		return true
	}
	peeled, err := d.git.run(top, "rev-parse", "-q", "--verify", obj+"^{commit}")
	return err == nil && strings.TrimSpace(peeled) == commit
}

// releaseHooksResume finds where a rerun with hooks picks up: tagOut when the tag is on the
// remote and locally at the pushed chore(release) commit (go straight to the hooks); untagged
// when that commit is pushed with no tag anywhere (the PR route: tag it, then hooks).
func releaseHooksResume(top, remote, tag string, d landDeps) (sha string, tagOut, untagged bool) {
	subject := "chore(release): " + tag
	if s, ok := resumableTag(top, tag, d); ok {
		if _, err := d.git.run(top, "merge-base", "--is-ancestor", s, "HEAD"); err != nil {
			return "", false, false
		}
		out, err := d.git.run(top, "ls-remote", "--tags", remote, "refs/tags/"+tag)
		if err == nil && remoteTagPointsAt(top, out, tag, s, d) {
			return s, true, false
		}
		return "", false, false
	}
	if _, err := d.git.run(top, "rev-parse", "-q", "--verify", "refs/tags/"+tag); err == nil {
		return "", false, false
	}
	if out, err := d.git.run(top, "ls-remote", "--tags", remote, "refs/tags/"+tag); err != nil || strings.TrimSpace(out) != "" {
		return "", false, false
	}
	out, err := d.git.run(top, "log", "--fixed-strings", "--grep="+subject, "--format=%H%x09%s", "@{u}")
	if err != nil {
		return "", false, false
	}
	for line := range strings.SplitSeq(out, "\n") {
		h, s, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || s != subject {
			continue
		}
		if _, err := d.git.run(top, "merge-base", "--is-ancestor", h, "HEAD"); err == nil {
			return h, false, true
		}
	}
	return "", false, false
}

// printReleaseHooksDry says what the hooks would do; nothing runs.
func printReleaseHooksDry(top string, hooks []string, d landDeps) {
	for i, h := range hooks {
		fmt.Fprintf(d.stdout, "%s: would run hook %d/%d: %s\n", top, i+1, len(hooks), h)
	}
	fmt.Fprintln(d.stdout, top+": would land any commits the hooks make")
}

// runReleaseHooks runs each hook in order from the repo root, then lands whatever commits they made.
func runReleaseHooks(ctx context.Context, top, landTarget, remote, tag, ver, sha string, hooks []string, d landDeps) exitcode.Code {
	env := append(os.Environ(),
		"RGIT_RELEASE_VERSION="+ver,
		"RGIT_RELEASE_TAG="+tag,
		"RGIT_RELEASE_SHA="+sha,
		"RGIT_RELEASE_REPO="+top,
		"RGIT_RELEASE_REMOTE="+remote,
	)
	for i, h := range hooks {
		fmt.Fprintf(d.stderr, "%s: hook %d/%d: %s\n", top, i+1, len(hooks), h)
		cmd := exec.CommandContext(ctx, "sh", "-c", h) //nolint:gosec // hooks are committed repo code, trusted like the gate
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = top, env, d.stderr, d.stderr
		if err := cmd.Run(); err != nil {
			status := -1
			if ee, ok := errors.AsType[*exec.ExitError](err); ok {
				status = ee.ExitCode()
			}
			fmt.Fprintf(d.stderr, "%s: hook %d failed (exit %d); rerun rgit release %s to resume\n", top, i+1, status, tag)
			return exitcode.LandRed
		}
	}
	head, err := d.git.run(top, "rev-parse", "HEAD")
	if err == nil && strings.TrimSpace(head) == sha {
		return exitcode.Success
	}
	res := landOne(landTarget, d)
	printLandResults([]landResult{res}, false, d)
	if res.Kind == landRed {
		return exitcode.LandRed
	}
	if res.Kind != landPushed {
		fmt.Fprintln(d.stderr, "rgit release: hook commits not pushed directly; they land after merging")
		return exitcode.LandSkipped
	}
	return exitcode.Success
}

// printReleasePrepareDry says what the prepare commands would do; nothing runs.
func printReleasePrepareDry(top string, prepare []string, d landDeps) {
	for i, p := range prepare {
		fmt.Fprintf(d.stdout, "%s: would run prepare %d/%d: %s\n", top, i+1, len(prepare), p)
	}
}

// runReleasePrepare runs each prepare command after the bump and returns the files it changed:
// tracked modifications and new unignored untracked files that were not already dirty. On failure
// it restores those and the bumped paths so the tree is as before the release.
func runReleasePrepare(ctx context.Context, top, remote, tag, ver string, prepare, bumped []string, d landDeps) (paths []string, ok bool) {
	state := func() (tracked, untracked []string) {
		out, _ := d.git.run(top, "diff", "-z", "--name-only", "HEAD")
		tracked = gitx.SplitNUL([]byte(out))
		out, _ = d.git.run(top, "ls-files", "-z", "--others", "--exclude-standard")
		return tracked, gitx.SplitNUL([]byte(out))
	}
	t0, u0 := state()
	env := append(os.Environ(),
		"RGIT_RELEASE_VERSION="+ver,
		"RGIT_RELEASE_TAG="+tag,
		"RGIT_RELEASE_REPO="+top,
		"RGIT_RELEASE_REMOTE="+remote,
	)
	failed := 0
	for i, p := range prepare {
		fmt.Fprintf(d.stderr, "%s: prepare %d/%d: %s\n", top, i+1, len(prepare), p)
		cmd := exec.CommandContext(ctx, "sh", "-c", p) //nolint:gosec // prepare commands are committed repo code, trusted like the gate
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = top, env, d.stderr, d.stderr
		if err := cmd.Run(); err != nil {
			failed = i + 1
			break
		}
	}
	t1, u1 := state()
	newTracked, newUntracked := diffNames(t1, t0), diffNames(u1, u0)
	if failed > 0 {
		fmt.Fprintf(d.stderr, "%s: prepare %d failed; release stopped, tree restored\n", top, failed)
		restore := append(append([]string{}, bumped...), newTracked...)
		if len(restore) > 0 {
			_, _ = d.git.run(top, append([]string{"restore", "--source=HEAD", "--staged", "--worktree", "--"}, restore...)...)
		}
		_ = util.InRoot(top, func(root *os.Root) error {
			for _, f := range newUntracked {
				_ = root.Remove(f)
			}
			return nil
		})
		return nil, false
	}
	return append(newTracked, newUntracked...), true
}

// diffNames returns the names in a that are not in b.
func diffNames(a, b []string) []string {
	seen := make(map[string]bool, len(b))
	for _, n := range b {
		seen[n] = true
	}
	var out []string
	for _, n := range a {
		if !seen[n] {
			out = append(out, n)
		}
	}
	return out
}
