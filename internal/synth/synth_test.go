package synth

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// TestSpliceExcise_CollapsesToEOF covers spliceExcise's cold branch,
// measured at 53.8% under -short -coverpkg=./...: when the excised symbol
// was the last thing in the file (out[end:] is nothing but trailing
// newlines), collapsing the gap naively would eat HEAD's own trailing
// newline along with it. The far more common "something follows" branch is
// already exercised indirectly through cmd/rgit/index_test.go's deletion
// cases; only a last-symbol deletion reaches this one, on the blob-synthesis
// path AGENTS.md lists as breaking silently.
func TestSpliceExcise_CollapsesToEOF(t *testing.T) {
	t.Parallel()

	const twoFuncs = "func A() {}\n\nfunc B() {}\n"

	tests := []struct {
		name       string
		out        string
		start, end uint
		want       string
	}{
		{
			name:  "deleting the file's only symbol leaves it empty",
			out:   "func A() {}\n",
			start: 0,
			end:   uint(len("func A() {}\n")),
			want:  "",
		},
		{
			name:  "deleting the last of two symbols restores HEAD's own trailing newline",
			out:   twoFuncs,
			start: uint(len("func A() {}\n\n")),
			end:   uint(len(twoFuncs)),
			want:  "func A() {}\n",
		},
		{
			name:  "deleting a symbol that something follows collapses the gap and keeps the rest",
			out:   twoFuncs,
			start: 0,
			end:   uint(len("func A() {}\n")),
			want:  "func B() {}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := spliceExcise([]byte(tt.out), tt.start, tt.end)
			if string(got) != tt.want {
				t.Errorf("spliceExcise() = %q; want %q", got, tt.want)
			}
		})
	}
}

// TestSwallowedBy pins the overlap rules coalesceOverlaps relies on:
// half-open HEAD intervals for ranges, worktree-extent containment for
// insertions, and identical-extent collapse for twice-named insertions.
func TestSwallowedBy(t *testing.T) {
	t.Parallel()

	rep := editOp{kind: editReplace, start: 10, end: 20, wstart: 100, wend: 200}
	del := editOp{kind: editDelete, start: 10, end: 20}
	ins := editOp{kind: editInsert, start: 10, wstart: 120, wend: 150}

	tests := []struct {
		name string
		kept []editOp
		op   editOp
		want bool
	}{
		{"range overlapping", []editOp{rep}, editOp{kind: editReplace, start: 15, end: 25}, true},
		{"range touching at end is disjoint", []editOp{rep}, editOp{kind: editReplace, start: 20, end: 30}, false},
		{"range touching at start is disjoint", []editOp{rep}, editOp{kind: editReplace, start: 0, end: 10}, false},
		{"range inside delete", []editOp{del}, editOp{kind: editDelete, start: 12, end: 14}, true},
		{"insert nested in replace worktree extent", []editOp{rep}, ins, true},
		{"insert sharing replace's exact worktree extent", []editOp{rep}, editOp{kind: editInsert, start: 20, wstart: 100, wend: 200}, true},
		{"insert starting before replace extent", []editOp{rep}, editOp{kind: editInsert, wstart: 99, wend: 150}, false},
		{"insert ending after replace extent", []editOp{rep}, editOp{kind: editInsert, wstart: 120, wend: 201}, false},
		{"empty insert extent is never swallowed", []editOp{rep}, editOp{kind: editInsert, wstart: 120, wend: 120}, false},
		{"delete never contains an insert", []editOp{del}, ins, false},
		{"identical insert extents collapse", []editOp{ins}, editOp{kind: editInsert, start: 10, wstart: 120, wend: 150}, true},
		{"same start, different end stay distinct", []editOp{ins}, editOp{kind: editInsert, wstart: 120, wend: 160}, false},
		{"same end, different start stay distinct", []editOp{ins}, editOp{kind: editInsert, wstart: 110, wend: 150}, false},
		{"empty insert extents never collapse", []editOp{{kind: editInsert, wstart: 5, wend: 5}}, editOp{kind: editInsert, wstart: 5, wend: 5}, false},
		{"insert is not swallowed by range op test", []editOp{ins}, editOp{kind: editReplace, start: 10, end: 20}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := swallowedBy(tt.kept, tt.op); got != tt.want {
				t.Errorf("swallowedBy() = %v; want %v", got, tt.want)
			}
		})
	}
}

// A renamed last symbol is a delete and an insert at one offset. The delete runs
// first and trims the blank lines before it, so the insert's offset can pass the
// end of the shrunken buffer.
func TestApplyEdits_RenamedLastSymbol(t *testing.T) {
	t.Parallel()

	head := "# T\n\n### Keep\n\nk\n\n### Old\n\nbody\n"
	start := uint(strings.Index(head, "### Old"))
	got := applyEdits([]byte(head), []editOp{
		{kind: editDelete, start: start, end: uint(len(head))},
		{kind: editInsert, start: start, end: start, text: []byte("### New\n\nbody2"), seq: 1},
	})
	if want := "# T\n\n### Keep\n\nk\n\n### New\n\nbody2\n"; string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A deleted last symbol takes the blank lines before it, and the extent ahead
// of it may end inside those blank lines.
func TestApplyEdits_ExtentEndsInBlankLinesLastDeletionTrims(t *testing.T) {
	t.Parallel()

	head := []byte("a\n\n\nb\n")
	last := editOp{kind: editDelete, start: 4, end: 6}
	tests := []struct {
		name string
		op   editOp
		want string
	}{
		{"replace", editOp{kind: editReplace, start: 0, end: 3, text: []byte("c\n")}, "c\n"},
		{"delete", editOp{kind: editDelete, start: 0, end: 3}, ""},
		{"extent of blank lines only", editOp{kind: editReplace, start: 2, end: 4, text: []byte("c\n")}, "a\nc\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := applyEdits(head, []editOp{tt.op, last}); string(got) != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// applyEdits moves each op's bytes once instead of copying the blob per op;
// whatever it builds must be what splicing the whole blob op by op builds.
func TestApplyEdits_MatchesWholeBlobSplices(t *testing.T) {
	t.Parallel()

	wholeBlob := func(head []byte, ops []editOp) []byte {
		sorted := mergeInsertTies(coalesceOverlaps(ops))
		slices.SortStableFunc(sorted, func(a, b editOp) int { return cmp.Compare(b.start, a.start) })
		out := append([]byte{}, head...)
		for _, op := range sorted {
			switch op.kind {
			case editReplace:
				out = spliceReplace(out, op.start, op.end, op.text)
			case editDelete:
				out = spliceExcise(out, op.start, op.end)
			case editInsert:
				out = spliceInsert(out, op)
			}
		}
		return out
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a fixed seed keeps the generated batches the same every run
	pieces := []string{"a", "b {}", "\n", "\n\n", "\r\n", "\r", "x"}
	text := func(n int) []byte {
		var b []byte
		for range rng.IntN(n + 1) {
			b = append(b, pieces[rng.IntN(len(pieces))]...)
		}
		return b
	}
	gaps := [][]byte{nil, []byte("\n"), []byte("\n\n\n"), []byte("\r\n\r\n")}
	for range 5000 {
		head := text(30)
		var ops []editOp
		// Disjoint extents in ascending order, as resolved symbols are.
		for at := uint(rng.IntN(4)); at <= uint(len(head)) && len(ops) < 8; at += uint(rng.IntN(6)) {
			op := editOp{
				kind: editKind(rng.IntN(3)), start: at, end: at, text: text(4), seq: len(ops),
				member:  rng.IntN(2) == 0,
				leadGap: gaps[rng.IntN(len(gaps))], trailGap: gaps[rng.IntN(len(gaps))],
			}
			if op.kind != editInsert {
				op.end = min(at+1+uint(rng.IntN(6)), uint(len(head)))
				if op.end == at {
					break
				}
				at = op.end
			}
			ops = append(ops, op)
		}
		want := wholeBlob(head, ops)
		if got := applyEdits(head, ops); string(got) != string(want) {
			t.Fatalf("applyEdits(%q, %+v)\n got %q\nwant %q", head, ops, got, want)
		}
	}
}
