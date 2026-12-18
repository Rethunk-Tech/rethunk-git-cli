// Package cli implements argument classification shared by four of rgit's
// subcommands -- diff, commit, blame, and log (the latter two via
// internal/app/shared.go's resolveAnchorExtent) -- the six-rule precedence
// table from docs/USAGE.md § Argument shape that decides whether a
// positional is a pathspec, a revision, or a symbol anchor.
package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

// Kind is the classification a positional argument resolved to.
type Kind int

const (
	// KindPathspec is handed to git verbatim: a plain existing path, a
	// leading-colon pathspec magic form, or anything after "--".
	KindPathspec Kind = iota
	// KindRevision is a bare revision (branch, tag, SHA, range) rule 3
	// verified via git rev-parse --verify. diff-only.
	KindRevision
	// KindRevPath is a "rev:path" blob reference, rule 3's other outcome.
	// diff-only.
	KindRevPath
	// KindAnchor is a FILE:NAME symbol anchor, rule 5.
	KindAnchor
)

// RevPath is a "rev:path" blob reference, e.g. "HEAD~1:auth.go".
type RevPath struct {
	Rev  string
	Path string
}

// Anchor is a FILE:NAME symbol anchor.
type Anchor struct {
	File string
	Name string
}

// Classification is the result of applying the six-rule table to one
// positional argument.
type Classification struct {
	Kind     Kind
	Pathspec string
	Revision string
	RevPath  RevPath
	Anchor   Anchor
}

// UnresolvedArgError is rule 6: none of the applicable rules matched.
// Tried lists every rule considered, in the order checked, so the caller
// sees why rather than a bare "invalid argument". "Considered" rather than
// "attempted" on purpose: rule 2, for instance, is ruled out by a leading-
// colon prefix check on a, not by actually resolving it as a pathspec and
// finding it wanting.
type UnresolvedArgError struct {
	Arg   string
	Tried []string
}

func (e *UnresolvedArgError) Error() string {
	msg := fmt.Sprintf("cannot classify %q: rules considered: %s", e.Arg, strings.Join(e.Tried, "; "))
	if strings.ContainsAny(e.Arg, "*?[") {
		msg += "; the wildcard matches no tracked path (':(glob)PATTERN' or --file take a pattern as is)"
	}
	return msg
}

// ClassifyArgs applies docs/USAGE.md's six-rule precedence table to args,
// in order, exactly as documented:
//
//  1. Everything after the first "--" is a pathspec, always.
//  2. A token starting with ":" is git pathspec magic, passed through
//     verbatim.
//  3. (diff only, gated by allowRevisions) A token git's own rev-parse
//     resolves is a revision, a rev:path blob reference, or a range.
//  4. A token naming a path that exists in the worktree, index, or at HEAD is a
//     pathspec.
//  5. A token that splits at its last ":" into an existing path and a
//     name is a symbol anchor.
//  6. Otherwise, an *UnresolvedArgError listing every rule considered.
func ClassifyArgs(ctx context.Context, args []string, allowRevisions bool, paths *GitPathChecker, revs GitRevisionResolver) ([]Classification, error) {
	var candidates []string
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, ":") {
			candidates = append(candidates, a)
		}
	}
	if allowRevisions {
		if revs.Memo == nil {
			revs.Memo = make(map[string]bool)
		}
		if err := revs.batch(ctx, paths.Root, candidates); err != nil {
			return nil, err
		}
	}
	paths.prefetch(ctx, candidates)
	out := make([]Classification, 0, len(args))
	seenDoubleDash := false
	for _, a := range args {
		if !seenDoubleDash && a == "--" {
			seenDoubleDash = true
			continue
		}
		if seenDoubleDash {
			out = append(out, Classification{Kind: KindPathspec, Pathspec: a})
			continue
		}
		c, err := classifyOne(ctx, a, allowRevisions, paths, revs)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func classifyOne(ctx context.Context, a string, allowRevisions bool, paths *GitPathChecker, revs GitRevisionResolver) (Classification, error) {
	var tried []string

	// Rule 2. All git pathspec magic is leading-colon, so this alone
	// disambiguates it from an interior-colon symbol anchor; no escaping
	// is ever needed.
	if strings.HasPrefix(a, ":") {
		return Classification{Kind: KindPathspec, Pathspec: a}, nil
	}
	tried = append(tried, "pathspec magic (leading ':')")

	// Rule 3, diff only. Checked before the existing-path test so that
	// "HEAD~1:f.go" resolves as a blob reference rather than failing the
	// path-existence check and falling through to rule 5.
	if allowRevisions {
		ok, err := revs.ResolvesAsRevision(ctx, a)
		if err != nil {
			return Classification{}, err
		}
		if ok {
			if rev, path, hasColon := strings.Cut(a, ":"); hasColon {
				return Classification{Kind: KindRevPath, RevPath: RevPath{Rev: rev, Path: path}}, nil
			}
			return Classification{Kind: KindRevision, Revision: a}, nil
		}
		tried = append(tried, "revision or rev:path (git rev-parse --verify)")
	}

	// Rule 4. An existing-path check beats a colon-split so that a
	// tracked file like "src/notes:draft.md" is claimed here rather than
	// being split into a bogus anchor by rule 5.
	exists, err := paths.ExistsInWorktreeOrHEAD(ctx, a)
	if err != nil {
		return Classification{}, err
	}
	if exists {
		return Classification{Kind: KindPathspec, Pathspec: a}, nil
	}
	// A wildcard names no single path, but git commit --only takes it as one pathspec,
	// so it classifies as a pathspec when it selects something tracked.
	if strings.ContainsAny(a, "*?[") {
		matched, err := paths.Repo.LsFilesTracked(ctx, "--", PrefixPath(paths.Prefix, a))
		if err != nil {
			return Classification{}, err
		}
		if len(matched) > 0 {
			return Classification{Kind: KindPathspec, Pathspec: a}, nil
		}
	}
	tried = append(tried, "existing path (worktree, index, or HEAD)")

	// Rule 5. Try each colon from the LAST leftwards, taking the first
	// whose left side is a path that exists. Starting at the last keeps a
	// path that itself contains a colon (having already failed rule 4
	// whole) splitting as a plain colon path does: that candidate is tested
	// first, so nothing that resolves as a whole path resolves differently.
	//
	// Continuing leftwards is what makes a name containing a colon
	// reachable at all. A CSS anchor routinely carries one -- "a:hover",
	// "*::before", "@media (max-width: 600px)" -- and stopping at the last
	// colon split "s.css:a:hover" into the path "s.css:a", which exists
	// nowhere, so rgit refused anchors its own `symbols` had just printed.
	// Measured before this changed: 462 of 3054 anchors across 36 of 59
	// stylesheets could not be named back.
	for idx := strings.LastIndexByte(a, ':'); idx > 0; idx = strings.LastIndexByte(a[:idx], ':') {
		if idx >= len(a)-1 {
			continue
		}
		file, name := a[:idx], a[idx+1:]
		fileExists, ferr := paths.ExistsInWorktreeOrHEAD(ctx, file)
		if ferr != nil {
			return Classification{}, ferr
		}
		if fileExists {
			return Classification{Kind: KindAnchor, Anchor: Anchor{File: file, Name: name}}, nil
		}
	}
	tried = append(tried, "symbol anchor (existing path + name after a ':')")

	// Rule 6.
	return Classification{}, &UnresolvedArgError{Arg: a, Tried: tried}
}

// PrefixPath rebases a caller-supplied path onto the repository root.
// git resolves a pathspec relative to the current directory, so `a.go`
// typed in pkg/deep means pkg/deep/a.go; rgit works in root-relative
// paths internally, and every path a caller names goes through here.
//
// Leading-colon pathspec magic is exempt: git already defines those as
// root-relative (`:/`, `:(top)`), and their interior is not a plain path
// to join onto anything.
func PrefixPath(prefix, path string) string {
	if path == "" || strings.HasPrefix(path, ":") {
		return path
	}
	return filepath.Join(prefix, path)
}

// RootRelative maps a caller path onto root. An absolute path is taken
// relative to the real (symlink-resolved) root; one outside root is the
// same escape PrefixPath plus checkPathEscape would refuse for a climb.
func RootRelative(root, prefix, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return PrefixPath(prefix, path), nil
	}
	evalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		evalRoot = root
	}
	evalPath := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		evalPath = resolved
	}
	rel, err := filepath.Rel(evalRoot, evalPath)
	if err != nil || EscapesRoot(rel) {
		return "", fmt.Errorf("path %q escapes the repository root", path)
	}
	return rel, nil
}

// EscapesRoot reports whether a filepath.Rel result climbs above the root
// it was taken against. Rel itself is not here: callers keep their own
// EvalSymlinks and error wrapping.
func EscapesRoot(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// GitPathChecker answers rule 4 and rule 5's "exists in the worktree, index, or
// at HEAD" test: worktree existence via the filesystem, index existence via
// gitx, and HEAD existence via gitx. Prefix is the current directory relative
// to Root (gitx.Repo.ShowPrefix), so rules 4 and 5 test the same path git would.
type GitPathChecker struct {
	Root   string
	Prefix string
	Repo   *gitx.Repo

	// ExtraRevs are more revisions whose trees count as places the path may
	// exist. show, blame, and log --source set the revision they read from;
	// diff sets the ends of its range: that is the only place a path's FILE
	// half can still be found once a later commit deleted it, and without it
	// reading a deleted file at an old revision was refused as
	// unclassifiable rather than resolved.
	ExtraRevs []string

	// asked remembers git's answer per path and ExtraRevs: a checker lives
	// for one command's classification, which never changes the index or a
	// tree, and callers classify the same token more than once.
	asked   map[string]bool
	askedMu sync.Mutex
}

func (c *GitPathChecker) prefetch(ctx context.Context, args []string) {
	rels, specs := c.prefetchCandidates(args)
	if len(specs) == 0 {
		return
	}
	ignoreCase, err := c.Repo.IgnoreCase(ctx)
	if err != nil {
		return
	}
	tracked, err := c.prefetchTracked(ctx, rels, specs, ignoreCase)
	if err != nil {
		return
	}
	trees, ok := c.prefetchTrees(ctx, specs, ignoreCase)
	if !ok {
		return
	}
	c.askedMu.Lock()
	defer c.askedMu.Unlock()
	if c.asked == nil {
		c.asked = make(map[string]bool)
	}
	for _, rel := range rels {
		match := rel
		if ignoreCase {
			match = foldASCII(rel)
		}
		found := false
		for _, path := range tracked {
			if ignoreCase {
				path = foldASCII(path)
			}
			if path == match || strings.HasPrefix(path, strings.TrimSuffix(match, "/")+"/") {
				found = true
				break
			}
		}
		for _, path := range trees {
			if path == rel || strings.HasPrefix(path, strings.TrimSuffix(rel, "/")+"/") {
				found = true
				break
			}
		}
		c.asked[rel+"\x00"+strings.Join(c.ExtraRevs, "\x00")] = found
	}
}

// prefetchCandidates lists every colon-prefix of args that is missing from the worktree and not
// yet answered, as root-relative paths and their literal pathspecs.
func (c *GitPathChecker) prefetchCandidates(args []string) (rels, specs []string) {
	for _, arg := range args {
		for p := arg; p != ""; {
			rel, err := RootRelative(c.Root, c.Prefix, p)
			if err == nil {
				_, statErr := os.Lstat(filepath.Join(c.Root, rel))
				c.askedMu.Lock()
				_, cached := c.asked[rel+"\x00"+strings.Join(c.ExtraRevs, "\x00")]
				c.askedMu.Unlock()
				if os.IsNotExist(statErr) && !cached {
					rels = append(rels, rel)
					specs = append(specs, ":(literal)"+rel)
				}
			}
			i := strings.LastIndexByte(p, ':')
			if i <= 0 {
				break
			}
			p = p[:i]
		}
	}
	return rels, specs
}

// prefetchTracked lists the index entries (plus HEAD's when case matters) under the candidates.
func (c *GitPathChecker) prefetchTracked(ctx context.Context, rels, specs []string, ignoreCase bool) ([]string, error) {
	indexSpecs := specs
	lsArgs := []string{"--with-tree=HEAD", "--"}
	if ignoreCase {
		indexSpecs = make([]string, len(rels))
		for i, rel := range rels {
			indexSpecs[i] = ":(literal,icase)" + rel
		}
		lsArgs = []string{"--"}
	}
	tracked, err := c.Repo.LsFilesTracked(ctx, append(lsArgs, indexSpecs...)...)
	if err != nil && !ignoreCase {
		_, headExists, verifyErr := c.Repo.RevParseVerify(ctx, "HEAD")
		if verifyErr == nil && !headExists {
			tracked, err = c.Repo.LsFilesTracked(ctx, append([]string{"--"}, indexSpecs...)...)
		}
	}
	return tracked, err
}

// prefetchTrees lists the tree paths under the candidates in ExtraRevs, and in HEAD when the
// index listing was case-folded and so skipped HEAD. ok is false when a lookup failed.
func (c *GitPathChecker) prefetchTrees(ctx context.Context, specs []string, ignoreCase bool) (trees []string, ok bool) {
	revs := c.ExtraRevs
	if ignoreCase {
		revs = append([]string{"HEAD"}, revs...)
	}
	for _, rev := range revs {
		if rev == "" || (rev == "HEAD" && !ignoreCase) {
			continue
		}
		cmd := gitx.Command(ctx, append([]string{"ls-tree", "-r", "-t", "--name-only", "-z", rev, "--"}, specs...)...)
		cmd.Dir = c.Root
		out, err := cmd.Output()
		if err != nil {
			if rev == "HEAD" {
				_, exists, verifyErr := c.Repo.RevParseVerify(ctx, "HEAD")
				if verifyErr == nil && !exists {
					continue
				}
			}
			return nil, false
		}
		trees = append(trees, strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")...)
	}
	return trees, true
}

// foldASCII lowercases ASCII letters only, as git's core.ignorecase comparison does.
func foldASCII(s string) string {
	b := []byte(s)
	for i, ch := range b {
		if ch >= 'A' && ch <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func (c *GitPathChecker) ExistsInWorktreeOrHEAD(ctx context.Context, path string) (bool, error) {
	rel, err := RootRelative(c.Root, c.Prefix, path)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(filepath.Join(c.Root, rel)); err == nil {
		return true, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}

	key := rel + "\x00" + strings.Join(c.ExtraRevs, "\x00")
	c.askedMu.Lock()
	exists, ok := c.asked[key]
	c.askedMu.Unlock()
	if ok {
		return exists, nil
	}
	exists, err = c.existsInGit(ctx, rel)
	if err != nil {
		return false, err
	}
	c.askedMu.Lock()
	if c.asked == nil {
		c.asked = map[string]bool{}
	}
	c.asked[key] = exists
	c.askedMu.Unlock()
	return exists, nil
}

// existsInGit is ExistsInWorktreeOrHEAD past the worktree: the index, HEAD,
// then ExtraRevs.
func (c *GitPathChecker) existsInGit(ctx context.Context, rel string) (bool, error) {
	// Only this path is asked of the index: listing every tracked path to
	// rule out one colon-bearing name costs memory and time with the tree.
	ignoreCase, err := c.Repo.IgnoreCase(ctx)
	if err != nil {
		return false, err
	}
	magic := ":(literal)"
	if ignoreCase {
		magic = ":(literal,icase)"
	}
	// One listing answers for the index and HEAD together. It fails on an
	// unborn HEAD, and under core.ignorecase it would fold HEAD's names too,
	// which the separate tree lookup never did: both keep the pair.
	var tracked []string
	withTree := !ignoreCase
	if withTree {
		tracked, err = c.Repo.LsFilesTracked(ctx, "--with-tree=HEAD", "--", magic+rel)
		withTree = err == nil
	}
	if !withTree {
		tracked, err = c.Repo.LsFilesTracked(ctx, "--", magic+rel)
		if err != nil {
			return false, err
		}
	}
	if len(tracked) > 0 {
		return true, nil
	}

	if !withTree {
		_, found, err := c.Repo.LsTreeTolerant(ctx, "HEAD", rel)
		if err != nil {
			return false, err
		}
		if found {
			return true, nil
		}
	}
	for _, rev := range c.ExtraRevs {
		if rev == "" || rev == "HEAD" {
			continue
		}
		_, found, err := c.Repo.LsTreeTolerant(ctx, rev, rel)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// GitRevisionResolver answers rule 3 via git rev-parse --verify. A single call
// also covers rev:path blob references, since git's own rev-parse syntax
// accepts that form.
type GitRevisionResolver struct {
	Repo *gitx.Repo

	// Memo, when set, remembers each token's answer, for a caller that asks
	// about the same token before and during classification. It is not safe
	// for concurrent use.
	Memo map[string]bool
}

func (r GitRevisionResolver) batch(ctx context.Context, root string, tokens []string) error {
	var pending []string
	for _, token := range tokens {
		fullHex := len(token) == 40 || len(token) == 64
		for _, c := range token {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				fullHex = false
				break
			}
		}
		if _, ok := r.Memo[token]; ok || strings.ContainsAny(token, "\r\n") || fullHex {
			continue
		}
		pending = append(pending, token)
	}
	if len(pending) == 0 {
		return nil
	}
	cmd := gitx.Command(ctx, "cat-file", "--batch-check=%(objectname)")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(strings.Join(pending, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("git cat-file --batch-check: %w: %s", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(pending) {
		return fmt.Errorf("git cat-file --batch-check: unexpected response")
	}
	for i, line := range lines {
		r.Memo[pending[i]] = !strings.HasSuffix(line, " missing") && !strings.HasSuffix(line, " ambiguous")
	}
	return nil
}

func (r GitRevisionResolver) ResolvesAsRevision(ctx context.Context, token string) (bool, error) {
	if ok, seen := r.Memo[token]; seen {
		return ok, nil
	}
	_, ok, err := r.Repo.RevParseVerify(ctx, token)
	if err == nil && r.Memo != nil {
		r.Memo[token] = ok
	}
	return ok, err
}
