package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// settingsTTL is how long a GitHub answer that rarely changes (branch rules, allowed merge methods) is reused.
const settingsTTL = 24 * time.Hour

// githubSettingsPath is where land keeps those answers, under the same cache root as its gate logs.
func githubSettingsPath() string {
	return filepath.Join(cacheHome(), "rgit", "github-settings.json")
}

// settingsHintMarkers are refusal texts that say a repo's branch rules or merge methods changed.
var settingsHintMarkers = []string{
	"gh006", "gh013", "repository rule violations", "protected branch", "merge method",
	"squash merges are not allowed", "merge commits are not allowed",
}

func settingsHint(out string) bool {
	lower := strings.ToLower(out)
	for _, m := range settingsHintMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// dropSettingsOnHint forgets slug's cached settings when a refused push, PR or merge says they changed.
func dropSettingsOnHint(gh gitHub, slug, out string) {
	c, ok := gh.(*ghSettingsCache)
	if !ok || slug == "" || !settingsHint(out) {
		return
	}
	c.forget(slug)
}

// ghSettingsCache is a gitHub decorator that keeps branch rules and merge-method answers on disk for
// settingsTTL. Only successful answers are stored. An empty path turns the cache off.
type ghSettingsCache struct {
	gitHub
	path string
	now  func() time.Time
	// mu holds one load-mutate-save at a time, so repos landing at once keep each other's entries.
	mu sync.Mutex
}

func newGHSettingsCache(inner gitHub, path string) *ghSettingsCache {
	return &ghSettingsCache{gitHub: inner, path: path, now: time.Now}
}

type ghSettingsFile struct {
	Repos map[string]*ghRepoSettings `json:"repos"`
}

type ghRepoSettings struct {
	Rules       map[string]ghRulesEntry `json:"rules,omitempty"`
	SquashMerge *ghFlagEntry            `json:"squashMerge,omitempty"`
	MergeCommit *ghFlagEntry            `json:"mergeCommit,omitempty"`
}

type ghRulesEntry struct {
	Read  time.Time `json:"read"`
	Types []string  `json:"types"`
}

type ghFlagEntry struct {
	Read    time.Time `json:"read"`
	Allowed bool      `json:"allowed"`
}

// load reads the cache file; a missing or unreadable file is empty.
func (c *ghSettingsCache) load() ghSettingsFile {
	var f ghSettingsFile
	if c.path == "" {
		return f
	}
	b, err := os.ReadFile(c.path) //nolint:gosec,nolintlint // c.path is rgit's own cache file under XDG_CACHE_HOME; gosec's G703 taint pass flags it only on some runs
	if err != nil || json.Unmarshal(b, &f) != nil {
		return ghSettingsFile{}
	}
	return f
}

// save writes f through a temp file and a rename, so a concurrent land never reads a partial file.
// A failed write only costs a later re-read.
func (c *ghSettingsCache) save(f ghSettingsFile) {
	if c.path == "" {
		return
	}
	b, err := json.Marshal(f)
	if err != nil {
		return
	}
	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:gosec,nolintlint // c.path is rgit's own cache file under XDG_CACHE_HOME; gosec's G703 taint pass flags it only on some runs
		return
	}
	_ = util.WriteFileAtomic(c.path, b)
}

func (c *ghSettingsCache) fresh(read time.Time) bool {
	age := c.now().Sub(read)
	return age >= 0 && age < settingsTTL
}

// settingsEvictAfter is how long past its last read a repo's entry survives while other repos are saved:
// far beyond settingsTTL, so a stale entry still answers a failed lookup for a repo in regular use.
const settingsEvictAfter = 7 * settingsTTL

func (c *ghSettingsCache) expired(rs *ghRepoSettings) bool {
	var newest time.Time
	for _, e := range rs.Rules {
		newest = laterOf(newest, e.Read)
	}
	if rs.SquashMerge != nil {
		newest = laterOf(newest, rs.SquashMerge.Read)
	}
	if rs.MergeCommit != nil {
		newest = laterOf(newest, rs.MergeCommit.Read)
	}
	return c.now().Sub(newest) > settingsEvictAfter
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// settingsLockWait bounds the wait for another process's load-mutate-save, which takes milliseconds.
const settingsLockWait = 10 * time.Second

func (c *ghSettingsCache) lockPath() string { return c.path + ".lock" }

// lockFile holds other rgit processes out of a load-mutate-save, so two lands keep each other's entries.
// A lock that cannot be taken is skipped: a lost entry only costs a later re-read.
func (c *ghSettingsCache) lockFile() (unlock func()) {
	unlock = func() {}
	if c.path == "" || os.MkdirAll(filepath.Dir(c.path), 0o750) != nil { //nolint:gosec,nolintlint // c.path is rgit's own cache file under XDG_CACHE_HOME; gosec's G703 taint pass flags it only on some runs
		return unlock
	}
	f, err := os.OpenFile(c.lockPath(), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec,nolintlint // c.path is rgit's own cache file under XDG_CACHE_HOME; gosec's G703 taint pass flags it only on some runs
	if err != nil {
		return unlock
	}
	for deadline := time.Now().Add(settingsLockWait); ; time.Sleep(5 * time.Millisecond) {
		if err := gitx.LockFile(f); err == nil || !gitx.LockBusy(err) || !time.Now().Before(deadline) {
			return func() { _ = f.Close() }
		}
	}
}

// update applies mutate to slug's settings, reading the file fresh so other keys survive.
func (c *ghSettingsCache) update(slug string, mutate func(*ghRepoSettings)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.lockFile()()
	f := c.load()
	if f.Repos == nil {
		f.Repos = map[string]*ghRepoSettings{}
	}
	rs := f.Repos[slug]
	if rs == nil {
		rs = &ghRepoSettings{}
		f.Repos[slug] = rs
	}
	mutate(rs)
	for other, o := range f.Repos {
		if other != slug && c.expired(o) {
			delete(f.Repos, other)
		}
	}
	c.save(f)
}

// forget drops slug's cached answers so the next land reads them again.
func (c *ghSettingsCache) forget(slug string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.lockFile()()
	f := c.load()
	if _, ok := f.Repos[slug]; !ok {
		return
	}
	delete(f.Repos, slug)
	c.save(f)
}

// staleRulesError reports a failed rules lookup that an expired cache entry can still answer: the
// returned types are that entry, so a PR-only repo is not pushed to directly while offline.
type staleRulesError struct {
	Err error
	Age time.Duration
}

func (e *staleRulesError) Error() string { return e.Err.Error() }
func (e *staleRulesError) Unwrap() error { return e.Err }

func (c *ghSettingsCache) branchRuleTypes(slug, branch string) ([]string, error) {
	var stale *ghRulesEntry
	if rs := c.load().Repos[slug]; rs != nil {
		if e, ok := rs.Rules[branch]; ok {
			if c.fresh(e.Read) {
				return e.Types, nil
			}
			stale = &e
		}
	}
	types, err := c.gitHub.branchRuleTypes(slug, branch)
	if err != nil {
		if stale != nil {
			return stale.Types, &staleRulesError{Err: err, Age: c.now().Sub(stale.Read)}
		}
		return nil, err
	}
	c.update(slug, func(rs *ghRepoSettings) {
		if rs.Rules == nil {
			rs.Rules = map[string]ghRulesEntry{}
		}
		rs.Rules[branch] = ghRulesEntry{Read: c.now(), Types: types}
	})
	return types, nil
}

func (c *ghSettingsCache) squashMergeAllowed(slug string) (bool, error) {
	if rs := c.load().Repos[slug]; rs != nil && rs.SquashMerge != nil && c.fresh(rs.SquashMerge.Read) {
		return rs.SquashMerge.Allowed, nil
	}
	ok, err := c.gitHub.squashMergeAllowed(slug)
	if err != nil {
		return false, err
	}
	c.update(slug, func(rs *ghRepoSettings) {
		rs.SquashMerge = &ghFlagEntry{Read: c.now(), Allowed: ok}
	})
	return ok, nil
}

func (c *ghSettingsCache) mergeCommitAllowed(slug string) (bool, error) {
	if rs := c.load().Repos[slug]; rs != nil && rs.MergeCommit != nil && c.fresh(rs.MergeCommit.Read) {
		return rs.MergeCommit.Allowed, nil
	}
	ok, err := c.gitHub.mergeCommitAllowed(slug)
	if err != nil {
		return false, err
	}
	c.update(slug, func(rs *ghRepoSettings) {
		rs.MergeCommit = &ghFlagEntry{Read: c.now(), Allowed: ok}
	})
	return ok, nil
}
