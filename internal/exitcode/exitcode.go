// Package exitcode binds rgit's process exit statuses to named constants.
// No other package may spell an exit-status integer literal — every
// process-exit path routes through one of these.
//
// What each status means is specified once, in docs/CODES.md § Exit codes.
// The comments below are not a second copy of it: each carries only the
// scope or precondition a name cannot express — which command can produce
// a code, what distinguishes it from its neighbour, what is already true
// by the time it is returned. A constant whose name needs no such warning
// carries no comment. Everything beyond that belongs in the table, so the
// two cannot drift into disagreeing.
//
// Exit 8 is retired with `rgit commit --push` and not reused.
//
// Exit 1 as `rgit diff --exit-code` ("something is committable", git's own
// convention) is conditional on a flag, so it lives at its point of use in
// internal/app; LandRed below is land's fixed meaning of the same status.
package exitcode

// Code is a process exit status. See docs/CODES.md § Exit codes.
type Code int

const (
	Success Code = 0

	// LandRed means a repo's gate or push stayed red (plain, --sha), or `land --branch`'s push did; its red gate is LandGateRed.
	LandRed Code = 1

	// LandConflict means `land --branch` could not rebase the branch.
	LandConflict Code = 2

	// AnchorUnresolvable means absent from worktree AND HEAD, not ambiguous.
	AnchorUnresolvable Code = 3

	// AnchorAmbiguous means a bare name matched several listed candidates.
	AnchorAmbiguous Code = 4

	// ContradictoryAnchors means one path named as pathspec and as anchor.
	ContradictoryAnchors Code = 5

	// ExtentMismatch is commit's alone; rgit diff warns and continues.
	ExtentMismatch Code = 6

	// PathRefused means gitignored and untracked, not any unusable path.
	PathRefused Code = 7

	// UnsupportedLanguage means no grammar; naming the path still works.
	UnsupportedLanguage Code = 9

	// SpecialPathRefused means a commit symbol anchor hit a special path; not
	// PathRefused. See docs/CODES.md.
	SpecialPathRefused Code = 10

	// NothingToCommit means EVERY named target was unchanged, not some.
	NothingToCommit Code = 11

	// StructuredDataAnchorRefused means commit's alone: a FILE:SYMBOL
	// anchor targeted JSON/YAML/TOML. Name the path instead.
	StructuredDataAnchorRefused Code = 12

	// LandGateRed means `land --branch`'s gate was red.
	LandGateRed Code = 3

	// LandNotEnqueued means `land --branch`'s merge-queue PR was not enqueued.
	LandNotEnqueued Code = 4

	// LandInstallFailed means a `land` install, including a catch-up install, failed.
	LandInstallFailed Code = 5

	// DirtyOverlap means a local (non---push) `land --branch` could not fast-forward because the
	// checkout's own uncommitted edits touch the same files: retry later.
	DirtyOverlap Code = 13

	// LandSkipped means `land` skipped a repo for a reason the user must fix:
	// dirty tracked files, wrong branch, behind origin, no upstream, not a repo.
	LandSkipped Code = 14

	// LandDefaultMoved means `land --branch`'s default branch moved while the gate ran.
	LandDefaultMoved Code = 15

	// GitFailure includes hook rejection and GPG failure, not only git's.
	GitFailure Code = 128

	InvalidUsage Code = 129

	// Interrupted is land's SIGINT/SIGTERM; the step itself did not fail.
	Interrupted Code = 130

	// BrokenPipe is 128+SIGPIPE: stdout or stderr hit EPIPE.
	BrokenPipe Code = 141
)
