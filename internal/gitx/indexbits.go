package gitx

import (
	"bytes"
	"context"
)

// IndexWorktreeBits reports the stage-0 worktree bits for path.
func (r *Repo) IndexWorktreeBits(ctx context.Context, path string) (skip, assume, found bool, err error) {
	skip, assume, _, found, err = r.IndexState(ctx, path)
	return skip, assume, found, err
}

// IndexState is IndexWorktreeBits plus whether path has unmerged entries,
// from the one `ls-files -v` read: git tags every unmerged entry M.
func (r *Repo) IndexState(ctx context.Context, path string) (skip, assume, unmerged, found bool, err error) {
	out, err := r.checked(ctx, "ls-files", "-v", "-z", "--", ":(literal)"+path)
	if err != nil {
		return false, false, false, false, err
	}
	var tags []IndexTag
	for rec := range bytes.SplitSeq(out, []byte{0}) {
		if len(rec) > 2 {
			tags = append(tags, IndexTag{Tag: rec[0], Path: string(rec[2:])})
		}
	}
	skip, assume, unmerged, found = FoldIndexTags(tags)
	return skip, assume, unmerged, found, nil
}

// FoldIndexTags reduces the `ls-files -v` rows for one path (or the paths
// under a directory) to its worktree bits, taken from the first stage-0 row,
// and whether any row is unmerged (M).
func FoldIndexTags(tags []IndexTag) (skip, assume, unmerged, found bool) {
	for _, t := range tags {
		switch t.Tag {
		case 'M', 'm':
			unmerged = true
		case 'S', 's', 'h', 'H':
			if !found {
				found = true
				skip = t.Tag == 'S' || t.Tag == 's'
				assume = t.Tag == 's' || t.Tag == 'h'
			}
		}
	}
	return skip, assume, unmerged, found
}

// IndexWorktreeTags returns the `git ls-files -v` rows for paths in one call,
// in index order: what IndexWorktreeBits reads for each of them.
func (r *Repo) IndexWorktreeTags(ctx context.Context, paths []string) ([]IndexTag, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	args := []string{"ls-files", "-v", "-z", "--"}
	for _, path := range paths {
		args = append(args, ":(literal)"+path)
	}
	return r.indexTags(ctx, args)
}

// AllIndexWorktreeTags is IndexWorktreeTags for the whole index.
func (r *Repo) AllIndexWorktreeTags(ctx context.Context) ([]IndexTag, error) {
	return r.indexTags(ctx, []string{"ls-files", "-v", "-z"})
}

func (r *Repo) indexTags(ctx context.Context, args []string) ([]IndexTag, error) {
	out, err := r.checked(ctx, args...)
	if err != nil {
		return nil, err
	}
	var tags []IndexTag
	for rec := range bytes.SplitSeq(out, []byte{0}) {
		if len(rec) > 2 {
			tags = append(tags, IndexTag{Tag: rec[0], Path: string(rec[2:])})
		}
	}
	return tags, nil
}

// IndexTag is one `ls-files -v` row: H and S are plain and skip-worktree,
// lowercase the same with assume-unchanged set.
type IndexTag struct {
	Tag  byte
	Path string
}
