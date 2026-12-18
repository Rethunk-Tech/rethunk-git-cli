package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/synth"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

const findHelp = `usage: rgit find [--bodies N] [--limit N] [--names] [--json] <query> [dir-or-file...] (parsers: use --json for JSON records)

Find declared symbols matching <query> in tracked and untracked-not-ignored files
under each dir, or in a named file (default: the repository root) and print their code. Extensionless shebang scripts are
included, as with symbols.

Match order is exact name, case-insensitive exact, prefix, substring, then
subsequence (fuzzy: prsShl matches parseShell). A query with a dot also
matches Receiver.Method / Class.method qualified names.

--bodies N  Print each hit's own bytes -- the same extent show would -- for
            the top N hits (default 3). Remaining hits print the header only.
--limit N   Print at most N hits (default 20), after ranking.
--names     Print header lines only, ignoring --bodies.
--json      List each hit as one JSON object: see
            docs/CODES.md#rgit-find---json.

Each text hit starts with a header line "path:start-end kind name". Hits
beyond --bodies omit the body; --names omits every body.

Exit 0 when at least one symbol matches, 1 when none do.

Full reference: docs/USAGE.md
`

const (
	findDefaultBodies               = 3
	findDefaultLimit                = 20
	findNoMatch       exitcode.Code = 1
)

type findOpts struct {
	bodies, limit int
	names, asJSON bool
	query         string
	dirs          []string
}

func parseFindArgs(ctx context.Context, args []string, stdout, stderr io.Writer) (opts findOpts, code exitcode.Code, done bool) {
	opts.asJSON = jsonFlag(ctx)
	opts.bodies = findDefaultBodies
	opts.limit = findDefaultLimit
	opts.dirs = make([]string, 0)
	afterSeparator := false
	positionals := make([]string, 0, 1)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" && !afterSeparator {
			afterSeparator = true
			continue
		}
		if afterSeparator {
			positionals = append(positionals, arg)
			continue
		}
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(stdout, findHelp)
			return opts, exitcode.Success, true
		case arg == "--names":
			opts.names = true
		case arg == "--json":
			opts.asJSON = true
		case arg == "--bodies" || strings.HasPrefix(arg, "--bodies="):
			n, next, code, ok := parseCountFlag(args, i, "find", "--bodies", findHelp, stderr)
			if !ok {
				return opts, code, true
			}
			opts.bodies = n
			if next {
				i++
			}
		case arg == "--limit" || strings.HasPrefix(arg, "--limit="):
			n, next, code, ok := parseCountFlag(args, i, "find", "--limit", findHelp, stderr)
			if !ok {
				return opts, code, true
			}
			opts.limit = n
			if next {
				i++
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return opts, refuseExtraArgs("find", []string{arg}, stderr, findHelp), true
			}
			positionals = append(positionals, arg)
		}
	}
	if len(positionals) == 0 || positionals[0] == "" {
		fmt.Fprintln(stderr, "rgit: find requires a query")
		printUsage(stderr, findHelp)
		return opts, exitcode.InvalidUsage, true
	}
	opts.query = positionals[0]
	opts.dirs = positionals[1:]
	if opts.names {
		opts.bodies = 0
	}
	return opts, exitcode.Success, false
}

func runFind(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	opts, code, done := parseFindArgs(ctx, args, stdout, stderr)
	if done {
		return code
	}
	if home, err := os.UserCacheDir(); err == nil {
		version, _ := ctx.Value(findVersionKey{}).(string)
		// A dev build keeps its version string across code changes; the binary's
		// own size and mtime tell rebuilt adapters apart.
		if exe, err := os.Executable(); err == nil {
			if fi, err := os.Stat(exe); err == nil {
				version = fmt.Sprintf("%s\x00%d\x00%d", version, fi.Size(), fi.ModTime().UnixNano())
			}
		}
		ctx = context.WithValue(ctx, findCacheKey{}, &findCache{dir: filepath.Join(home, "rgit", "find"), version: version})
	}

	searches, code := planFindSearches(ctx, dir, opts.dirs, stderr)
	if code != exitcode.Success {
		return code
	}

	// A zero limit still needs one hit to tell a match from none; walking with
	// limit 0 would stop at once, since zero exact hits already fill it.
	walkLimit := opts.limit
	if walkLimit == 0 {
		walkLimit = 1
	}
	var hits []findHit
	var dirLabels []string
	fileCount := 0
	for _, s := range searches {
		ignoreCase, ignoreCaseCode := ignoreCaseOrFail(ctx, s.repo, stderr)
		if ignoreCaseCode != exitcode.Success {
			return ignoreCaseCode
		}
		files, plain, err := listFindFiles(ctx, s.repo, s.specs)
		if err != nil {
			fmt.Fprintf(stderr, "rgit: cannot list files: %v\n", err)
			return exitcode.GitFailure
		}
		fileCount += len(files)
		dirLabels = append(dirLabels, s.labels...)
		hits = append(hits, collectFindHits(ctx, s.root, s.repo, ignoreCase, files, plain, opts.query, walkLimit)...)
	}
	hits = trimFindHits(hits, opts.limit)
	if len(hits) == 0 {
		fmt.Fprintf(stderr, "rgit: no symbols matching %q in %s (%d files)\n", opts.query, strings.Join(dirLabels, ", "), fileCount)
		if opts.asJSON {
			if err := writeFindJSON(stdout, nil, 0); err != nil {
				fmt.Fprintf(stderr, "rgit: find: %v\n", err)
				return exitcode.GitFailure
			}
		}
		return findNoMatch
	}
	if opts.limit >= 0 {
		hits = hits[:min(len(hits), opts.limit)]
	}
	for i := range min(len(hits), opts.bodies) {
		hits[i].loadBody(ctx)
	}

	if opts.asJSON {
		if err := writeFindJSON(stdout, hits, opts.bodies); err != nil {
			fmt.Fprintf(stderr, "rgit: find: %v\n", err)
			return exitcode.GitFailure
		}
		return exitcode.Success
	}
	if err := writeFindText(stdout, hits, opts.bodies); err != nil {
		fmt.Fprintf(stderr, "rgit: cannot write: %v\n", err)
		return exitcode.GitFailure
	}
	return exitcode.Success
}

// listFindFiles lists the tracked and untracked-not-ignored files under pathspecs and, from the same
// listing's status tags, which of them are plain index entries: not
// unmerged, skip-worktree or assume-unchanged. Those need no per-file index
// probe before they are read.
func listFindFiles(ctx context.Context, repo *gitx.Repo, pathspecs []string) (files []string, plain map[string]bool, err error) {
	extra := []string{"-v", "--cached", "--others", "--exclude-standard"}
	if len(pathspecs) > 0 {
		extra = append(append(extra, "--"), pathspecs...)
	}
	records, err := repo.LsFilesTracked(ctx, extra...)
	if err != nil {
		return nil, nil, err
	}
	files = make([]string, 0, len(records))
	plain = make(map[string]bool, len(records))
	for _, rec := range records {
		tag, path, ok := strings.Cut(rec, " ")
		if !ok {
			continue
		}
		files = append(files, path)
		// "?" is an untracked file: no index entry, so no index bits to probe.
		if tag == "H" || tag == "?" {
			plain[path] = true
		}
	}
	return files, plain, nil
}

type findSearch struct {
	root   string
	repo   *gitx.Repo
	specs  []string
	labels []string
	all    bool
}

// planFindSearches groups DIR arguments by the repository that contains
// them. An absolute DIR may be a different repo than -C/cwd, which is
// how `rgit find QUERY /other/repo` works without a matching -C.
func planFindSearches(ctx context.Context, chdir string, dirs []string, stderr io.Writer) ([]findSearch, exitcode.Code) {
	if len(dirs) == 0 {
		root, _, repo, code := openRepo(ctx, chdir, stderr)
		if code != exitcode.Success {
			return nil, code
		}
		return []findSearch{{root: root, repo: repo, labels: []string{root}}}, exitcode.Success
	}
	byRoot := make(map[string]*findSearch)
	order := make([]string, 0, 1)
	for _, d := range dirs {
		abs, code := absFindDir(chdir, d, stderr)
		if code != exitcode.Success {
			return nil, code
		}
		fi, err := os.Stat(abs) //nolint:gosec // abs is the caller's DIR, resolved under -C like git -C
		if err != nil {
			fmt.Fprintf(stderr, "rgit: find: no such directory %q\n%s", d, usageHint(findHelp))
			return nil, exitcode.InvalidUsage
		}
		openAt := abs
		if !fi.IsDir() {
			openAt = filepath.Dir(abs)
		}
		root, _, repo, code := openRepo(ctx, openAt, stderr)
		if code != exitcode.Success {
			return nil, code
		}
		rel, err := relToRoot(root, abs)
		if err != nil {
			if _, ok := errors.AsType[*pathEscapeError](err); ok {
				fmt.Fprintf(stderr, "rgit: %v\n", err)
				return nil, exitcode.InvalidUsage
			}
			fmt.Fprintf(stderr, "rgit: cannot resolve dir %q: %v\n", d, err)
			return nil, exitcode.GitFailure
		}
		g, ok := byRoot[root]
		if !ok {
			g = &findSearch{root: root, repo: repo}
			byRoot[root] = g
			order = append(order, root)
		}
		g.labels = append(g.labels, d)
		if rel == "." {
			g.all = true
			g.specs = nil
			continue
		}
		if !g.all {
			g.specs = append(g.specs, rel)
		}
	}
	out := make([]findSearch, 0, len(order))
	for _, root := range order {
		out = append(out, *byRoot[root])
	}
	return out, exitcode.Success
}

func absFindDir(chdir, d string, stderr io.Writer) (string, exitcode.Code) {
	abs, err := invocationPath(chdir, d)
	if err != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", err)
		return "", exitcode.GitFailure
	}
	return filepath.Clean(abs), exitcode.Success
}

type findRank int

const (
	findRankExact findRank = iota
	findRankFold
	findRankPrefix
	findRankSubstring
	findRankSubseq
	findRankNone
)

type findHit struct {
	file       string
	start, end int
	kind, name string
	// body is filled after ranking, for the hits whose body is printed only:
	// holding every hit's slice would pin every matched file's source.
	body               []byte
	bodyStart, bodyEnd uint
	plain              bool
	root               string
	repo               *gitx.Repo
	rank               findRank
}

type findHitBag struct {
	mu         sync.Mutex
	hits       []findHit
	exactCount int
	// deferred holds files the prefilter skipped.
	deferred []string
}

func (b *findHitBag) add(fileHits []findHit, limit int) {
	if len(fileHits) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hits = append(b.hits, fileHits...)
	for _, h := range fileHits {
		if h.rank == findRankExact {
			b.exactCount++
		}
	}
	// Only the best limit hits are ever printed, so the rest are
	// dropped as the walk goes rather than held to the end.
	if limit >= 0 && len(b.hits) >= max(2*limit, 1024) {
		b.hits = trimFindHits(b.hits, limit)
	}
}

func (b *findHitBag) deferPath(path string) {
	b.mu.Lock()
	b.deferred = append(b.deferred, path)
	b.mu.Unlock()
}

func (b *findHitBag) deferredPaths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deferred
}

// betterFilled reports whether limit hits already outrank every subsequence
// hit. The bag keeps its best hits when it trims, so what it holds answers
// for all it has seen.
func (b *findHitBag) betterFilled(limit int) bool {
	if limit < 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	better := 0
	for _, h := range b.hits {
		if h.rank < findRankSubseq {
			better++
		}
	}
	return better >= limit
}

func (b *findHitBag) exactFilled(limit int) bool {
	if limit < 0 {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exactCount >= limit
}

// findSourceBudget is how many bytes of source the workers parse at once. A
// parse holds many times its source in tree nodes, so a worker count alone
// lets a run of multi-megabyte files multiply by the CPU count; ordinary
// source files never reach this.
const findSourceBudget = 16 << 20

type findBudget struct {
	mu          sync.Mutex
	freed       *sync.Cond
	limit, used int64
}

func newFindBudget(limit int64) *findBudget {
	b := &findBudget{limit: limit}
	b.freed = sync.NewCond(&b.mu)
	return b
}

// acquire waits until weight fits beside the sources in flight and returns
// the weight to release. A file larger than the whole budget is charged the
// whole budget, so it runs alone instead of never.
func (b *findBudget) acquire(weight int64) int64 {
	weight = min(weight, b.limit)
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.used+weight > b.limit {
		b.freed.Wait()
	}
	b.used += weight
	return weight
}

func (b *findBudget) release(weight int64) {
	b.mu.Lock()
	b.used -= weight
	b.mu.Unlock()
	b.freed.Broadcast()
}

// findStat is the one Lstat a file gets: its size charges the budget and the
// same info lets the read skip a second stat. A failed stat is nil.
func findStat(root, path string) os.FileInfo {
	info, err := os.Lstat(filepath.Join(root, path))
	if err != nil {
		return nil
	}
	return info
}

func findSourceSize(info os.FileInfo) int64 {
	if info == nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

// findPrefilter lets a file whose bytes cannot hold the query skip the
// parser. Only a query of ASCII letters, digits and underscores qualifies:
// such a name is literal source text, so any substring, prefix, fold or exact
// match of it appears in the bytes. A file it rejects can still hold
// subsequence-rank hits, which the caller parses later if they could matter.
type findPrefilter struct {
	lower []byte
	// folded lists the non-ASCII sequences that case-fold to an ASCII query
	// letter, which strings.EqualFold and ToLower treat as that letter.
	folded [][]byte
}

func newFindPrefilter(query string) *findPrefilter {
	if query == "" {
		return nil
	}
	p := &findPrefilter{lower: []byte(strings.ToLower(query))}
	for _, c := range p.lower {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return nil
		}
	}
	for c, seq := range map[byte]string{'s': "ſ", 'k': "K", 'i': "İ"} {
		if bytes.IndexByte(p.lower, c) >= 0 {
			p.folded = append(p.folded, []byte(seq))
		}
	}
	return p
}

func (p *findPrefilter) mayContain(src []byte) bool {
	for _, seq := range p.folded {
		if bytes.Contains(src, seq) {
			return true
		}
	}
	first := p.lower[0]
	upper := first
	if first >= 'a' && first <= 'z' {
		upper = first - 'a' + 'A'
	}
	for i := 0; i+len(p.lower) <= len(src); i++ {
		if c := src[i]; c != first && c != upper {
			continue
		}
		matched := true
		for j := 1; j < len(p.lower); j++ {
			c := src[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != p.lower[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

type findJob struct {
	path string
	// filter is the prefilter for this parse; nil parses the file regardless.
	filter *findPrefilter
}

func collectFindHits(ctx context.Context, root string, repo *gitx.Repo, ignoreCase bool, files []string, plain map[string]bool, query string, limit int) []findHit {
	// Wall time stops improving past 8 parse workers while memory keeps growing.
	n := min(max(1, runtime.GOMAXPROCS(0)), 8)
	jobs := make(chan findJob)
	bag := findHitBag{hits: make([]findHit, 0, 64)}
	budget := newFindBudget(findSourceBudget)
	var inFlight sync.WaitGroup
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			for job := range jobs {
				info := findStat(root, job.path)
				held := budget.acquire(findSourceSize(info))
				hits, skipped := findHitsInFile(ctx, root, repo, ignoreCase, job.path, plain[job.path], query, info, job.filter)
				bag.add(hits, limit)
				if skipped {
					bag.deferPath(job.path)
				}
				budget.release(held)
				inFlight.Done()
			}
		})
	}
	filter := newFindPrefilter(query)
	prefer, rest := partitionFindPaths(files, query)
	sendFindPaths(ctx, root, repo, ignoreCase, prefer, filter, jobs, &inFlight, &bag, limit)
	inFlight.Wait()
	sendFindPaths(ctx, root, repo, ignoreCase, rest, filter, jobs, &inFlight, &bag, limit)
	inFlight.Wait()
	// A skipped file can only add subsequence hits, which sort after every
	// other rank: they matter only while the limit is not yet filled by better.
	if deferred := bag.deferredPaths(); len(deferred) > 0 && !bag.betterFilled(limit) {
		sendFindPaths(ctx, root, repo, ignoreCase, deferred, nil, jobs, &inFlight, &bag, limit)
	}
	close(jobs)
	wg.Wait()
	return bag.hits
}

func sendFindPaths(ctx context.Context, root string, repo *gitx.Repo, ignoreCase bool, paths []string, filter *findPrefilter, jobs chan<- findJob, inFlight *sync.WaitGroup, bag *findHitBag, limit int) {
	for _, path := range paths {
		if bag.exactFilled(limit) {
			return
		}
		if !findHasGrammar(ctx, root, repo, path, ignoreCase) {
			continue
		}
		inFlight.Add(1)
		select {
		case <-ctx.Done():
			inFlight.Done()
			return
		case jobs <- findJob{path: path, filter: filter}:
		}
	}
}

// partitionFindPaths puts files whose basename or stem ranks against query
// first so an exact declaration in a like-named file can fill --limit before
// the rest of the tree is parsed.
func partitionFindPaths(files []string, query string) (prefer, rest []string) {
	prefer = make([]string, 0, len(files))
	rest = make([]string, 0, len(files))
	for _, path := range files {
		base := filepath.Base(path)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		if matchFindRank(stem, query) != findRankNone || matchFindRank(base, query) != findRankNone {
			prefer = append(prefer, path)
			continue
		}
		rest = append(rest, path)
	}
	return prefer, rest
}

// trimFindHits sorts hits best-first and keeps at most limit of them (all
// when limit is negative). It keeps one hit for a zero limit so a match is
// still told apart from no match.
func trimFindHits(hits []findHit, limit int) []findHit {
	keep := max(limit, 1)
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		if hits[i].file != hits[j].file {
			return hits[i].file < hits[j].file
		}
		if hits[i].start != hits[j].start {
			return hits[i].start < hits[j].start
		}
		return hits[i].name < hits[j].name
	})
	if limit >= 0 && len(hits) > keep {
		hits = slices.Clone(hits[:keep])
	}
	return hits
}

func findHasGrammar(ctx context.Context, root string, repo *gitx.Repo, path string, ignoreCase bool) bool {
	_, ok, _, err := resolve.LanguageForPathFolding(root, path, ignoreCase, resolve.FirstShebangSample(
		resolve.WorktreeShebangSample(root, path),
		func() ([]byte, bool, error) {
			return repo.CatFileSample(ctx, "HEAD", path, resolve.ShebangPeekBytes)
		},
	))
	return err == nil && ok
}

// loadBody re-reads the hit's file and keeps only its declaration's bytes.
func (h *findHit) loadBody(ctx context.Context) {
	if src, ok := readFindSource(ctx, h.root, h.repo, h.file, h.plain, nil); ok && h.bodyEnd <= uint(len(src)) {
		h.body = bytes.Clone(src[h.bodyStart:h.bodyEnd])
	}
}

// readFindSource reads path unless an anchor could not address it. plain
// says the listing tagged path as an ordinary index entry. info is the
// caller's Lstat of the worktree entry, or nil to take one here.
//
// A plain regular file is read once and its binary check made on those bytes:
// for such an entry ClassifyAt asks only that, so the separate open it would
// make is redundant.
func readFindSource(ctx context.Context, root string, repo *gitx.Repo, path string, plain bool, info os.FileInfo) ([]byte, bool) {
	if plain {
		if info == nil {
			info = findStat(root, path)
		}
		if info != nil && info.Mode().IsRegular() {
			if src, err := util.ReadFileInRoot(root, path); err == nil {
				return src, !util.LooksBinary(src)
			}
		}
	}
	if findPathRefused(ctx, root, repo, path, plain) {
		return nil, false
	}
	src, _, exists, err := readWorktreeOrHEAD(ctx, repo, root, path)
	return src, err == nil && exists
}

// findPathRefused classifies a plain entry from its worktree file alone:
// the listing already ruled out the index bits ClassifyPath spawns git to
// read. Anything else, or a file missing from the worktree, takes the full
// index and HEAD probes.
func findPathRefused(ctx context.Context, root string, repo *gitx.Repo, path string, plain bool) bool {
	if plain {
		if info, err := os.Lstat(filepath.Join(root, path)); err == nil && !info.IsDir() {
			kind, err := synth.ClassifyAt(ctx, repo, root, path, synth.OriginWorktree, "")
			return err != nil || kind.Refusal(path) != nil
		}
	}
	kind, err := synth.ClassifyPath(ctx, repo, root, path)
	return err != nil || kind.Refusal(path) != nil
}

// findHitsInFile parses path for declarations that rank against query. With a
// filter, a file whose bytes cannot hold the query is not parsed and skipped
// is true, so the caller can parse it later if subsequence hits could matter.
func findHitsInFile(ctx context.Context, root string, repo *gitx.Repo, ignoreCase bool, path string, plain bool, query string, info os.FileInfo, filter *findPrefilter) (hits []findHit, skipped bool) {
	src, ok := readFindSource(ctx, root, repo, path, plain, info)
	if !ok {
		return nil, false
	}
	lang, ok := resolve.ForPathFolding(path, src, ignoreCase)
	if !ok {
		return nil, false
	}
	// Slug languages name a heading by a rewritten form of its text, so the
	// query need not appear in the bytes.
	if filter != nil && !lang.AllowsRawHeadingFallback() && !filter.mayContain(src) {
		return nil, true
	}
	decls, err := findDeclarations(ctx, lang, src)
	if err != nil {
		return nil, false
	}
	if len(decls) == 0 {
		return nil, false
	}
	out := make([]findHit, 0, len(decls))
	for _, decl := range decls {
		rank, name := rankFindDecl(decl.Declared, query, strings.Contains(query, "."))
		if rank == findRankNone {
			continue
		}
		out = append(out, findHit{
			file:      path,
			start:     decl.Start,
			end:       decl.End,
			kind:      shortFindKind(decl.Kind),
			name:      name,
			bodyStart: decl.Extent.Start,
			bodyEnd:   decl.Extent.End,
			plain:     plain,
			root:      root,
			repo:      repo,
			rank:      rank,
		})
	}
	return out, false
}

type (
	findVersionKey struct{}
	findCacheKey   struct{}
)

type findCache struct {
	dir, version string
	prune        sync.Once
}

type findCachedDecl struct {
	resolve.Declared
	Start, End int
}

// findCacheFile is one cached declaration listing; Key is the file's own name, so a renamed or
// truncated file never answers for other content.
type findCacheFile struct {
	Key   string
	Decls []findCachedDecl
}

func findDeclarations(ctx context.Context, lang resolve.Language, src []byte) ([]findCachedDecl, error) {
	cache, _ := ctx.Value(findCacheKey{}).(*findCache)
	var path string
	if cache != nil {
		hash := sha256.New()
		fmt.Fprintf(hash, "find-declarations-1\x00%s\x00%s\x00", cache.version, lang.Name())
		_, _ = hash.Write(src)
		path = filepath.Join(cache.dir, fmt.Sprintf("%x.json", hash.Sum(nil)))
		if saved, ok := cache.load(path, len(src)); ok {
			return saved, nil
		}
	}
	decls, err := resolve.DeclExtentsWhere(lang, src, func(resolve.Declared) bool { return true })
	if err != nil {
		return nil, err
	}
	out := make([]findCachedDecl, 0, len(decls))
	index := newLineIndex(src)
	for _, decl := range decls {
		start, end := index.lineRange(decl.Extent)
		out = append(out, findCachedDecl{Declared: decl, Start: start, End: end})
	}
	if cache != nil {
		cache.store(path, out)
	}
	return out, nil
}

// load returns path's declarations when every extent fits a source of srcLen bytes, and
// touches the file so the prune keeps it.
func (cache *findCache) load(path string, srcLen int) ([]findCachedDecl, bool) {
	var saved findCacheFile
	data, err := os.ReadFile(path)                                                                                   //nolint:gosec // path is a content hash under rgit's own cache dir
	if err != nil || json.Unmarshal(data, &saved) != nil || saved.Key != filepath.Base(path) || saved.Decls == nil { //nolint:musttag // Go field names are the cache format; the binary version is in the key
		return nil, false
	}
	for _, d := range saved.Decls {
		if d.Extent.Start > d.Extent.End || d.Extent.End > uint(srcLen) || d.Start < 1 || d.End < d.Start {
			return nil, false
		}
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	return saved.Decls, true
}

// store writes decls to path through a temp file and rename, pruning stale entries once per run.
func (cache *findCache) store(path string, decls []findCachedDecl) {
	if os.MkdirAll(cache.dir, 0o700) != nil {
		return
	}
	cache.prune.Do(func() {
		entries, _ := os.ReadDir(cache.dir)
		for _, entry := range entries {
			if info, err := entry.Info(); err == nil && entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".json") && time.Since(info.ModTime()) > gateLogMaxAge {
				_ = os.Remove(filepath.Join(cache.dir, entry.Name()))
			}
		}
	})
	data, err := json.Marshal(findCacheFile{filepath.Base(path), decls}) //nolint:musttag // Go field names are the cache format; the binary version is in the key
	if err != nil {
		return
	}
	f, err := os.CreateTemp(cache.dir, ".find-*")
	if err != nil {
		return
	}
	name := f.Name()
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(name, path)
	}
	_ = os.Remove(name)
}

func rankFindDecl(decl resolve.Declared, query string, dotted bool) (findRank, string) {
	bare, qualified := findDeclNames(decl.Anchor)
	if dotted {
		if qualified == "" {
			return findRankNone, decl.Anchor
		}
		return matchFindRank(qualified, query), decl.Anchor
	}
	return matchFindRank(bare, query), decl.Anchor
}

func findDeclNames(anchor string) (bare, qualified string) {
	bare = anchor
	if i := strings.LastIndex(anchor, "."); i >= 0 && i+1 < len(anchor) {
		return anchor[i+1:], stripFindRecv(anchor)
	}
	return bare, ""
}

func stripFindRecv(anchor string) string {
	var b strings.Builder
	b.Grow(len(anchor))
	for i := 0; i < len(anchor); i++ {
		switch anchor[i] {
		case '(', ')', '*':
			continue
		default:
			b.WriteByte(anchor[i])
		}
	}
	return b.String()
}

func shortFindKind(nodeKind string) string {
	if nodeKind == "" {
		return "symbol"
	}
	for _, suf := range []string{"_declaration", "_definition", "_spec", "_statement", "_item"} {
		if rest, ok := strings.CutSuffix(nodeKind, suf); ok {
			return rest
		}
	}
	return nodeKind
}

func matchFindRank(name, query string) findRank {
	if name == query {
		return findRankExact
	}
	if strings.EqualFold(name, query) {
		return findRankFold
	}
	if strings.HasPrefix(name, query) {
		return findRankPrefix
	}
	if query != "" && strings.HasPrefix(strings.ToLower(name), strings.ToLower(query)) {
		return findRankPrefix
	}
	if strings.Contains(name, query) {
		return findRankSubstring
	}
	if query != "" && strings.Contains(strings.ToLower(name), strings.ToLower(query)) {
		return findRankSubstring
	}
	if isFindSubseq(name, query) {
		return findRankSubseq
	}
	return findRankNone
}

func isFindSubseq(name, query string) bool {
	if query == "" {
		return false
	}
	n := strings.ToLower(name)
	q := strings.ToLower(query)
	j := 0
	for i := 0; i < len(n) && j < len(q); i++ {
		if n[i] == q[j] {
			j++
		}
	}
	return j == len(q)
}

func writeFindText(w io.Writer, hits []findHit, bodies int) error {
	for i, hit := range hits {
		if _, err := fmt.Fprintf(w, "%s:%d-%d %s %s\n", hit.file, hit.start, hit.end, hit.kind, hit.name); err != nil {
			return err
		}
		if i >= bodies {
			continue
		}
		if err := writeVerbatim(w, hit.body); err != nil {
			return err
		}
		// A symbol with no terminating newline would glue the next header
		// onto its last line; show has no next record to protect.
		if len(hit.body) == 0 || hit.body[len(hit.body)-1] != '\n' {
			if _, err := io.WriteString(w, "\n"); err != nil {
				return err
			}
		}
	}
	return nil
}

type findRecord struct {
	File  string `json:"file"`
	Start int    `json:"start"`
	End   int    `json:"end"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Body  string `json:"body,omitempty"`
}

type findReport struct {
	Schema int          `json:"schema"`
	Hits   []findRecord `json:"hits"`
}

func writeFindJSON(w io.Writer, hits []findHit, bodies int) error {
	records := make([]findRecord, len(hits))
	for i, hit := range hits {
		rec := findRecord{
			File:  hit.file,
			Start: hit.start,
			End:   hit.end,
			Kind:  hit.kind,
			Name:  hit.name,
		}
		if i < bodies {
			rec.Body = string(hit.body)
		}
		records[i] = rec
	}
	var buf bytes.Buffer
	if err := encodeJSON(&buf, findReport{Schema: jsonSchema, Hits: records}); err != nil {
		return err
	}
	return writeVerbatim(w, buf.Bytes())
}
