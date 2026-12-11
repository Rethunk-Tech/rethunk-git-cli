package synth

import (
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// A staged symbol that uses an import only the worktree has is announced, and
// only that symbol: an edit using what HEAD already imports is not, and naming
// @imports too says nothing.
func TestPlanStage_NoticesAnImportOnlyTheWorktreeHas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ path, head, work, anchor, quiet, want string }{
		{
			"s.go",
			"package s\n\nimport (\n\t\"fmt\"\n)\n\nfunc Old() { fmt.Println(1) }\n",
			"package s\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nfunc Old() { fmt.Println(2) }\n\nfunc New0() string { return strings.ToUpper(\"a\") }\n",
			"New0", "Old",
			"s.go:New0 uses strings, imported only in the worktree; add s.go:@imports",
		},
		{
			"s.ts",
			"import { a } from \"./a\";\n\nexport function one(): number {\n  return a(1);\n}\n",
			"import { a } from \"./a\";\nimport { b as c, type T } from \"./b\";\n\nexport function one(): number {\n  return a(2);\n}\n\nexport function zero(): number {\n  return c(0);\n}\n",
			"zero", "one",
			"s.ts:zero uses c, imported only in the worktree; add s.ts:@imports",
		},
		{
			"s.py",
			"import os\n\n\ndef one():\n    return os.sep\n",
			"import os\nimport sys\nfrom a.b import (\n    x,\n    y as z,\n)\n\n\ndef one():\n    return os.name\n\n\ndef zero():\n    return sys.argv, z\n",
			"zero", "one",
			"s.py:zero uses sys, z, imported only in the worktree; add s.py:@imports",
		},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			dir, repo := gittest.RepoWithFile(t.Context(), t, tc.path, tc.head, "chore: initial")
			gittest.Write(t, dir, tc.path, tc.work)

			plan, err := PlanStage(t.Context(), repo, dir, []Target{AnchorTarget(tc.path, tc.anchor), AnchorTarget(tc.path, tc.quiet)})
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.DeepEquals(plan.CountingWarnings, []string{tc.want}))

			plan, err = PlanStage(t.Context(), repo, dir, []Target{AnchorTarget(tc.path, tc.anchor), AnchorTarget(tc.path, "@imports")})
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.HasLen(plan.CountingWarnings, 0))
		})
	}
}
