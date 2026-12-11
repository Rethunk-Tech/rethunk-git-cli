package gitx

import (
	"bytes"
	"context"
)

// IndexWorktreeBits reports the stage-0 worktree bits for path.
func (r *Repo) IndexWorktreeBits(ctx context.Context, path string) (skip, assume, found bool, err error) {
	out, err := r.checked(ctx, "ls-files", "-v", "--", ":(literal)"+path)
	if err != nil {
		return false, false, false, err
	}
	for line := range bytes.SplitSeq(out, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		switch line[0] {
		case 'S':
			return true, false, true, nil
		case 's':
			return true, true, true, nil
		case 'h':
			return false, true, true, nil
		case 'H':
			return false, false, true, nil
		}
	}
	return false, false, false, nil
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
