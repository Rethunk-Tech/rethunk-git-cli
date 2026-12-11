package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// A branch policy on a host land cannot open PRs on is named, not relayed as a raw push failure.
func TestLandNamesPullRequestPolicyOnOtherHost(t *testing.T) {
	t.Parallel()
	dir, bare := repoWithOrigin(t)
	hook := "#!/bin/sh\necho 'TF402455: Pushes to this branch are not permitted; you must use a pull request to update this branch.' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil { //nolint:gosec // a hook must be executable
		t.Fatal(err)
	}
	gittest.Write(t, dir, "ahead.txt", "x\n")
	gittest.Commit(t.Context(), t, dir, "ahead")
	d, stdout, _ := landDepsOut(t)
	code := landRepos(t.Context(), []string{dir}, false, false, d)
	want := dir + ": red (the remote requires a pull request; land opens PRs on github.com only)\n"
	if code != exitcode.Code(1) || stdout.String() != want {
		t.Errorf("code = %v stdout = %q; want 1 and %q", code, stdout.String(), want)
	}
	if got := remoteHost("https://org@dev.azure.com/org/proj/_git/repo"); got != "dev.azure.com" {
		t.Errorf("remoteHost = %q", got)
	}
	if strings.Contains(stdout.String(), "land/") {
		t.Errorf("a land/ branch was tried: %q", stdout.String())
	}
}
