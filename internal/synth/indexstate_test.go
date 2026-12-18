package synth

import (
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestIndexState_ExactPathAndDirectoryPrefix(t *testing.T) {
	reads := &planReads{
		hasTags: true,
		tags: []gitx.IndexTag{
			{Tag: 'H', Path: "z.go"},
			{Tag: 'S', Path: "dir/skip.go"},
			{Tag: 'H', Path: "dir/keep.go"},
			{Tag: 'M', Path: "conflict.go"},
			{Tag: 'M', Path: "conflict.go"},
			{Tag: 'M', Path: "conflict.go"},
			{Tag: 'H', Path: "dirx/other.go"},
			{Tag: 'h', Path: "assume.go"},
		},
	}

	skip, assume, unmerged, found, ok := reads.indexState("z.go")
	if !ok || skip || assume || unmerged || !found {
		t.Fatalf("exact z.go: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("assume.go")
	if !ok || skip || !assume || unmerged || !found {
		t.Fatalf("exact assume.go: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("missing.go")
	if !ok || skip || assume || unmerged || found {
		t.Fatalf("missing: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("conflict.go")
	if !ok || !unmerged || found {
		t.Fatalf("unmerged conflict.go: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("dir/skip.go")
	if !ok || !skip || assume || unmerged || !found {
		t.Fatalf("exact dir/skip.go: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("dir")
	// Sorted children: dir/keep.go (H) then dir/skip.go (S); FoldIndexTags takes the first stage-0.
	if !ok || skip || assume || unmerged || !found {
		t.Fatalf("dir prefix: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("dir/")
	if !ok || skip || !found {
		t.Fatalf("dir/ trailing: skip=%v found=%v ok=%v", skip, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("dirx")
	if !ok || skip || assume || unmerged || !found {
		t.Fatalf("dirx must not include dir/: skip=%v assume=%v unmerged=%v found=%v ok=%v", skip, assume, unmerged, found, ok)
	}

	skip, assume, unmerged, found, ok = reads.indexState("di")
	if !ok || found || unmerged {
		t.Fatalf("partial name di: found=%v unmerged=%v ok=%v; want neither dir nor dirx", found, unmerged, ok)
	}
}
