package gitx_test

import (
	"context"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gitx"
)

func TestHasStash(t *testing.T) {
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	hasStash, err := repo.HasStash(ctx)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(hasStash))

	gittest.Write(t, dir, "tracked.txt", "before\n")
	gittest.Git(t.Context(), t, dir, "add", "tracked.txt")
	gittest.Git(t.Context(), t, dir, "commit", "-m", "initial")
	gittest.Write(t, dir, "tracked.txt", "after\n")
	gittest.Git(t.Context(), t, dir, "stash", "push", "-m", "test")

	hasStash, err = repo.HasStash(ctx)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(hasStash))

	gittest.Git(t.Context(), t, dir, "stash", "drop")
	hasStash, err = repo.HasStash(ctx)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(hasStash))
}

func TestSparseCheckout(t *testing.T) {
	dir, repo := gittest.New(t.Context(), t)
	ctx := t.Context()

	sparse, err := repo.SparseCheckout(ctx)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(sparse))

	gittest.Git(t.Context(), t, dir, "config", "core.sparseCheckout", "true")
	repo = gitx.New(dir)
	sparse, err = repo.SparseCheckout(ctx)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(sparse))

	gittest.Git(t.Context(), t, dir, "config", "--unset", "core.sparseCheckout")
	repo = gitx.New(dir)
	sparse, err = repo.SparseCheckout(ctx)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(sparse))
}

// TestSparseCheckoutRejectsANonBooleanValue pins git's own refusal of a
// core.sparseCheckout that is neither true nor false: rgit must surface that
// as an error rather than treating it as "sparse checkout is off".
func TestSparseCheckoutRejectsANonBooleanValue(t *testing.T) {
	t.Parallel()
	dir, repo := gittest.New(t.Context(), t)
	gittest.Git(t.Context(), t, dir, "config", "core.sparseCheckout", "maybe")

	_, err := repo.SparseCheckout(t.Context())
	if err == nil {
		t.Fatal("SparseCheckout = nil; want an error for a non-boolean value")
	}
}

// TestSparseCheckoutPropagatesACancelledContext pins the run-failure path:
// git never starts, so the answer is the context error, not "sparse checkout
// is off".
func TestSparseCheckoutPropagatesACancelledContext(t *testing.T) {
	t.Parallel()
	_, repo := gittest.New(t.Context(), t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := repo.SparseCheckout(ctx)
	if err == nil {
		t.Fatal("SparseCheckout(cancelled) = nil; want the cancelled context")
	}
}
