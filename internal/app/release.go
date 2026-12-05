package app

import (
	"bufio"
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
)

const releaseUsageLine = "usage: rgit release vX.Y.Z [--repo PATH]"

const releaseHelp = releaseUsageLine + `

Cut one version: bump every version site to X.Y.Z, commit "chore(release): vX.Y.Z",
land it (gate, then push; stops if red), tag vX.Y.Z on the pushed commit, push the
tag, then make install as land --install does.

Refused before anything changes: the tag exists locally or on the remote, tracked
files are dirty, the default branch is behind its upstream, or HEAD is not the
default branch. A land that goes to a PR instead of a direct push stops before the
tag: tag after it merges.

Version sites bumped when present (each printed; "no version site found" if none):
  package.json "version"; pyproject.toml [project]/[tool.poetry] version (then uv lock
  when uv.lock exists); Cargo.toml [package] version (then cargo update -p NAME, offline,
  when Cargo.lock exists); a tracked Go file's var Version = "..."; build/config.yml
  version:; the "| X.Y.x (current) | Yes |" row of SECURITY.md (a new row is inserted
  and the old one loses "(current)"); CHANGELOG.md "## [Unreleased]" (a dated
  "## [X.Y.Z]" heading goes under a fresh one). A Go module whose path ends in /vN
  and whose new major is higher is rewritten to /vM in go.mod and every tracked .go
  file. Go CLIs versioned from git describe need no file.

Flags:
  --repo PATH  repository to release (default: the current directory)
  -h, --help   show this help and exit

Full reference: docs/USAGE.md
`

var releaseTagRe = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)$`)

func runRelease(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	return runReleaseWith(ctx, dir, args, defaultLandDeps(ctx, stdout, stderr))
}

func runReleaseWith(ctx context.Context, dir string, args []string, d landDeps) exitcode.Code {
	usage := func(msg string) exitcode.Code {
		fmt.Fprintln(d.stderr, "rgit release: "+msg)
		fmt.Fprintln(d.stderr, releaseUsageLine)
		return exitcode.InvalidUsage
	}
	tag, repo := "", dir
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--help" || a == "-h":
			fmt.Fprint(d.stdout, releaseHelp)
			return exitcode.Success
		case a == "--repo":
			if i+1 >= len(args) {
				return usage("--repo needs a directory")
			}
			i++
			repo = args[i] //nolint:gosec // bounds checked above
			if dir != "" && !filepath.IsAbs(repo) {
				repo = filepath.Join(dir, repo)
			}
		case strings.HasPrefix(a, "-"):
			return usage("unknown argument: " + a)
		case tag != "":
			return usage("one version only")
		default:
			tag = a
		}
	}
	m := releaseTagRe.FindStringSubmatch(tag)
	if m == nil {
		return usage("version must look like vX.Y.Z")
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
	def, ok := defaultBranchChecked(top, d)
	if !ok {
		fmt.Fprintln(d.stderr, "rgit release: cannot determine default branch")
		return exitcode.LandSkipped
	}
	if why := releaseRefusal(top, def, tag, d); why != "" {
		fmt.Fprintln(d.stderr, "rgit release: refused: "+why)
		return exitcode.LandSkipped
	}

	changed, err := bumpVersionSites(ctx, top, d, m[1], ver)
	if err != nil {
		fmt.Fprintln(d.stderr, "rgit release: "+err.Error())
		return exitcode.GitFailure
	}
	if len(changed) == 0 {
		fmt.Fprintln(d.info(), top+": no version site found; tagging only")
	}
	for _, c := range changed {
		fmt.Fprintln(d.info(), top+": bumped "+c)
	}
	args2 := []string{"commit", "-q", "--allow-empty", "-m", "chore(release): " + tag}
	_, _ = d.git.run(top, "add", "-u")
	if out, err := d.git.run(top, args2...); err != nil {
		fmt.Fprintln(d.stderr, summaryRed(top, out))
		return exitcode.GitFailure
	}

	res := landOne(top, d)
	printLandResults([]landResult{res}, false, d)
	if res.Kind == landRed {
		return exitcode.LandRed
	}
	if res.Kind != landPushed {
		fmt.Fprintln(d.stderr, "rgit release: not pushed directly; tag "+tag+" after it merges")
		return exitcode.LandSkipped
	}

	remote := upstreamRemote(top, def, d)
	if out, err := d.git.run(top, "tag", "-a", tag, "-m", tag, res.SHA); err != nil {
		fmt.Fprintln(d.stderr, summaryRed(top, out))
		return exitcode.GitFailure
	}
	if out, err := d.git.run(top, "push", remote, "refs/tags/"+tag); err != nil {
		fmt.Fprintln(d.stderr, summaryRed(top, out))
		return exitcode.LandRed
	}
	fmt.Fprintf(d.info(), "%s: tagged %s at %s\n", top, tag, res.SHA)
	if installOne(ctx, top, d) {
		return exitcode.LandInstallFailed
	}
	return exitcode.Success
}

// releaseRefusal names why tag cannot be cut from repo, or "".
func releaseRefusal(repo, def, tag string, d landDeps) string {
	if _, err := d.git.run(repo, "rev-parse", "-q", "--verify", "refs/tags/"+tag); err == nil {
		return "tag " + tag + " exists locally"
	}
	if dirtyTracked(repo, d) {
		return dirtySkipLine(repo, d)
	}
	if cur, err := currentBranch(repo, d); err != nil || cur != def {
		return fmt.Sprintf("on %s, not %s", cur, def)
	}
	remote := upstreamRemote(repo, def, d)
	out, err := d.git.run(repo, "ls-remote", "--tags", remote, "refs/tags/"+tag)
	if err != nil {
		return "cannot read tags on " + remote + ": " + strings.TrimSpace(out)
	}
	if strings.TrimSpace(out) != "" {
		return "tag " + tag + " exists on " + remote
	}
	_, _ = d.git.run(repo, "fetch", "-q")
	if _, behind, err := aheadBehind(repo, d); err != nil {
		return "no upstream"
	} else if behind > 0 {
		return fmt.Sprintf("%s is behind its upstream by %d", def, behind)
	}
	return ""
}

var (
	reGoVersionVar = regexp.MustCompile(`(?m)^(var\s+Version\s*(?:string\s*)?=\s*")[^"]*(")`)
	reGoModule     = regexp.MustCompile(`(?m)^module\s+(\S+)/v(\d+)[ \t]*$`)
	reChangelog    = regexp.MustCompile(`(?m)^## \[Unreleased\][ \t]*$`)
	reSecurityRow  = regexp.MustCompile(`(?m)^\|\s*(\d+)\.(\d+)\.x \(current\)\s*\|\s*Yes\s*\|.*$`)
	rePackageJSON  = regexp.MustCompile(`("version"\s*:\s*")[^"]*(")`)
	reConfigYML    = regexp.MustCompile(`(?m)^version:.*$`)
	reTOMLVersion  = regexp.MustCompile(`^(\s*version\s*=\s*")[^"]*(".*)$`)
	reTOMLName     = regexp.MustCompile(`^\s*name\s*=\s*"([^"]*)"`)
)

// rewriteFile applies f to repo/rel when it exists and reports whether the content changed.
func rewriteFile(repo, rel string, f func(string) string) (bool, error) {
	p := filepath.Join(repo, rel)
	b, err := os.ReadFile(p) //nolint:gosec // path is a fixed name under the repo being released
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
	return true, os.WriteFile(p, []byte(out), 0o644) //nolint:gosec // the repo's own tracked file
}

// bumpTOMLVersion sets the first version = "..." under one of sections and returns the table's name = "..." too.
func bumpTOMLVersion(content, ver string, sections ...string) (out, name string) {
	var lines []string
	in, done := false, false
	sc := bufio.NewScanner(strings.NewReader(content))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		line := sc.Text()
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
				line = reTOMLVersion.ReplaceAllString(line, "${1}"+ver+"${2}")
				done = true
			}
		}
		lines = append(lines, line)
	}
	out = strings.Join(lines, "\n")
	if strings.HasSuffix(content, "\n") {
		out += "\n"
	}
	return out, name
}

// bumpVersionSites rewrites every known version site of repo to ver and returns one label per site changed.
func bumpVersionSites(ctx context.Context, repo string, d landDeps, major, ver string) ([]string, error) {
	date := d.clock.Now().Format("2006-01-02")
	files, _ := d.git.run(repo, "ls-files", "-z", "*.go")
	var changed []string
	for _, st := range []struct {
		label, file string
		edit        func(string) string
		after       func() error
	}{
		{"package.json version", "package.json", func(s string) string {
			loc := rePackageJSON.FindStringIndex(s)
			if loc == nil {
				return s
			}
			return s[:loc[0]] + rePackageJSON.ReplaceAllString(s[loc[0]:loc[1]], "${1}"+ver+"${2}") + s[loc[1]:]
		}, nil},
		{"pyproject.toml version", "pyproject.toml", func(s string) string {
			out, _ := bumpTOMLVersion(s, ver, "project", "tool.poetry")
			return out
		}, func() error { return runIfPresent(ctx, repo, "uv.lock", "uv", "lock") }},
		{"Cargo.toml version", "Cargo.toml", func(s string) string {
			out, _ := bumpTOMLVersion(s, ver, "package")
			return out
		}, func() error { return cargoRelock(ctx, repo, d) }},
		{"build/config.yml version", "build/config.yml", func(s string) string {
			loc := reConfigYML.FindStringIndex(s)
			if loc == nil {
				return s
			}
			return s[:loc[0]] + "version: " + ver + s[loc[1]:]
		}, nil},
		{"SECURITY.md version row", "SECURITY.md", func(s string) string { return securityRow(s, major, ver) }, nil},
		{"CHANGELOG.md heading", "CHANGELOG.md", func(s string) string {
			if strings.Contains(s, "## ["+ver+"]") {
				return s
			}
			return reChangelog.ReplaceAllLiteralString(s, "## [Unreleased]\n\n## ["+ver+"] - "+date)
		}, nil},
	} {
		ok, err := rewriteFile(repo, st.file, st.edit)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", st.label, err)
		}
		if !ok {
			continue
		}
		changed = append(changed, st.label)
		if st.after != nil {
			if err := st.after(); err != nil {
				return nil, err
			}
		}
	}
	for f := range strings.SplitSeq(files, "\x00") {
		if f == "" {
			continue
		}
		ok, err := rewriteFile(repo, f, func(s string) string { return reGoVersionVar.ReplaceAllString(s, "${1}"+ver+"${2}") })
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if ok {
			changed = append(changed, f+" var Version")
		}
	}
	goMajor, err := bumpGoModuleMajor(repo, major, files)
	return append(changed, goMajor...), err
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

// runIfPresent runs name args in repo when lock exists there; a failure is an error, since the lockfile would be stale.
func runIfPresent(ctx context.Context, repo, lock, name string, args ...string) error {
	if !fileExists(filepath.Join(repo, lock)) {
		return nil
	}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // callers pass fixed tool names
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// cargoRelock refreshes Cargo.lock offline; a failure only warns because the gate fixes the lockfile.
func cargoRelock(ctx context.Context, repo string, d landDeps) error {
	b, err := os.ReadFile(filepath.Join(repo, "Cargo.toml")) //nolint:gosec // fixed name under the repo being released
	if err != nil {
		return err
	}
	_, crate := bumpTOMLVersion(string(b), "", "package")
	if crate == "" {
		return nil
	}
	if err := runIfPresent(ctx, repo, "Cargo.lock", "cargo", "update", "-p", crate, "--offline"); err != nil {
		fmt.Fprintf(d.stderr, "rgit release: %v; the gate must fix Cargo.lock\n", err)
	}
	return nil
}

// bumpGoModuleMajor rewrites a module path ending /vN to /vM when the release major M is higher, in go.mod and every tracked .go file.
func bumpGoModuleMajor(repo, major, goFiles string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(repo, "go.mod")) //nolint:gosec // fixed name under the repo being released
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := reGoModule.FindStringSubmatch(string(b))
	if m == nil {
		return nil, nil
	}
	if cur, _ := strconv.Atoi(m[2]); cur >= mustAtoi(major) {
		return nil, nil
	}
	oldPath, newPath := m[1]+"/v"+m[2], m[1]+"/v"+major
	re := regexp.MustCompile(regexp.QuoteMeta(oldPath) + `\b`)
	swap := func(s string) string { return re.ReplaceAllLiteralString(s, newPath) }
	var changed []string
	files := []string{"go.mod"}
	for f := range strings.SplitSeq(goFiles, "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	n := 0
	for _, f := range files {
		ok, err := rewriteFile(repo, f, swap)
		if err != nil {
			return nil, err
		}
		if ok {
			n++
		}
	}
	if n > 0 {
		changed = append(changed, fmt.Sprintf("module path %s -> %s (%d files)", oldPath, newPath, n))
	}
	return changed, nil
}

func mustAtoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func fileExists(p string) bool {
	_, err := os.Stat(p) //nolint:gosec // path is under the repo being released
	return err == nil
}
