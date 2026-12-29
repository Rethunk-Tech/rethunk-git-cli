package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// Each case stops a real rebase on f (g and h apply cleanly or not at all),
// resolves the worktree, and stages the named paths.
func TestCommit_StageOnlyDuringRebase(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		topic, main map[string]string // "" deletes
		resolve     map[string]string
		targets     []string
		empty       bool
	}{
		"to HEAD": {
			topic: map[string]string{"f": "topic\n"}, main: map[string]string{"f": "main\n"},
			resolve: map[string]string{"f": "main\n"}, targets: []string{"f"}, empty: true,
		},
		"mix": {
			topic: map[string]string{"f": "topic\n"}, main: map[string]string{"f": "main\n"},
			resolve: map[string]string{"f": "mix\n"}, targets: []string{"f"},
		},
		"deleted on HEAD": {
			topic: map[string]string{"f": "topic\n"}, main: map[string]string{"f": ""},
			resolve: map[string]string{"f": ""}, targets: []string{"f"}, empty: true,
		},
		"deleted on topic": {
			topic: map[string]string{"f": ""}, main: map[string]string{"f": "main\n"},
			resolve: map[string]string{"f": ""}, targets: []string{"f"},
		},
		"clean changes undone": {
			topic: map[string]string{"f": "topic\n", "g": "topic\n", "h": ""}, main: map[string]string{"f": "main\n"},
			resolve: map[string]string{"f": "main\n", "g": "base\n", "h": "base\n"}, targets: []string{"f", "g", "h"}, empty: true,
		},
		"root": {
			topic: map[string]string{"f": "topic\n", "g": "topic\n"}, main: map[string]string{"f": "main\n"},
			resolve: map[string]string{"f": "main\n", "g": "base\n"}, targets: []string{"."}, empty: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := tempRepo(t)
			apply := func(files map[string]string) {
				for path, content := range files {
					if content == "" {
						_ = os.Remove(filepath.Join(dir, path))
					} else {
						writeAppFile(t, dir, path, content)
					}
				}
			}
			commit := func(msg string, files map[string]string) {
				apply(files)
				gittest.Git(ctx, t, dir, "add", "-A")
				gittest.Git(ctx, t, dir, "commit", "-qm", msg)
			}
			commit("base", map[string]string{"f": "base\n", "g": "base\n", "h": "base\n"})
			gittest.Git(ctx, t, dir, "checkout", "-q", "-b", "topic")
			commit("topic", tc.topic)
			gittest.Git(ctx, t, dir, "checkout", "-q", "main")
			commit("main", tc.main)
			_, err := gittest.GitErr(ctx, t, dir, "rebase", "main", "topic")
			qt.Assert(t, qt.IsNotNil(err))
			apply(tc.resolve)

			stdout, stderr, code := runApp(t, append([]string{"-C", dir, "commit", "--stage-only"}, tc.targets...)...)

			qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
			qt.Assert(t, qt.Equals(gitOut(t, dir, "diff", "--name-only"), ""))
			for path := range tc.resolve {
				qt.Check(t, qt.StringContains(stdout, path))
			}
			qt.Check(t, qt.Equals(gitOut(t, dir, "diff", "--cached", "--name-only") == "", tc.empty))
			qt.Check(t, qt.Equals(strings.Contains(stderr, "`git rebase --continue`"), tc.empty), qt.Commentf("%s", stdout))
			gittest.Git(ctx, t, dir, "-c", "core.editor=true", "rebase", "--continue")
			qt.Check(t, qt.Equals(gitOut(t, dir, "rev-parse", "--abbrev-ref", "HEAD"), "topic\n"))
		})
	}
}

func TestCommit_StageOnlyEmptiedCherryPickAndUnnamedPath(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := tempRepo(t)
	commit := func(content string) {
		writeAppFile(t, dir, "f", content)
		writeAppFile(t, dir, "g", content)
		gittest.Git(ctx, t, dir, "add", "f", "g")
		gittest.Git(ctx, t, dir, "commit", "-qm", "c")
	}
	commit("base\n")
	gittest.Git(ctx, t, dir, "checkout", "-q", "-b", "topic")
	commit("topic\n")
	gittest.Git(ctx, t, dir, "checkout", "-q", "main")
	commit("main\n")
	_, err := gittest.GitErr(ctx, t, dir, "cherry-pick", "topic")
	qt.Assert(t, qt.IsNotNil(err))
	writeAppFile(t, dir, "f", "main\n")
	writeAppFile(t, dir, "g", "main\n")

	_, stderr, code := runApp(t, "-C", dir, "commit", "--stage-only", "f")

	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(gitOut(t, dir, "diff", "--name-only", "--diff-filter=U"), "g\n"))
	qt.Assert(t, qt.Not(qt.StringContains(stderr, "cherry-pick")))

	_, stderr, _ = runApp(t, "-C", dir, "commit", "--stage-only", "g")

	qt.Assert(t, qt.StringContains(stderr, "`git cherry-pick --skip`"))
}
