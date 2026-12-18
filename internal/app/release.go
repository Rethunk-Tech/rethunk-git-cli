package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

const releaseUsageLine = "usage: rgit release [COMPONENT] vX.Y.Z [--repo PATH] [--dry-run] [--no-push]"

const releaseHelp = releaseUsageLine + `

Cut one version (vX.Y.Z or vN.M): bump every version site to X.Y.Z, commit "chore(release): vX.Y.Z",
land it (gate, then push; stops if red), tag vX.Y.Z on the pushed commit, push the
tag, then make install as land --install does. The tag's message is vX.Y.Z plus the
"## [X.Y.Z]" section of CHANGELOG.md.

Refused before anything changes: the tag exists locally or on the remote, tracked
files are dirty, the default branch is behind its upstream, HEAD is not the
default branch, or CHANGELOG.md has no "## [X.Y.Z]" section and no entries under
"## [Unreleased]". A red gate leaves no tag; the same release then lands the unpushed
chore(release) commit, even under later fixes. A failed tag push leaves the local tag;
the same release pushes it. A local tag after the unpushed chore(release) commit, with only dependency
bumps (chore(deps/build(deps/deps subjects, or manifest and lockfile changes) between, is accepted: the
commits land and the tag is pushed as it is. With --no-push (or RGIT_RELEASE_NO_PUSH=1) everything but publishing runs: bump, commit,
the gate, the local tag, the local install. The commit push, the tag push and the [release]
hooks are held; a later plain release of the same version pushes both, then runs the hooks.
A land that goes to a PR instead of a direct push stops
before the tag: tag after it merges.

Version sites bumped when present (each printed; "no version site found" if none):
  package.json "version"; manifest.json "version" (only with "manifest_version");
  pyproject.toml [project]/[tool.poetry] version (then uv lock
  when uv.lock exists); Cargo.toml [package] version (then cargo update -p NAME, offline,
  when Cargo.lock exists); a tracked Go file's var Version = "..."; build/config.yml
  info.version (any depth); the "| X.Y.x (current) | Yes |" row of SECURITY.md (a new row is inserted
  and the old one loses "(current)"); CHANGELOG.md "## [Unreleased]" (a dated
  "## [X.Y.Z]" heading goes under a fresh one); extra files named by [release] sites in .rgit.toml
  (path or glob, plus key = "a.b" JSON key path or pattern = regexp whose first group is the version),
  refused before any change when a path, key or match is missing. A Go module whose path ends in /vN
  and whose new major is higher is rewritten to /vM in go.mod and every tracked .go
  file. vendor/, testdata/ and third_party/ Go files are skipped; more than one
  remaining var Version is refused. Go CLIs versioned from git describe need no file.

rgit release plan REPO... prints the release order of several repos (read-only; see its --help).
rgit release run [--push] [--minor REPO]... REPO... releases the repos in plan order (see its --help).

COMPONENT names a [release.COMPONENT] table of .rgit.toml: the tag is its tag-prefix plus
vX.Y.Z (cli-v1.2.3), and only the sites and CHANGELOG.md under its paths are bumped.

Flags:
  --repo PATH  repository to release (default: the current directory)
  --dry-run    run the refusal checks and print each bump site, the land route and the tag; write nothing
  -h, --help   show this help and exit

Full reference: docs/USAGE.md
`

var releaseTagRe = regexp.MustCompile(`^v(\d+)\.(\d+)(?:\.(\d+))?$`)

func runRelease(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	return runReleaseWith(ctx, dir, args, defaultLandDeps(ctx, stdout, stderr))
}

// releaseSubcommand runs plan or run when args name one rather than a version.
func releaseSubcommand(ctx context.Context, dir string, args []string, d landDeps) (exitcode.Code, bool) {
	if len(args) == 0 || (len(args) > 1 && releaseTagRe.MatchString(args[1])) {
		return 0, false
	}
	switch args[0] {
	case "plan":
		return runReleasePlan(dir, args[1:], d), true
	case "run":
		return runReleaseRun(ctx, dir, args[1:], d), true
	}
	return 0, false
}

func runReleaseWith(ctx context.Context, dir string, args []string, d landDeps) exitcode.Code {
	if code, ok := releaseSubcommand(ctx, dir, args, d); ok {
		return code
	}
	usage := func(msg string) exitcode.Code {
		fmt.Fprintln(d.stderr, "rgit release: "+msg)
		fmt.Fprintln(d.stderr, releaseUsageLine)
		return exitcode.InvalidUsage
	}
	var pos []string
	repo, dry := dir, false
	noPush, _ := strconv.ParseBool(os.Getenv("RGIT_RELEASE_NO_PUSH"))
	args = normalizeValueFlags(args, map[string]string{"--repos": "--repo"}, map[string]string{"--repo": "a directory"})
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--help" || a == "-h":
			fmt.Fprint(d.stdout, releaseHelp)
			return exitcode.Success
		case a == "--repo":
			val, next, ok := landFlagValue(args, i)
			if !ok {
				return usage("--repo needs a directory")
			}
			i = next
			repo = val
			if dir != "" {
				repo = underDir(dir, repo)
			}
		case a == "--dry-run":
			dry = true
		case a == "--no-push":
			noPush = true
		case strings.HasPrefix(a, "-"):
			return usage(fmt.Sprintf("unrecognized argument %q", a))
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 || len(pos) > 2 {
		return usage("one version, optionally after a component")
	}
	component, tag := "", pos[len(pos)-1]
	if len(pos) == 2 {
		component = pos[0]
	}
	m := releaseTagRe.FindStringSubmatch(tag)
	if m == nil {
		return usage("version must look like vX.Y.Z or vN.M")
	}
	if repo == "" {
		repo = "."
	}
	ver := strings.TrimPrefix(tag, "v")

	top, err := toplevel(repo, d)
	if err != nil {
		fmt.Fprintln(d.stderr, "rgit release: "+repo+" is not a git repo")
		return exitcode.GitFailure
	}
	// land takes its repos as list elements, which gosec's taint analysis does not follow from a string.
	landTarget := orderRepos([]string{top})[0]
	def, ok := defaultBranchChecked(top, d)
	if !ok {
		fmt.Fprintln(d.stderr, "rgit release: cannot determine default branch")
		return exitcode.LandSkipped
	}
	spec, err := loadReleaseSpec(top, component)
	if err != nil {
		fmt.Fprintln(d.stderr, "rgit release: "+err.Error())
		return exitcode.InvalidUsage
	}
	hooks, prepare, paths, sites := spec.Hook, spec.Prepare, spec.Paths, spec.Sites
	rerun := strings.TrimSpace(component + " " + tag)
	tag = spec.TagPrefix + tag
	if len(hooks) > 0 && !noPush {
		remote := upstreamRemote(top, def, d)
		if sha, tagOut, untagged := releaseHooksResume(top, remote, tag, d); tagOut || untagged {
			if names := dirtyTracked(top, d); len(names) > 0 {
				fmt.Fprintln(d.stderr, "rgit release: refused: "+dirtySkipLine(top, names))
				return exitcode.LandSkipped
			}
			return resumeAtHooks(ctx, top, landTarget, def, remote, tag, ver, sha, tagOut, hooks, paths, dry, d)
		}
	}
	if why := releaseRefusal(top, def, tag, paths, d); why != "" {
		fmt.Fprintln(d.stderr, "rgit release: refused: "+why)
		return exitcode.LandSkipped
	}
	if _, err := planSites(top, sites, ver); err != nil {
		fmt.Fprintln(d.stderr, "rgit release: refused: "+err.Error())
		return exitcode.LandSkipped
	}
	return finishRelease(ctx, top, landTarget, def, tag, m[1], ver, rerun, paths, sites, hooks, prepare, dry, noPush, d)
}

func finishRelease(ctx context.Context, top, landTarget, def, tag, major, ver, rerun string, paths []string, sites []releaseSite, hooks, prepare []string, dry, noPush bool, d landDeps) exitcode.Code {
	resumeSHA, resume := resumableTag(top, tag, d)
	mergedSHA := ""
	if !resume && !tagExists(top, tag, d) {
		mergedSHA = squashedRelease(ctx, top, major, ver, paths, sites, d)
	}
	if dry {
		if mergedSHA != "" {
			fmt.Fprintf(d.stdout, "%s: release %s is already merged at %s; would tag it\n", top, tag, mergedSHA)
			return exitcode.Success
		}
		return releaseDryWithHooks(ctx, top, def, tag, major, ver, resumeSHA, resume, noPush, hooks, prepare, paths, sites, d)
	}
	if resume {
		return resumeTagPush(ctx, top, landTarget, def, tag, ver, resumeSHA, noPush, hooks, d)
	}
	if mergedSHA != "" {
		if noPush {
			return releaseLocal(ctx, top, landTarget, tag, rerun, hooks, paths, d)
		}
		return resumeAtHooks(ctx, top, landTarget, def, upstreamRemote(top, def, d), tag, ver, mergedSHA, false, hooks, paths, false, d)
	}

	if code := commitReleaseBump(ctx, top, tag, major, ver, prepare, paths, sites, upstreamRemote(top, def, d), d); code != exitcode.Success {
		return code
	}

	if noPush {
		return releaseLocal(ctx, top, landTarget, tag, rerun, hooks, paths, d)
	}
	return releaseLandAndTag(ctx, top, landTarget, def, tag, ver, hooks, paths, d)
}

// squashedRelease is the synchronized upstream tip when its changelog already has the release heading and
// every version site already reads ver: a release PR merged under any title (squash included), or a later
// empty release commit on top of it, then gets tagged instead of a second release commit.
func squashedRelease(ctx context.Context, repo, major, ver string, paths []string, sites []releaseSite, d landDeps) string {
	sha := headSHA(repo, d)
	upstream, err := d.git.run(repo, "rev-parse", "@{u}")
	if err != nil || sha == "" || sha != strings.TrimSpace(upstream) {
		return ""
	}
	rel, ok := scopeChangelog(repo, paths)
	if !ok {
		return ""
	}
	heading := "## [" + ver + "]"
	cl, err := d.git.run(repo, "show", sha+":"+rel)
	if err != nil || !strings.Contains(cl, heading) {
		return ""
	}
	scratch, err := os.MkdirTemp("", "rgit-release-resume-")
	if err != nil {
		return ""
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := copyTrackedForDryRun(repo, scratch, d); err != nil {
		return ""
	}
	changed, _, err := bumpScoped(ctx, scratch, paths, sites, d, major, ver)
	if err != nil || len(changed) != 0 {
		return ""
	}
	return sha
}

func releaseLandAndTag(ctx context.Context, top, landTarget, def, tag, ver string, hooks, paths []string, d landDeps) exitcode.Code {
	res := landOne(landTarget, d)
	printLandResults([]landResult{res}, false, d)
	if res.Kind == landRed {
		return exitcode.LandRed
	}
	if res.Kind != landPushed {
		fmt.Fprintln(d.stderr, "rgit release: not pushed directly; tag "+tag+" after it merges")
		return exitcode.LandSkipped
	}

	if !tagExists(top, tag, d) {
		if out, err := createReleaseTag(top, tag, res.SHA, paths, d); err != nil {
			fmt.Fprintln(d.stderr, summaryRed(top, out))
			return exitcode.GitFailure
		}
	}
	return pushTagAndInstall(ctx, top, landTarget, def, tag, ver, res.SHA, hooks, d)
}

func resumeTagPush(ctx context.Context, top, landTarget, def, tag, ver, sha string, noPush bool, hooks []string, d landDeps) exitcode.Code {
	if noPush {
		fmt.Fprintf(d.info(), "%s: %s is already committed and tagged; the tag push is held\n", top, tag)
		return exitcode.Success
	}
	return pushTagAndInstall(ctx, top, landTarget, def, tag, ver, sha, hooks, d)
}

func tagExists(repo, tag string, d landDeps) bool {
	_, err := d.git.run(repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag)
	return err == nil
}

// releaseLocal is --no-push after the release commit: gate it, tag it locally, install, and say what is held.
func releaseLocal(ctx context.Context, top, landTarget, tag, rerun string, hooks, paths []string, d landDeps) exitcode.Code {
	gated, line, _, ok := gateHeadSHA(top, d)
	if !ok {
		fmt.Fprintln(d.stderr, line)
		return exitcode.LandRed
	}
	if !tagExists(top, tag, d) {
		if out, err := createReleaseTag(top, tag, gated, paths, d); err != nil {
			fmt.Fprintln(d.stderr, summaryRed(top, out))
			return exitcode.GitFailure
		}
	}
	fmt.Fprintf(d.info(), "%s: tagged %s at %s (local)\n", top, tag, gated)
	code := exitcode.Success
	if installOne(ctx, landTarget, d) {
		code = exitcode.LandInstallFailed
	}
	fmt.Fprintf(d.stderr, "push held: rerun rgit release %s to push %s and run %d hook(s)\n", rerun, tag, len(hooks))
	return code
}

// releaseDryWithHooks is the dry run: the release (or the push of an unpushed tag), then the hooks it would run.
func releaseDryWithHooks(ctx context.Context, top, def, tag, major, ver, resumeSHA string, resume, noPush bool, hooks, prepare, paths []string, sites []releaseSite, d landDeps) exitcode.Code {
	code := exitcode.Success
	if resume {
		fmt.Fprintf(d.stdout, "%s: %s is tagged at %s but not pushed; would push the tag\n", top, tag, resumeSHA)
	} else {
		code = releaseDryRun(ctx, top, def, tag, major, ver, noPush, paths, sites, d)
		if code == exitcode.Success && !pendingReleaseCommit(top, tag, d) {
			printReleasePrepareDry(top, prepare, d)
		}
	}
	if code == exitcode.Success && noPush {
		fmt.Fprintf(d.stdout, "%s: held (--no-push): push of the commit and %s, %d hook(s)\n", top, tag, len(hooks))
	} else if code == exitcode.Success && len(hooks) > 0 {
		printReleaseHooksDry(top, hooks, d)
	}
	return code
}

// resumeAtHooks reruns the hooks of a release whose commit is pushed: tagOut skips straight to them,
// otherwise the pushed commit is tagged and the tag pushed first.
func resumeAtHooks(ctx context.Context, top, landTarget, def, remote, tag, ver, sha string, tagOut bool, hooks, paths []string, dry bool, d landDeps) exitcode.Code {
	if dry {
		if tagOut {
			fmt.Fprintf(d.stdout, "%s: tag %s is out; would resume at the hooks\n", top, tag)
		} else {
			fmt.Fprintf(d.stdout, "%s: chore(release): %s is pushed at %s with no tag; would tag it and push the tag\n", top, tag, sha)
		}
		printReleaseHooksDry(top, hooks, d)
		return exitcode.Success
	}
	if tagOut {
		return runReleaseHooks(ctx, top, landTarget, remote, tag, ver, sha, hooks, d)
	}
	if out, err := createReleaseTag(top, tag, sha, paths, d); err != nil {
		fmt.Fprintln(d.stderr, summaryRed(top, out))
		return exitcode.GitFailure
	}
	return pushTagAndInstall(ctx, top, landTarget, def, tag, ver, sha, hooks, d)
}

// pushTagAndInstall pushes the local tag, installs, then runs the hooks; a failed push leaves the tag for a rerun to push.
// A failed install does not stop the hooks; it still decides the exit code when nothing worse happened.
func pushTagAndInstall(ctx context.Context, top, landTarget, def, tag, ver, sha string, hooks []string, d landDeps) exitcode.Code {
	remote := upstreamRemote(top, def, d)
	if out, err := d.git.run(top, "push", remote, "refs/tags/"+tag); err != nil {
		fmt.Fprintln(d.stderr, summaryRed(top, out))
		return exitcode.LandRed
	}
	fmt.Fprintf(d.info(), "%s: tagged %s at %s\n", top, tag, sha)
	installFailed := installOne(ctx, landTarget, d)
	if len(hooks) > 0 {
		if code := runReleaseHooks(ctx, top, landTarget, remote, tag, ver, sha, hooks, d); code != exitcode.Success {
			return code
		}
	}
	if installFailed {
		return exitcode.LandInstallFailed
	}
	return exitcode.Success
}

// releaseDryRun prints what releasing tag would do, using a scratch copy of
// the tracked files so the real worktree is never written. Lock files are left
// out of the copy so the uv and cargo refreshes find nothing to run.
func releaseDryRun(ctx context.Context, top, def, tag, major, ver string, noPush bool, paths []string, sites []releaseSite, d landDeps) exitcode.Code {
	if pendingReleaseCommit(top, tag, d) {
		fmt.Fprintln(d.stdout, top+": chore(release): "+tag+" is already committed and unpushed; would land it")
	} else {
		scratch, err := os.MkdirTemp("", "rgit-release-dry-")
		if err != nil {
			fmt.Fprintln(d.stderr, "rgit release: "+err.Error())
			return exitcode.GitFailure
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		if err := copyTrackedForDryRun(top, scratch, d); err != nil {
			fmt.Fprintln(d.stderr, "rgit release: "+err.Error())
			return exitcode.GitFailure
		}
		changed, _, err := bumpScoped(ctx, scratch, paths, sites, d, major, ver)
		if err != nil {
			fmt.Fprintln(d.stderr, "rgit release: "+err.Error())
			return exitcode.GitFailure
		}
		if len(changed) == 0 {
			if _, ok := scopeChangelog(top, paths); !ok {
				fmt.Fprintln(d.stderr, "rgit release: refused: no version site bumped and no CHANGELOG.md")
				return exitcode.LandSkipped
			}
			fmt.Fprintln(d.stdout, top+": no version site found; would tag only")
		}
		for _, c := range changed {
			fmt.Fprintln(d.stdout, top+": would bump "+c)
		}
		diff, err := d.git.run(scratch, "diff", "-U0", "--no-color", "--no-prefix")
		if err != nil {
			fmt.Fprintln(d.stderr, "rgit release: "+strings.TrimSpace(diff))
			return exitcode.GitFailure
		}
		fmt.Fprint(d.stdout, diff)
	}
	if noPush {
		fmt.Fprintf(d.stdout, "%s: would gate chore(release): %s on %s (no push)\n", top, tag, def)
		fmt.Fprintln(d.stdout, top+": would tag "+tag+" locally")
		return exitcode.Success
	}
	fmt.Fprintf(d.stdout, "%s: would land chore(release): %s on %s (gate, then push or PR by branch rules)\n", top, tag, def)
	fmt.Fprintln(d.stdout, top+": would tag "+tag)
	return exitcode.Success
}

// copyTrackedForDryRun copies repo's tracked files, minus lock files, into a
// fresh git repo at dst whose index holds them, so `git diff` shows a bump.
func copyTrackedForDryRun(repo, dst string, d landDeps) error {
	out, err := lsFilesNoGitlinks(d, repo)
	if err != nil {
		return fmt.Errorf("ls-files: %s", strings.TrimSpace(out))
	}
	for _, f := range gitx.SplitNUL([]byte(out)) {
		if strings.HasSuffix(f, ".lock") {
			continue
		}
		b, err := util.ReadFileInRoot(repo, f)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := util.InRoot(dst, func(root *os.Root) error {
			if dir := filepath.Dir(f); dir != "." {
				if err := root.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			return root.WriteFile(f, b, 0o644)
		}); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if o, err := d.git.run(dst, args...); err != nil {
			return fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(o))
		}
	}
	return nil
}

// createReleaseTag tags sha with an annotation holding the version's CHANGELOG.md
// section as committed there. The message goes through a file with whitespace-only
// cleanup, since git's default cleanup strips the "### Added" lines.
func createReleaseTag(repo, tag, sha string, paths []string, d landDeps) (string, error) {
	msg := tag
	rel, _ := scopeChangelog(repo, paths)
	if cl, err := d.git.run(repo, "show", sha+":"+rel); err == nil {
		if body := changelogSection(cl, tagVersion(tag)); body != "" {
			msg += "\n\n" + body
		}
	}
	f, err := os.CreateTemp("", "rgit-tag-*")
	if err != nil {
		return err.Error(), err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, werr := f.WriteString(msg + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr.Error(), werr
	}
	return d.git.run(repo, "tag", "-a", tag, "-F", f.Name(), "--cleanup=whitespace", sha)
}

// changelogSection is the body under the "## [ver]" heading, up to the next "## " heading, blank edges trimmed.
func changelogSection(cl, ver string) string {
	var body []string
	in := false
	for l := range strings.SplitSeq(cl, "\n") {
		switch {
		case in && strings.HasPrefix(l, "## "):
			in = false
		case strings.HasPrefix(l, "## ["+ver+"]"):
			in = true
		case in:
			body = append(body, l)
		}
	}
	return strings.TrimSpace(strings.Join(body, "\n"))
}

// unreleasedEmpty is true when cl has no Unreleased heading, or no content line (neither blank nor a heading) under it.
func unreleasedEmpty(cl string) bool {
	in := false
	for l := range strings.SplitSeq(cl, "\n") {
		if !in {
			in = reChangelog.MatchString(l)
			continue
		}
		if strings.HasPrefix(l, "## ") {
			break
		}
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
			return false
		}
	}
	return true
}

// releaseRefusal names why tag cannot be cut from repo, or "".
func releaseRefusal(repo, def, tag string, paths []string, d landDeps) string {
	if rel, ok := scopeChangelog(repo, paths); ok {
		b, _ := util.ReadFileInRoot(repo, rel)
		if cl := string(b); !strings.Contains(cl, "## ["+tagVersion(tag)+"]") && unreleasedEmpty(cl) {
			return "CHANGELOG.md has no ## [Unreleased] entries to release"
		}
	}
	if _, err := d.git.run(repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag); err == nil {
		if _, ok := resumableTag(repo, tag, d); !ok && !heldTag(repo, tag, d) && !movedTag(repo, tag, d) {
			return "tag " + tag + " exists locally, and is not on the unpushed chore(release): " + tag + " commit or after it with only dependency bumps between"
		}
	}
	if names := dirtyTracked(repo, d); len(names) > 0 {
		return dirtySkipLine(repo, names)
	}
	if cur, err := currentBranch(repo, d); err != nil || cur != def {
		return fmt.Sprintf("on %s, not %s", cur, def)
	}
	remote := upstreamRemote(repo, def, d)
	// A default branch with no upstream is released through land's first push, to the remote that names.
	first := false
	if _, err := d.git.run(repo, "rev-parse", "--verify", "-q", "@{u}"); err != nil {
		to, why := firstPushRemote(repo, def, d)
		if to == "" {
			return why
		}
		remote, first = to, true
	}
	out, err := d.git.run(repo, "ls-remote", "--tags", remote, "refs/tags/"+tag)
	if err != nil {
		return "cannot read tags on " + remote + ": " + strings.TrimSpace(out)
	}
	if strings.TrimSpace(out) != "" {
		return "tag " + tag + " exists on " + remote
	}
	if first {
		return ""
	}
	_, _ = d.git.run(repo, "fetch", "-q")
	if _, behind, err := aheadBehind(repo, d); err != nil {
		return "no upstream"
	} else if behind > 0 {
		return fmt.Sprintf("%s is behind its upstream by %d", def, behind)
	}
	return ""
}

// commitReleaseBump bumps sites and commits chore(release) unless HEAD already is
// that unpushed commit (a prior red gate).
func commitReleaseBump(ctx context.Context, top, tag, major, ver string, prepare, paths []string, sites []releaseSite, remote string, d landDeps) exitcode.Code {
	if pendingReleaseCommit(top, tag, d) {
		return exitcode.Success
	}
	changed, bumped, err := bumpScoped(ctx, top, paths, sites, d, major, ver)
	if err != nil {
		fmt.Fprintln(d.stderr, "rgit release: "+err.Error())
		return exitcode.GitFailure
	}
	if len(changed) == 0 {
		// A Go CLI versioned from git describe has no file to bump but keeps a changelog; anything else has nothing to release.
		if _, ok := scopeChangelog(top, paths); !ok {
			fmt.Fprintln(d.stderr, "rgit release: refused: no version site bumped and no CHANGELOG.md")
			return exitcode.LandSkipped
		}
		fmt.Fprintln(d.info(), top+": no version site found; tagging only")
	}
	for _, c := range changed {
		fmt.Fprintln(d.info(), top+": bumped "+c)
	}
	if len(prepare) > 0 {
		extra, ok := runReleasePrepare(ctx, top, remote, tag, ver, prepare, bumped, d)
		if !ok {
			return exitcode.LandRed
		}
		bumped = append(bumped, extra...)
	}
	args2 := []string{"commit", "-q", "--allow-empty", "-m", "chore(release): " + tag}
	if len(bumped) > 0 {
		if out, err := d.git.run(top, append([]string{"add", "-A", "--"}, bumped...)...); err != nil {
			fmt.Fprintln(d.stderr, summaryRed(top, out))
			return exitcode.GitFailure
		}
	}
	if out, err := d.git.run(top, args2...); err != nil {
		fmt.Fprintln(d.stderr, summaryRed(top, out))
		return exitcode.GitFailure
	}
	return exitcode.Success
}

// pendingReleaseCommit is true when an unpushed commit titled chore(release): tag
// exists, so a second rgit release lands it instead of making another. With no
// upstream a first push is pending (releaseRefusal passed), so all of HEAD is unpushed.
func pendingReleaseCommit(repo, tag string, d landDeps) bool {
	rng := "HEAD"
	if _, err := d.git.run(repo, "rev-parse", "--verify", "-q", "@{u}"); err == nil {
		rng = "@{u}..HEAD"
	}
	out, err := d.git.run(repo, "log", "--format=%s", rng)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.TrimSpace(line) == "chore(release): "+tag {
			return true
		}
	}
	return false
}

// resumableTag returns the commit a local tag points at when it is the pushed
// chore(release) commit for tag: only the tag push is left to do.
func resumableTag(repo, tag string, d landDeps) (string, bool) {
	sha, err := d.git.run(repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		return "", false
	}
	sha = strings.TrimSpace(sha)
	subj, err := d.git.run(repo, "log", "-1", "--format=%s", sha)
	if err != nil || strings.TrimSpace(subj) != "chore(release): "+tag {
		return "", false
	}
	if _, err := d.git.run(repo, "merge-base", "--is-ancestor", sha, "@{u}"); err != nil {
		return "", false
	}
	return sha, true
}

// heldTag is true when the local tag is on the unpushed chore(release) commit a --no-push release left.
func heldTag(repo, tag string, d landDeps) bool {
	sha, err := d.git.run(repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		return false
	}
	subj, err := d.git.run(repo, "log", "-1", "--format=%s", strings.TrimSpace(sha))
	return err == nil && strings.TrimSpace(subj) == "chore(release): "+tag && pendingReleaseCommit(repo, tag, d)
}

// depManifests are the files a dependency-bump commit may touch besides CHANGELOG.md.
var depManifests = map[string]bool{
	"go.mod": true, "go.sum": true, "package.json": true, "bun.lock": true, "bun.lockb": true,
	"package-lock.json": true, "pnpm-lock.yaml": true, "uv.lock": true, "pyproject.toml": true,
	"Cargo.toml": true, "Cargo.lock": true, "CHANGELOG.md": true,
}

// movedTag is true when the local tag sits on a descendant of the unpushed chore(release) commit
// and every commit after that one up to the tag is a dependency bump: a subject starting
// chore(deps / build(deps / deps, or a commit touching only dependency manifests and CHANGELOG.md.
func movedTag(repo, tag string, d landDeps) bool {
	tsha, err := d.git.run(repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		return false
	}
	tsha = strings.TrimSpace(tsha)
	rng := "HEAD"
	if _, err := d.git.run(repo, "rev-parse", "--verify", "-q", "@{u}"); err == nil {
		rng = "@{u}..HEAD"
	}
	out, err := d.git.run(repo, "log", "--format=%H%x09%s", rng)
	if err != nil {
		return false
	}
	rel := ""
	for line := range strings.SplitSeq(out, "\n") {
		if sha, subj, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && subj == "chore(release): "+tag {
			rel = sha
			break
		}
	}
	if rel == "" || rel == tsha {
		return false
	}
	if _, err := d.git.run(repo, "merge-base", "--is-ancestor", rel, tsha); err != nil {
		return false
	}
	if m, err := d.git.run(repo, "rev-list", "--min-parents=2", rel+".."+tsha); err != nil || strings.TrimSpace(m) != "" {
		return false
	}
	between, err := d.git.run(repo, "log", "--format=%H%x09%s", rel+".."+tsha)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(strings.TrimSpace(between), "\n") {
		sha, subj, _ := strings.Cut(line, "\t")
		if strings.HasPrefix(subj, "chore(deps") || strings.HasPrefix(subj, "build(deps") || strings.HasPrefix(subj, "deps") {
			continue
		}
		names, err := d.git.run(repo, "diff-tree", "--no-commit-id", "--name-only", "-r", "-z", sha)
		if err != nil {
			return false
		}
		for _, n := range gitx.SplitNUL([]byte(names)) {
			if !depManifests[filepath.Base(n)] {
				return false
			}
		}
	}
	return true
}

var (
	reGoVersionVar = regexp.MustCompile(`(?m)^(var\s+Version\s*(?:string\s*)?=\s*")[^"]*(")`)

	reGoVersionValue = regexp.MustCompile(`(?m)^var\s+Version\s*(?:string\s*)?=\s*"v?\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?"`)
	reGoModule       = regexp.MustCompile(`(?m)^module\s+(\S+)/v(\d+)[ \t]*$`)
	reChangelog      = regexp.MustCompile(`(?mi)^##[ \t]+\[unreleased\]`)
	reSecurityRow    = regexp.MustCompile(`(?m)^\|\s*(\d+)\.(\d+)\.x \(current\)\s*\|\s*Yes\s*\|.*$`)
	reCsprojVer      = regexp.MustCompile(`(<Version>)[^<]*(</Version>)`)
	reThunderVer     = regexp.MustCompile(`("version_number"\s*:\s*")[^"]*(")`)
	reInfoKey        = regexp.MustCompile(`^info:\s*(#.*)?$`)
	reYAMLVersion    = regexp.MustCompile(`^(\s+version:\s*)("[^"]*"|'[^']*'|[^\s#]*)(.*)$`)
	reTOMLVersion    = regexp.MustCompile(`^(\s*version\s*=\s*")[^"]*(".*)$`)
	reTOMLName       = regexp.MustCompile(`^\s*name\s*=\s*"([^"]*)"`)
)

// rewriteFile applies f to repo/rel when it exists and reports whether the content changed.
func rewriteFile(repo, rel string, f func(string) string) (bool, error) {
	b, err := util.ReadFileInRoot(repo, rel)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	out := f(string(b))
	if out == string(b) {
		return false, nil
	}
	err = util.InRoot(repo, func(root *os.Root) error {
		return root.WriteFile(rel, []byte(out), 0o644)
	})
	return true, err
}

// bumpTOMLVersion sets the first version = "..." under one of sections and returns the table's name = "..." too.
func bumpTOMLVersion(content, ver string, sections ...string) (out, name string) {
	lines := strings.Split(content, "\n")
	in, done := false, false
	for i, line := range lines {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "[") {
			in = false
			for _, s := range sections {
				in = in || t == "["+s+"]"
			}
		} else if in {
			if m := reTOMLName.FindStringSubmatch(line); m != nil && name == "" {
				name = m[1]
			}
			if !done && reTOMLVersion.MatchString(line) {
				lines[i] = reTOMLVersion.ReplaceAllString(line, "${1}"+ver+"${2}")
				done = true
			}
		}
	}
	return strings.Join(lines, "\n"), name
}

// lsFilesNoGitlinks is `git ls-files -z` minus submodule gitlinks (mode 160000), which are
// directories in the worktree and cannot be read as files. Output is NUL-separated paths.
func lsFilesNoGitlinks(d landDeps, repo string, args ...string) (string, error) {
	out, err := d.git.run(repo, append([]string{"ls-files", "-s", "-z"}, args...)...)
	if err != nil {
		return out, err
	}
	var b strings.Builder
	for _, rec := range gitx.SplitNUL([]byte(out)) {
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok || strings.HasPrefix(meta, "160000 ") {
			continue
		}
		b.WriteString(path + "\x00")
	}
	return b.String(), nil
}

// tagVersion is the X.Y.Z (or N.M) a release tag ends in, whatever its component prefix.
func tagVersion(tag string) string {
	if m := releaseTagSuffixRe.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	return strings.TrimPrefix(tag, "v")
}

var releaseTagSuffixRe = regexp.MustCompile(`v(\d+\.\d+(?:\.\d+)?)$`)

// scopeChangelog is the repo-relative CHANGELOG.md of the first of paths (nil means the root)
// that has one.
func scopeChangelog(repo string, paths []string) (string, bool) {
	for _, p := range orRoot(paths) {
		rel := filepath.ToSlash(filepath.Join(p, "CHANGELOG.md"))
		if _, err := util.ReadFileInRoot(repo, rel); err == nil {
			return rel, true
		}
	}
	return "CHANGELOG.md", false
}

func orRoot(paths []string) []string {
	if len(paths) == 0 {
		return []string{"."}
	}
	return paths
}

// bumpScoped is bumpVersionSites over each of paths (nil means the repo root), run from that
// directory so its sites and CHANGELOG.md are the ones beneath it; labels and paths come back
// repo-relative.
func bumpScoped(ctx context.Context, repo string, paths []string, sites []releaseSite, d landDeps, major, ver string) ([]string, []string, error) {
	// Sites are planned first so a missing one fails before any file is written.
	if _, err := planSites(repo, sites, ver); err != nil {
		return nil, nil, err
	}
	var changed, written []string
	for _, p := range orRoot(paths) {
		c, w, err := bumpVersionSites(ctx, filepath.Join(repo, p), d, major, ver)
		if err != nil {
			return nil, nil, err
		}
		for i := range c {
			if p != "." {
				c[i] = p + "/" + c[i]
			}
		}
		for i := range w {
			w[i] = filepath.ToSlash(filepath.Join(p, w[i]))
		}
		changed, written = append(changed, c...), append(written, w...)
	}
	labels, sp, err := applySites(repo, sites, ver)
	return append(changed, labels...), append(written, sp...), err
}

// bumpVersionSites rewrites every known version site of repo to ver and returns one label per site changed
// and the repo-relative paths it wrote, lockfiles it refreshed included.
func bumpVersionSites(ctx context.Context, repo string, d landDeps, major, ver string) ([]string, []string, error) {
	date := d.clock.Now().Format("2006-01-02")
	files, _ := lsFilesNoGitlinks(d, repo, "*.go")
	var changed, paths []string
	for _, st := range []struct {
		label, file, lock string
		edit              func(string) string
		after             func() error
	}{
		{"package.json version", "package.json", "", func(s string) string { return bumpJSONVersion(s, ver) }, nil},
		// Only a WebExtension manifest; Thunderstore manifests use version_number.
		{"manifest.json version", "manifest.json", "", func(s string) string {
			if !strings.Contains(s, `"manifest_version"`) {
				return s
			}
			return bumpJSONVersion(s, ver)
		}, nil},
		{"pyproject.toml version", "pyproject.toml", "uv.lock", func(s string) string {
			out, _ := bumpTOMLVersion(s, ver, "project", "tool.poetry")
			return out
		}, func() error { return relock(repo, "uv.lock", exec.CommandContext(ctx, "uv", "lock")) }},
		{"Cargo.toml version", "Cargo.toml", "Cargo.lock", func(s string) string {
			out, _ := bumpTOMLVersion(s, ver, "package")
			return out
		}, func() error { return cargoRelock(ctx, repo, d) }},
		{"SECURITY.md version row", "SECURITY.md", "", func(s string) string { return securityRow(s, major, ver) }, nil},
		{"CHANGELOG.md heading", "CHANGELOG.md", "", func(s string) string {
			if strings.Contains(s, "## ["+ver+"]") {
				return s
			}
			return reChangelog.ReplaceAllLiteralString(s, "## [Unreleased]\n\n## ["+ver+"] - "+date)
		}, nil},
	} {
		ok, err := rewriteFile(repo, st.file, st.edit)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", st.label, err)
		}
		if !ok {
			continue
		}
		changed = append(changed, st.label)
		paths = append(paths, st.file)
		if st.after != nil {
			if err := st.after(); err != nil {
				return nil, nil, err
			}
			if _, err := util.ReadFileInRoot(repo, st.lock); st.lock != "" && err == nil {
				paths = append(paths, st.lock)
			}
		}
	}
	dotnet, dotnetPaths, err := bumpTrackedVersionFiles(repo, ver, d)
	if err != nil {
		return nil, nil, err
	}
	changed = append(changed, dotnet...)
	paths = append(paths, dotnetPaths...)
	wails, wailsPaths, err := bumpWailsConfigs(repo, ver, d)
	if err != nil {
		return nil, nil, err
	}
	changed = append(changed, wails...)
	paths = append(paths, wailsPaths...)
	goVar, varPaths, err := bumpGoVersionVar(repo, files, ver)
	if err != nil {
		return nil, nil, err
	}
	changed = append(changed, goVar...)
	paths = append(paths, varPaths...)
	goMajor, majorPaths, err := bumpGoModuleMajor(repo, major, files)
	return append(changed, goMajor...), append(paths, majorPaths...), err
}

// bumpTrackedVersionFiles bumps <Version> in tracked *.csproj and Directory.Build.props files and
// version_number in tracked Thunderstore manifest.json files, in any directory.
func bumpTrackedVersionFiles(repo, ver string, d landDeps) ([]string, []string, error) {
	out, err := lsFilesNoGitlinks(d, repo, "--", "*.csproj", "*Directory.Build.props", "*manifest.json")
	if err != nil {
		return nil, nil, fmt.Errorf("git ls-files: %w", err)
	}
	thunder := ver
	for strings.Count(thunder, ".") < 2 {
		thunder += ".0"
	}
	var changed, paths []string
	for f := range strings.SplitSeq(out, "\x00") {
		base := filepath.Base(f)
		var re *regexp.Regexp
		var label, v string
		switch {
		case f == "" || skipVersionPath(f):
			continue
		case strings.HasSuffix(base, ".csproj") || base == "Directory.Build.props":
			re, label, v = reCsprojVer, " <Version>", ver
		case base == "manifest.json":
			re, label, v = reThunderVer, " version_number", thunder
		default:
			continue
		}
		ok, err := rewriteFile(repo, f, func(s string) string {
			loc := re.FindStringIndex(s)
			if loc == nil {
				return s
			}
			return s[:loc[0]] + re.ReplaceAllString(s[loc[0]:loc[1]], "${1}"+v+"${2}") + s[loc[1]:]
		})
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, err)
		}
		if ok {
			changed, paths = append(changed, f+label), append(paths, f)
		}
	}
	return changed, paths, nil
}

// bumpWailsConfigs bumps info.version in every tracked build/config.yml; the top-level version: is
// the Wails schema version and stays.
func bumpWailsConfigs(repo, ver string, d landDeps) ([]string, []string, error) {
	out, err := lsFilesNoGitlinks(d, repo, "--", "*build/config.yml")
	if err != nil {
		return nil, nil, fmt.Errorf("git ls-files: %w", err)
	}
	var changed, paths []string
	for f := range strings.SplitSeq(out, "\x00") {
		if f == "" || skipVersionPath(f) || (f != "build/config.yml" && !strings.HasSuffix(f, "/build/config.yml")) {
			continue
		}
		ok, err := rewriteFile(repo, f, func(s string) string { return bumpInfoVersion(s, ver) })
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, err)
		}
		if ok {
			changed, paths = append(changed, f+" info.version"), append(paths, f)
		}
	}
	return changed, paths, nil
}

// bumpInfoVersion sets the version: key directly under the top-level info: mapping, keeping its
// quotes and trailing comment.
func bumpInfoVersion(s, ver string) string {
	lines := strings.Split(s, "\n")
	in, indent := false, -1
	for i, line := range lines {
		t := strings.TrimSpace(line)
		switch {
		case reInfoKey.MatchString(line):
			in, indent = true, -1
		case !in || t == "" || strings.HasPrefix(t, "#"):
		case line[0] != ' ' && line[0] != '\t':
			in = false
		default:
			d := len(line) - len(strings.TrimLeft(line, " \t"))
			if indent < 0 {
				indent = d
			}
			if m := reYAMLVersion.FindStringSubmatch(line); m != nil && d == indent {
				q := ""
				if m[2] != "" && (m[2][0] == '"' || m[2][0] == '\'') {
					q = m[2][:1]
				}
				lines[i] = m[1] + q + ver + q + m[3]
				return strings.Join(lines, "\n")
			}
		}
	}
	return s
}

// skipVersionPath is true under vendor/, testdata/, third_party/, bin/ and obj/.
func skipVersionPath(f string) bool {
	if skipReleaseGoPath(f) {
		return true
	}
	for p := range strings.SplitSeq(f, "/") {
		if p == "bin" || p == "obj" {
			return true
		}
	}
	return false
}

// bumpJSONVersion sets the top-level "version" string of s.
func bumpJSONVersion(s, ver string) string {
	lo, hi := jsonStringSpan(s, []string{"version"})
	if lo < 0 {
		return s
	}
	return s[:lo] + ver + s[hi:]
}

// securityRow inserts the new series' "(current)" row and demotes the old one.
func securityRow(s, major, ver string) string {
	loc := reSecurityRow.FindStringIndex(s)
	if loc == nil {
		return s
	}
	oldRow := s[loc[0]:loc[1]]
	series := major + "." + strings.Split(ver, ".")[1] + ".x"
	if strings.Contains(oldRow, series+" (current)") {
		return s
	}
	return s[:loc[0]] + "| " + series + " (current) | Yes |\n" + strings.Replace(oldRow, " (current)", "", 1) + s[loc[1]:]
}

// relock runs the lockfile refresh cmd in repo when lock exists there; a failure is an error, since the lockfile would be stale.
func relock(repo, lock string, cmd *exec.Cmd) error {
	if _, err := util.ReadFileInRoot(repo, lock); err == nil {
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", strings.Join(cmd.Args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// cargoRelock refreshes Cargo.lock offline; a failure only warns because the gate fixes the lockfile.
func cargoRelock(ctx context.Context, repo string, d landDeps) error {
	b, err := util.ReadFileInRoot(repo, "Cargo.toml")
	if err != nil {
		return err
	}
	_, crate := bumpTOMLVersion(string(b), "", "package")
	if crate == "" {
		return nil
	}
	if err := relock(repo, "Cargo.lock", exec.CommandContext(ctx, "cargo", "update", "-p", crate, "--offline")); err != nil { //nolint:gosec // crate is the name from the repo own Cargo.toml
		fmt.Fprintf(d.stderr, "rgit release: %v; the gate must fix Cargo.lock\n", err)
	}
	return nil
}

// bumpGoModuleMajor rewrites a module path ending /vN to /vM when the release major M is higher, in go.mod and every tracked .go file.
func bumpGoModuleMajor(repo, major, goFiles string) ([]string, []string, error) {
	b, err := util.ReadFileInRoot(repo, "go.mod")
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	m := reGoModule.FindStringSubmatch(string(b))
	if m == nil {
		return nil, nil, nil
	}
	cur, _ := strconv.Atoi(m[2])
	want, _ := strconv.Atoi(major)
	if cur >= want {
		return nil, nil, nil
	}
	oldPath, newPath := m[1]+"/v"+m[2], m[1]+"/v"+major
	re := regexp.MustCompile(regexp.QuoteMeta(oldPath) + `\b`)
	swap := func(s string) string { return re.ReplaceAllLiteralString(s, newPath) }
	var changed []string
	files := []string{"go.mod"}
	files = append(files, gitx.SplitNUL([]byte(goFiles))...)
	var wrote []string
	for _, f := range files {
		if skipReleaseGoPath(f) {
			continue
		}
		ok, err := rewriteFile(repo, f, swap)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			wrote = append(wrote, f)
		}
	}
	n := len(wrote)
	if n > 0 {
		changed = append(changed, fmt.Sprintf("module path %s -> %s (%d files)", oldPath, newPath, n))
	}
	return changed, wrote, nil
}

func bumpGoVersionVar(repo, files, ver string) ([]string, []string, error) {
	var goVersion []string
	for _, f := range gitx.SplitNUL([]byte(files)) {
		if skipReleaseGoPath(f) {
			continue
		}
		b, err := util.ReadFileInRoot(repo, f)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, err)
		}
		if reGoVersionValue.Match(b) {
			goVersion = append(goVersion, f)
		}
	}
	if len(goVersion) > 1 {
		return nil, nil, fmt.Errorf("multiple Go var Version files: %s", strings.Join(goVersion, ", "))
	}
	if len(goVersion) == 0 {
		return nil, nil, nil
	}
	f := goVersion[0]
	ok, err := rewriteFile(repo, f, func(s string) string { return reGoVersionVar.ReplaceAllString(s, "${1}"+ver+"${2}") })
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", f, err)
	}
	if !ok {
		return nil, nil, nil
	}
	return []string{f + " var Version"}, []string{f}, nil
}

// skipReleaseGoPath is true for vendored, fixture and third-party trees that
// are not this repo's version site.
func skipReleaseGoPath(f string) bool {
	for p := range strings.SplitSeq(f, "/") {
		if p == "vendor" || p == "testdata" || p == "third_party" {
			return true
		}
	}
	return false
}
