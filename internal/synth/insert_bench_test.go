package synth

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// BenchmarkPlanStage_InsertNewFunctions is the realistic insertion load:
// a Go file of N declarations and a commit that names five new functions.
func BenchmarkPlanStage_InsertNewFunctions(b *testing.B) {
	for _, n := range []int{300, 3000} {
		b.Run(fmt.Sprintf("decls=%d", n), func(b *testing.B) {
			dir, repo := insertBenchRepo(b, n)
			targets := []Target{
				AnchorTarget("big.go", "New0"),
				AnchorTarget("big.go", "New1"),
				AnchorTarget("big.go", "New2"),
				AnchorTarget("big.go", "New3"),
				AnchorTarget("big.go", "New4"),
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := PlanStage(b.Context(), repo, dir, targets); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func insertBenchRepo(b *testing.B, decls int) (string, *gitx.Repo) {
	b.Helper()
	var head, work strings.Builder
	head.WriteString("package p\n\n")
	work.WriteString("package p\n\n")
	mid := decls / 2
	for i := range decls {
		if i == mid {
			for n := range 5 {
				fmt.Fprintf(&work, "func New%d() int { return %d }\n\n", n, n)
			}
		}
		fmt.Fprintf(&head, "func F%d() int { return %d }\n\n", i, i)
		fmt.Fprintf(&work, "func F%d() int { return %d }\n\n", i, i)
	}
	dir, repo := gittest.RepoWithFile(b.Context(), b, "big.go", head.String(), "chore: initial")
	gittest.Write(b, dir, "big.go", work.String())
	return dir, repo
}
