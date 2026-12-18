package synth

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// Committing 20 symbols across 10 Go files of 2000 lines each.
func BenchmarkFilePlanRetain_20of10x2000(b *testing.B) {
	benchmarkFilePlanRetain(b, 10, 20, 2000)
}

func BenchmarkFilePlanRetain_200of100x2000(b *testing.B) {
	benchmarkFilePlanRetain(b, 100, 200, 2000)
}

func benchmarkFilePlanRetain(b *testing.B, nFiles, nSymbols, nLines int) {
	dir, repo, targets := filePlanRetainFixture(b, nFiles, nSymbols, nLines)

	b.ReportAllocs()
	var plan *Plan
	b.ResetTimer()
	for b.Loop() {
		var err error
		plan, err = PlanStage(b.Context(), repo, dir, targets)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	b.ReportMetric(float64(ms.HeapInuse), "heapInuse-B")
	runtime.KeepAlive(plan)
}

func filePlanRetainFixture(b *testing.B, nFiles, nSymbols, nLines int) (dir string, repo *gitx.Repo, targets []Target) {
	b.Helper()
	headFiles := make([]string, nFiles)
	workFiles := make([]string, nFiles)
	for i := range nFiles {
		var head, work strings.Builder
		head.WriteString("package p\n\n")
		work.WriteString("package p\n\n")
		for j := 0; j < nLines-1; j++ {
			fmt.Fprintf(&head, "func F%d() int { return %d }\n", j, j)
			fmt.Fprintf(&work, "func F%d() int { return %d }\n", j, j+1)
		}
		headFiles[i] = head.String()
		workFiles[i] = work.String()
	}

	dir, gitRepo := gittest.New(b.Context(), b)
	for i := range nFiles {
		gittest.Write(b, dir, fmt.Sprintf("f%d.go", i), headFiles[i])
	}
	gittest.Commit(b.Context(), b, dir, "chore: fixture")
	for i := range nFiles {
		gittest.Write(b, dir, fmt.Sprintf("f%d.go", i), workFiles[i])
	}

	per := nSymbols / nFiles
	if per < 1 {
		per = 1
	}
	targets = make([]Target, 0, nSymbols)
	for i := 0; i < nFiles && len(targets) < nSymbols; i++ {
		for k := 0; k < per && len(targets) < nSymbols; k++ {
			targets = append(targets, AnchorTarget(fmt.Sprintf("f%d.go", i), fmt.Sprintf("F%d", k)))
		}
	}
	return dir, gitRepo, targets
}
