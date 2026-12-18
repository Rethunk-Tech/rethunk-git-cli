package synth

import (
	"fmt"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

// A commit of 20 classified paths against an index of 5000 files (and 10x).
func BenchmarkIndexState_20of5000(b *testing.B) {
	benchmarkIndexState(b, 5000, 20)
}

func BenchmarkIndexState_20of50000(b *testing.B) {
	benchmarkIndexState(b, 50000, 20)
}

func benchmarkIndexState(b *testing.B, nFiles, nPaths int) {
	tags := make([]gitx.IndexTag, nFiles)
	for i := range nFiles {
		tags[i] = gitx.IndexTag{Tag: 'H', Path: fmt.Sprintf("pkg/%05d/file.go", i)}
	}
	paths := make([]string, nPaths)
	stride := nFiles / nPaths
	for i := range nPaths {
		paths[i] = tags[i*stride].Path
	}
	// One directory target among the 20, as commit allows DIR.
	paths[nPaths-1] = "pkg/00000"

	b.ReportAllocs()
	for b.Loop() {
		reads := &planReads{tags: tags, hasTags: true}
		for _, p := range paths {
			_, _, _, _, _ = reads.indexState(p)
		}
	}
}
