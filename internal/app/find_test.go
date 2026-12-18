package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

func TestMatchFindRank(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, query string
		want        findRank
	}{
		{"parseShell", "parseShell", findRankExact},
		{"ParseShell", "parseShell", findRankFold},
		{"parseShellArgs", "parseShell", findRankPrefix},
		{"doParseShell", "parseShell", findRankSubstring},
		{"parseShell", "prsShl", findRankSubseq},
		{"other", "parseShell", findRankNone},
	}
	for _, tt := range tests {
		t.Run(tt.name+"/"+tt.query, func(t *testing.T) {
			t.Parallel()
			qt.Assert(t, qt.Equals(matchFindRank(tt.name, tt.query), tt.want))
		})
	}
}

func TestRun_FindHelpAndUsage(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, arg := range []string{"--help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, "-C", cwd, "find", arg)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stdout, findHelp))
			qt.Assert(t, qt.Equals(stderr, ""))
		})
	}

	stdout, stderr, code := runApp(t, "-C", cwd, "find")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.Equals(stdout, ""))
	wantUsage := "rgit: find requires a query\n" + usageHint(findHelp)
	qt.Assert(t, qt.Equals(stderr, wantUsage))
}

func TestRunFindRankingOrder(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "abc")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"abc", "ABC", "abcd", "xabc", "aXbXc"}))
}

func TestRunFindBodiesNamesLimit(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)

	tests := []struct {
		name         string
		args         []string
		wantNames    []string
		wantBodyOf   []string
		wantNoBodyOf []string
	}{
		{
			name:         "names",
			args:         []string{"--names", "abc"},
			wantNames:    []string{"abc", "ABC", "abcd", "xabc", "aXbXc"},
			wantNoBodyOf: []string{"abc", "ABC", "abcd", "xabc", "aXbXc"},
		},
		{
			name:         "bodies 2 limit 4",
			args:         []string{"--bodies", "2", "--limit", "4", "abc"},
			wantNames:    []string{"abc", "ABC", "abcd", "xabc"},
			wantBodyOf:   []string{"abc", "ABC"},
			wantNoBodyOf: []string{"abcd", "xabc"},
		},
		{
			name:         "limit 1",
			args:         []string{"--names", "--limit", "1", "abc"},
			wantNames:    []string{"abc"},
			wantNoBodyOf: []string{"abc"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runApp(t, append([]string{"-C", dir, "find"}, tt.args...)...)
			qt.Assert(t, qt.Equals(code, exitcode.Success))
			qt.Assert(t, qt.Equals(stderr, ""))
			qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), tt.wantNames))
			for _, name := range tt.wantBodyOf {
				qt.Assert(t, qt.StringContains(stdout, "func "+name+"()"))
			}
			for _, name := range tt.wantNoBodyOf {
				qt.Assert(t, qt.Not(qt.StringContains(stdout, "func "+name+"()")))
			}
		})
	}

	t.Run("limit 0 prints nothing and still succeeds", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "find", "--limit", "0", "abc")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		qt.Assert(t, qt.Equals(stdout, ""))
	})

	t.Run("json bodies 1", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runApp(t, "-C", dir, "find", "--json", "--bodies", "1", "--limit", "3", "abc")
		qt.Assert(t, qt.Equals(code, exitcode.Success))
		qt.Assert(t, qt.Equals(stderr, ""))
		var top struct {
			Schema int `json:"schema"`
			Hits   []struct {
				Name string `json:"name"`
				Body string `json:"body"`
			} `json:"hits"`
		}
		qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
		qt.Assert(t, qt.Equals(top.Schema, 1))
		qt.Assert(t, qt.Equals(len(top.Hits), 3))
		qt.Assert(t, qt.Equals(top.Hits[0].Name, "abc"))
		qt.Assert(t, qt.StringContains(top.Hits[0].Body, "func abc()"))
		qt.Assert(t, qt.Equals(top.Hits[1].Body, ""))
		qt.Assert(t, qt.Equals(top.Hits[2].Body, ""))
	})
}

func TestRunFindNoHit(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)
	stdout, stderr, code := runApp(t, "-C", dir, "find", "ZZZNoSuchSymbol")
	qt.Assert(t, qt.Equals(code, findNoMatch))
	qt.Assert(t, qt.Equals(stdout, ""))
	qt.Assert(t, qt.StringContains(stderr, `no symbols matching "ZZZNoSuchSymbol"`))
	qt.Assert(t, qt.StringContains(stderr, dir))
	qt.Assert(t, qt.StringContains(stderr, "(1 files)"))
}

func TestRunFindAbsDir(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)
	stdout, stderr, code := runApp(t, "find", "--names", "abc", dir)
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"abc", "ABC", "abcd", "xabc", "aXbXc"}))
}

func TestRunFindSeesUntrackedAndFileScope(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)
	writeAppFile(t, dir, "new.go", "package demo\n\nfunc BrandNewThing() {}\n")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "BrandNewThing")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr %q", stderr))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"BrandNewThing"}))

	stdout, _, code = runApp(t, "-C", dir, "find", "--names", "Brand", "new.go")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"BrandNewThing"}))
}

func TestRunFindDottedQuery(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "recv.go", "package demo\n\ntype Rec struct{}\n\nfunc (Rec) Method() {}\n")
	gittest.Commit(t.Context(), t, dir, "chore: recv")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "Rec.Method")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"Rec.Method"}))
}

func TestRunFindMultiLanguage(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "a.go", "package demo\n\nfunc parseShell() {}\n")
	writeAppFile(t, dir, "a.ts", "export function parseShell(): void {}\n")
	gittest.Commit(t.Context(), t, dir, "chore: langs")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "parseShell")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	names := findHeaderNames(t, stdout)
	qt.Assert(t, qt.DeepEquals(names, []string{"parseShell", "parseShell"}))
	qt.Assert(t, qt.StringContains(stdout, "a.go:"))
	qt.Assert(t, qt.StringContains(stdout, "a.ts:"))
}

func findRankRepo(t *testing.T) string {
	t.Helper()
	dir, _ := gittest.New(t.Context(), t)
	src := "package demo\n\n" +
		"func aXbXc() {}\n\n" +
		"func abcd() {}\n\n" +
		"func abc() {}\n\n" +
		"func xabc() {}\n\n" +
		"func ABC() {}\n"
	gittest.Write(t, dir, "rank.go", src)
	gittest.Git(t.Context(), t, dir, "add", "rank.go")
	gittest.Commit(t.Context(), t, dir, "chore: rank")
	return dir
}

// TestFindPrefilterNeverDropsAHit pins that skipping files whose bytes cannot
// hold the query yields the same top hits as parsing every file, across every
// rank, a case-folding non-ASCII name, a slug language and a dotted query.
func TestFindPrefilterNeverDropsAHit(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "a.go", "package demo\n\nfunc abc() {}\n\nfunc xAbCx() {}\n\nfunc (T) Method() {}\n\ntype T struct{}\n")
	gittest.Write(t, dir, "b.go", "package demo\n\nfunc parseShell() {}\n\nfunc Key() {}\n\nfunc ABC() {}\n")
	gittest.Write(t, dir, "c.py", "def prefix_abc():\n    pass\n\ndef unrelated():\n    pass\n")
	gittest.Write(t, dir, "d.md", "# Getting Started\n\ntext\n")
	gittest.Git(t.Context(), t, dir, "add", ".")
	gittest.Commit(t.Context(), t, dir, "chore: prefilter")

	root, _, repo, code := openRepo(t.Context(), dir, io.Discard)
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	files, plain, err := listFindFiles(t.Context(), repo, nil)
	qt.Assert(t, qt.IsNil(err))

	type key struct {
		file, name string
		rank       findRank
	}
	keys := func(hits []findHit) []key {
		out := make([]key, len(hits))
		for i, h := range hits {
			out[i] = key{h.file, h.name, h.rank}
		}
		return out
	}
	for _, query := range []string{"abc", "ABC", "key", "Abc", "prsShl", "gettingstarted", "Getting", "T.Method", "zzz"} {
		var all []findHit
		for _, f := range files {
			hits, _ := findHitsInFile(t.Context(), root, repo, false, f, plain[f], query, nil, nil)
			all = append(all, hits...)
		}
		for _, limit := range []int{-1, 1, 3, 20} {
			want := keys(trimFindHits(slices.Clone(all), limit))
			got := keys(trimFindHits(collectFindHits(t.Context(), root, repo, false, files, plain, query, limit), limit))
			qt.Assert(t, qt.IsTrue(slices.Equal(got, want)), qt.Commentf("query %q limit %d", query, limit))
		}
	}
}

var findHeaderRe = regexp.MustCompile(`^[^:]+:\d+-\d+ \S+ (\S+)$`)

func findHeaderNames(t *testing.T, stdout string) []string {
	t.Helper()
	var names []string
	for line := range strings.SplitSeq(stdout, "\n") {
		m := findHeaderRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		names = append(names, m[1])
	}
	return names
}

func TestTrimFindHitsKeepsBestAndOneForZero(t *testing.T) {
	t.Parallel()
	hits := []findHit{
		{file: "b.go", name: "B", rank: findRankSubstring},
		{file: "a.go", name: "A", rank: findRankExact},
		{file: "c.go", name: "C", rank: findRankPrefix},
	}
	got := trimFindHits(slices.Clone(hits), 2)
	if len(got) != 2 || got[0].name != "A" || got[1].name != "C" {
		t.Errorf("limit 2 = %+v; want A then C", got)
	}
	if got := trimFindHits(slices.Clone(hits), 0); len(got) != 1 {
		t.Errorf("limit 0 kept %d hits; want 1 so a match is not read as no match", len(got))
	}
	if got := trimFindHits(slices.Clone(hits), -1); len(got) != 3 {
		t.Errorf("limit -1 kept %d hits; want all 3", len(got))
	}
}

func TestRunFindNoHitJSONWritesAnEmptyObject(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)
	stdout, _, code := runApp(t, "-C", dir, "find", "--json", "ZZZNoSuchSymbol")
	qt.Assert(t, qt.Equals(code, findNoMatch))
	qt.Assert(t, qt.StringContains(stdout, `"hits": []`))
}

func TestRunFindMissingDirIsUsage(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)
	_, stderr, code := runApp(t, "-C", dir, "find", "init", "foo")
	qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage))
	qt.Assert(t, qt.StringContains(stderr, `no such directory "foo"`))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "rev-parse")))
}

// No t.Parallel: the case needs cwd to be a symlink to the repository.
func TestRun_FindAndSymbolsThroughSymlinkedCwd(t *testing.T) {
	dir, _ := gittest.New(t.Context(), t)
	gittest.Write(t, dir, "sub2/a.go", "package a\n\nfunc A() {}\n")
	gittest.Commit(t.Context(), t, dir, "chore: sub2")
	lnk := filepath.Join(t.TempDir(), "lnk")
	if err := os.Symlink(dir, lnk); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Chdir(lnk)

	stdout, stderr, code := runApp(t, "find", "--names", "A", "sub2")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"A"}))

	wd, err := os.Getwd()
	qt.Assert(t, qt.IsNil(err))
	stdout, stderr, code = runApp(t, "symbols", filepath.Join(wd, "sub2", "a.go"))
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr: %s", stderr))
	qt.Assert(t, qt.StringContains(stdout, "A"))
}

func TestRunFindFileScopeWithoutMatchIsNoMatch(t *testing.T) {
	t.Parallel()
	dir := findRankRepo(t)
	file := filepath.Join(dir, "afile.txt")
	if err := os.WriteFile(file, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runApp(t, "-C", dir, "find", "init", "afile.txt")
	qt.Assert(t, qt.Equals(code, findNoMatch))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "not a directory")))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "rev-parse")))
}

// TestRunFindJSONKeepsNextLineInBody pins that --json is not control-stripped.
func TestRunFindJSONKeepsNextLineInBody(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\nfunc W() string {\n\treturn \"\u0085\"\n}\n")
	gittest.Commit(t.Context(), t, dir, "feat(a): W")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--json", "--bodies", "1", "W")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	var top struct {
		Hits []struct {
			Body string `json:"body"`
		} `json:"hits"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.Equals(len(top.Hits), 1))
	qt.Assert(t, qt.StringContains(top.Hits[0].Body, "\u0085"))
}

func TestRunFindShebangScripts(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "hello", "#!/usr/bin/env python3\ndef hello():\n    return 1\n")
	gittest.Commit(t.Context(), t, dir, "chore: shebang")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "hello")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"hello"}))
	qt.Assert(t, qt.StringContains(stdout, "hello:"))

	// A script staged but never committed has no HEAD blob to sample.
	gittest.Write(t, dir, "staged", "#!/usr/bin/env python3\ndef staged_only():\n    return 1\n")
	gittest.Git(t.Context(), t, dir, "add", "staged")
	stdout, stderr, code = runApp(t, "-C", dir, "find", "--names", "staged_only")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"staged_only"}))

	if err := os.Remove(filepath.Join(dir, "hello")); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code = runApp(t, "-C", dir, "find", "--names", "hello")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.DeepEquals(findHeaderNames(t, stdout), []string{"hello"}))
}

// TestRunFindWalksEveryGrammarFile pins that no file count ends the walk: a
// name declared only in the last of several thousand grammar files is found.
func TestRunFindWalksEveryGrammarFile(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	for i := range 4200 {
		writeAppFile(t, dir, filepath.Join("data", fmt.Sprintf("f%04d.yaml", i)), "other: 1\n")
	}
	writeAppFile(t, dir, "zzz.go", "package demo\n\nfunc PastEveryOtherFile() {}\n")
	gittest.Commit(t.Context(), t, dir, "chore: many files")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "PastEveryOtherFile")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
	qt.Assert(t, qt.StringContains(stdout, "zzz.go:"))
}

// TestFindBudgetBoundsWeightInFlight pins that concurrent holders never
// exceed the budget, and that a weight over the whole budget is still
// admitted, charged as the whole budget.
func TestFindBudgetBoundsWeightInFlight(t *testing.T) {
	t.Parallel()
	const limit = 10
	budget := newFindBudget(limit)
	var inFlight, peak atomic.Int64
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			weight := int64(1 + i%4)
			if i%16 == 0 {
				weight = 10 * limit
			}
			held := budget.acquire(weight)
			now := inFlight.Add(held)
			for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
			}
			runtime.Gosched()
			inFlight.Add(-held)
			budget.release(held)
		})
	}
	wg.Wait()
	qt.Assert(t, qt.Equals(peak.Load(), int64(limit)))
	qt.Assert(t, qt.Equals(budget.used, int64(0)))
}

// TestRunFindListsTheIndexOnce pins that find classifies ordinary tracked
// files from its one listing, with no ls-files probe per parsed file or per
// printed body, and still keeps a skip-worktree file out of the results.
func TestRunFindListsTheIndexOnce(t *testing.T) {
	dir := findRankRepo(t)
	gittest.Write(t, dir, "skipped.go", "package demo\n\nfunc abcSkipped() {}\n")
	gittest.Git(t.Context(), t, dir, "add", "skipped.go")
	gittest.Commit(t.Context(), t, dir, "chore: skipped")
	gittest.Git(t.Context(), t, dir, "update-index", "--skip-worktree", "skipped.go")
	_, _, code := runApp(t, "-C", dir, "find", "--names", "abcSkipped")
	qt.Assert(t, qt.Equals(code, findNoMatch))

	gittest.Git(t.Context(), t, dir, "update-index", "--no-skip-worktree", "skipped.go")
	bin, countFile := gittest.CountingGit(t, "ls-files")
	t.Setenv("PATH", bin)

	stdout, stderr, code := runApp(t, "-C", dir, "find", "abc")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("stderr = %q", stderr))
	qt.Assert(t, qt.StringContains(stdout, "func abc()"))
	qt.Assert(t, qt.StringContains(stdout, "abcSkipped"))
	info, err := os.Stat(countFile)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(info.Size(), int64(1)))
}

func TestRunFindStopsAfterExactHitAmongYaml(t *testing.T) {
	t.Parallel()
	dir, _ := gittest.New(t.Context(), t)
	writeAppFile(t, dir, "UniqueHit.go", "package demo\n\nfunc UniqueHit() {}\n")
	const n = 80
	for i := range n {
		writeAppFile(t, dir, filepath.Join("data", "f"+string(byte('a'+i%26))+string(byte('0'+i/26))+".yaml"), "other: 1\n")
	}
	writeAppFile(t, dir, "aaa.yaml", "UniqueHit: 1\n")
	gittest.Commit(t.Context(), t, dir, "chore: find cap")

	stdout, stderr, code := runApp(t, "-C", dir, "find", "--names", "--limit", "1", "UniqueHit")
	qt.Assert(t, qt.Equals(code, exitcode.Success))
	qt.Assert(t, qt.Equals(stderr, ""))
	qt.Assert(t, qt.StringContains(stdout, "UniqueHit.go:"))
	qt.Assert(t, qt.Not(qt.StringContains(stdout, "aaa.yaml:")))
}

func TestRunFindDeclarationCache(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	dir := findRankRepo(t)
	run := func(query string) string {
		t.Helper()
		out, errout, code := runApp(t, "-C", dir, "find", query)
		qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", errout))
		return out
	}
	cold := run("abc")
	cacheDir := filepath.Join(cache, "rgit", "find")
	entries, err := os.ReadDir(cacheDir)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(len(entries) > 0))
	entryPath := filepath.Join(cacheDir, entries[0].Name())
	old := time.Now().Add(-15 * 24 * time.Hour)
	qt.Assert(t, qt.IsNil(os.Chtimes(entryPath, old, old)))
	qt.Assert(t, qt.Equals(run("abc"), cold))
	info, err := os.Stat(entryPath)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(info.ModTime().After(old)))
	other := run("abcd")
	qt.Assert(t, qt.Equals(run("abcd"), other))
	third := run("ABC")
	qt.Assert(t, qt.Equals(run("ABC"), third))
	for _, entry := range entries {
		qt.Assert(t, qt.IsNil(os.WriteFile(filepath.Join(cacheDir, entry.Name()), []byte("{"), 0o600)))
	}
	qt.Assert(t, qt.Equals(run("abc"), cold))
	expired := filepath.Join(cacheDir, "expired.json")
	qt.Assert(t, qt.IsNil(os.WriteFile(expired, []byte("{}"), 0o600)))
	qt.Assert(t, qt.IsNil(os.Chtimes(expired, old, old)))
	writeAppFile(t, dir, "rank.go", "package demo\n\nfunc abcChanged() {}\n")
	changed := run("abc")
	qt.Assert(t, qt.StringContains(changed, "abcChanged"))
	qt.Assert(t, qt.Not(qt.Equals(changed, cold)))
	_, err = os.Stat(expired)
	qt.Assert(t, qt.IsTrue(os.IsNotExist(err)))
	before, err := os.ReadDir(cacheDir)
	qt.Assert(t, qt.IsNil(err))
	ctx := context.WithValue(t.Context(), findVersionKey{}, "different-build")
	qt.Assert(t, qt.Equals(runFind(ctx, dir, []string{"abc"}, io.Discard, io.Discard), exitcode.Success))
	after, err := os.ReadDir(cacheDir)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(after), len(before)+1))
}
