package app

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/util"
)

// releaseSite is one extra version site of .rgit.toml's [release] sites list: a file (or a glob of
// files, relative to the repo root) plus either a JSON key path ("version", "meta.version") or a
// regexp whose first capture group is the version text.
type releaseSite struct {
	Path    string `toml:"path"`
	Key     string `toml:"key"`
	Pattern string `toml:"pattern"`
}

// siteEdit is one file's rewritten content.
type siteEdit struct{ rel, out string }

// sitePattern compiles a site pattern, which must capture the version.
func sitePattern(pattern string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(pattern)
	if err != nil || re.NumSubexp() < 1 {
		return nil, fmt.Errorf("[release] sites: pattern %q needs a capture group around the version", pattern)
	}
	return re, nil
}

// planSites resolves every site against repo and returns the rewritten files without writing any,
// so a missing path, key or match refuses the release before anything changes.
func planSites(repo string, sites []releaseSite, ver string) ([]siteEdit, error) {
	type filePlan struct {
		s     string
		spans [][2]int
	}
	byRel := make(map[string]*filePlan)
	var order []string
	for _, st := range sites {
		if st.Path == "" || (st.Key == "") == (st.Pattern == "") {
			return nil, fmt.Errorf("[release] sites: each entry needs path and exactly one of key or pattern (%+v)", st)
		}
		var re *regexp.Regexp
		if st.Pattern != "" {
			var err error
			if re, err = sitePattern(st.Pattern); err != nil {
				return nil, err
			}
		}
		rels, err := filepath.Glob(filepath.Join(repo, filepath.FromSlash(st.Path)))
		if err != nil || len(rels) == 0 {
			return nil, fmt.Errorf("[release] sites: no file matches %q", st.Path)
		}
		for _, abs := range rels {
			rel, err := filepath.Rel(repo, abs)
			if err != nil {
				return nil, err
			}
			rel = filepath.ToSlash(rel)
			fp, ok := byRel[rel]
			if !ok {
				b, err := util.ReadFileInRoot(repo, rel)
				if err != nil {
					return nil, fmt.Errorf("[release] sites: %s: %w", rel, err)
				}
				fp = &filePlan{s: string(b)}
				byRel[rel] = fp
				order = append(order, rel)
			}
			lo, hi, err := siteSpan(rel, fp.s, st, re)
			if err != nil {
				return nil, err
			}
			fp.spans = append(fp.spans, [2]int{lo, hi})
		}
	}
	edits := make([]siteEdit, 0, len(order))
	for _, rel := range order {
		fp := byRel[rel]
		spans := fp.spans
		sort.Slice(spans, func(i, j int) bool { return spans[i][0] > spans[j][0] })
		out := fp.s
		for _, sp := range spans {
			out = out[:sp[0]] + ver + out[sp[1]:]
		}
		edits = append(edits, siteEdit{rel, out})
	}
	return edits, nil
}

func orStr(a, b string) string {
	if a != "" {
		return "key " + a
	}
	return "match for " + b
}

// applySites writes planSites' result and returns one label and one path per changed file.
func applySites(repo string, sites []releaseSite, ver string) (labels, paths []string, err error) {
	edits, err := planSites(repo, sites, ver)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range edits {
		changed, err := rewriteFile(repo, e.rel, func(string) string { return e.out })
		if err != nil {
			return nil, nil, err
		}
		if changed {
			labels, paths = append(labels, e.rel+" version"), append(paths, e.rel)
		}
	}
	return labels, paths, nil
}

// jsonStringSpan is the byte range, inside the quotes, of the string value at the key path of the
// JSON document s, or -1 when the path is absent or not a string.
func jsonStringSpan(s string, keys []string) (lo, hi int) {
	dec := json.NewDecoder(strings.NewReader(s))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return -1, -1
	}
	for i, k := range keys {
		found := false
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return -1, -1
			}
			after := int(dec.InputOffset())
			if kt != k {
				var skip json.RawMessage
				if dec.Decode(&skip) != nil {
					return -1, -1
				}
				continue
			}
			found = true
			if i == len(keys)-1 {
				vt, err := dec.Token()
				if _, ok := vt.(string); err != nil || !ok {
					return -1, -1
				}
				// The value token is the first quote after the colon; keys never end in one.
				lo = after + strings.IndexByte(s[after:], '"') + 1
				hi = int(dec.InputOffset()) - 1
				return lo, hi
			}
			if t, err := dec.Token(); err != nil || t != json.Delim('{') {
				return -1, -1
			}
			break
		}
		if !found {
			return -1, -1
		}
	}
	return -1, -1
}

func siteSpan(rel, s string, st releaseSite, re *regexp.Regexp) (lo, hi int, err error) {
	lo, hi = -1, -1
	if re != nil {
		if m := re.FindStringSubmatchIndex(s); m != nil {
			lo, hi = m[2], m[3]
		}
	} else {
		if !json.Valid([]byte(s)) {
			return 0, 0, fmt.Errorf("[release] sites: %s is not valid JSON", rel)
		}
		lo, hi = jsonStringSpan(s, strings.Split(st.Key, "."))
	}
	if lo < 0 {
		return 0, 0, fmt.Errorf("[release] sites: %s has no %s", rel, orStr(st.Key, st.Pattern))
	}
	return lo, hi, nil
}
