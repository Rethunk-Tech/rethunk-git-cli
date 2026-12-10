package gitx

import (
	"context"
	"io"
	"time"
)

// SetBeforeOnlyCommit runs f between Commit's HEAD check and git commit
// starting, the window a writer outside rgit's commit lock can land in.
func SetBeforeOnlyCommit(f func()) (restore func()) {
	prev := beforeOnlyCommit
	beforeOnlyCommit = f
	return func() { beforeOnlyCommit = prev }
}

// SetAfterOnlyGitCommit runs f once git commit has returned for a --only
// commit, the window before its index sync that a sibling commit can land in.
func SetAfterOnlyGitCommit(f func()) (restore func()) {
	prev := afterOnlyGitCommit
	afterOnlyGitCommit = f
	return func() { afterOnlyGitCommit = prev }
}

// SetCommitLockNoticeAfter changes how long LockCommits waits before its
// notice; a test that needs the notice runs without the 2 s wait.
func SetCommitLockNoticeAfter(d time.Duration) (restore func()) {
	prev := commitLockNoticeAfter
	commitLockNoticeAfter = d
	return func() { commitLockNoticeAfter = prev }
}

// FinishOnlyCommit exposes finishOnlyCommit so a test can drive its
// after-the-fact HEAD check without a hook arming the guard marker.
func (r *Repo) FinishOnlyCommit(ctx context.Context, opts CommitOptions) error {
	return r.finishOnlyCommit(ctx, r, opts)
}

// MergeStagedBlob exposes mergeStagedBlob so a test can pin the blob-size cap
// without driving a full --only commit.
func (r *Repo) MergeStagedBlob(ctx context.Context, baseTree, path, stagedMode, stagedSHA, committedMode, committedSHA string) (ok bool) {
	_, ok = r.mergeStagedBlob(ctx, baseTree, path, indexEntry{mode: stagedMode, sha: stagedSHA}, indexEntry{mode: committedMode, sha: committedSHA})
	return ok
}

// ResetCommand exposes resetCommand to the external test package.
var ResetCommand = resetCommand

// HookRunnable exposes hookRunnable so a Linux test covers the Windows rule.
var HookRunnable = hookRunnable

// CheckOnlyBase exposes checkOnlyBase to the external test package.
func (r *Repo) CheckOnlyBase(ctx context.Context, opts CommitOptions) error {
	return r.checkOnlyBase(ctx, opts)
}

// LockCommitsWithNotice exposes lockCommits so tests can pass a notice
// writer and wait interval.
func (r *Repo) LockCommitsWithNotice(ctx context.Context, notice io.Writer, after time.Duration) (func(), error) {
	return r.lockCommits(ctx, notice, after)
}
