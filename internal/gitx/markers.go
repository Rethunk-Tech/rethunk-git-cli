package gitx

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// sequencerHeads hold the other side of a merge, pick, rebase or revert: a line one of them already
// has is brought in, not added by the person concluding it.
var sequencerHeads = []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REBASE_HEAD", "REVERT_HEAD"}

// StagedConflictMarkers is AddedConflictMarkers for the index, or for paths in it.
func (r *Repo) StagedConflictMarkers(ctx context.Context, paths []string) ([]string, error) {
	specs := []string{"--"}
	for _, p := range paths {
		specs = append(specs, ":(top,literal)"+p)
	}
	added, err := r.addedMarkerLines(ctx, append([]string{"--cached"}, specs...))
	if err != nil || len(added) == 0 {
		return nil, err
	}
	for _, head := range sequencerHeads {
		_, ok, err := r.RevParseVerify(ctx, head)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		other, err := r.addedMarkerLines(ctx, append([]string{"--cached", head}, specs...))
		if err != nil {
			return nil, err
		}
		for path, lines := range added {
			for n := range lines {
				if _, ok := other[path][n]; !ok {
					delete(lines, n)
				}
			}
		}
	}
	return markerSets(added), nil
}

// AddedConflictMarkers names, as "path: lines 2, 4, 6", each file in git diff revs that adds a
// complete conflict marker set: opening, separator and closing lines in that order. `git diff
// --check` is not used: it also reports a lone "=======", which underlines a heading.
func (r *Repo) AddedConflictMarkers(ctx context.Context, revs ...string) ([]string, error) {
	added, err := r.addedMarkerLines(ctx, revs)
	return markerSets(added), err
}

// addedMarkerLines maps path to new-file line number to marker byte ('<', '=', '>').
func (r *Repo) addedMarkerLines(ctx context.Context, args []string) (map[string]map[int]byte, error) {
	out, err := r.checked(ctx, append([]string{
		"-c", "core.quotePath=false", "diff", "-U0", "--no-color",
		"--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/",
	}, args...)...)
	if err != nil {
		return nil, err
	}
	added := map[string]map[int]byte{}
	path, line, inHunk := "", 0, false
	for text := range strings.SplitSeq(string(out), "\n") {
		switch {
		case strings.HasPrefix(text, "diff --git "):
			inHunk = false
		case strings.HasPrefix(text, "@@ "):
			// @@ -a,b +c,d @@
			_, after, _ := strings.Cut(text, " +")
			end := strings.IndexAny(after, ", ")
			if line, err = strconv.Atoi(after[:max(end, 0)]); err != nil {
				return nil, fmt.Errorf("reading hunk header %q: %w", text, err)
			}
			inHunk = true
		case !inHunk:
			if p, ok := strings.CutPrefix(text, "+++ b/"); ok {
				path = strings.TrimSuffix(p, "\t")
			}
		case strings.HasPrefix(text, "+"):
			if m := markerByte(strings.TrimSuffix(text[1:], "\r")); m != 0 {
				if added[path] == nil {
					added[path] = map[int]byte{}
				}
				added[path][line] = m
			}
			line++
		}
	}
	return added, nil
}

func markerByte(s string) byte {
	switch {
	case s == "=======":
		return '='
	case s == "<<<<<<<" || strings.HasPrefix(s, "<<<<<<< "):
		return '<'
	case s == ">>>>>>>" || strings.HasPrefix(s, ">>>>>>> "):
		return '>'
	}
	return 0
}

func markerSets(added map[string]map[int]byte) []string {
	var found []string
	for path, lines := range added {
		var numbers []int
		for n := range lines {
			numbers = append(numbers, n)
		}
		slices.Sort(numbers)
		var all []string
		open, sep := 0, 0
		for _, n := range numbers {
			switch m := lines[n]; {
			case m == '<':
				open, sep = n, 0
			case m == '=' && open > 0 && sep == 0:
				sep = n
			case m == '>' && sep > 0:
				all = append(all, fmt.Sprintf("%d, %d, %d", open, sep, n))
				open, sep = 0, 0
			}
		}
		if len(all) > 0 {
			found = append(found, path+": lines "+strings.Join(all, "; "))
		}
	}
	slices.Sort(found)
	return found
}
