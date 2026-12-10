package app

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// TestTakeJSON pins the split of ownership: takeJSON claims --json only in
// the global region, in front of the command. Everything from the command on
// belongs to that command's own parser, which is the only thing that can
// tell a flag from a flag's value -- `rgit commit -m --json` commits the
// subject "--json", where a global strip made it "commit requires at least
// one target".
func TestTakeJSON(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		args []string
		rest []string
		on   bool
	}{
		{"before the command", []string{"--json", "languages"}, []string{"languages"}, true},
		{"after the command belongs to it", []string{"languages", "--json"}, []string{"languages", "--json"}, false},
		{"as a flag's value", []string{"commit", "-m", "--json", "a.go"}, []string{"commit", "-m", "--json", "a.go"}, false},
		{"after --", []string{"symbols", "--", "--json"}, []string{"symbols", "--", "--json"}, false},
		{"-C's own argument is a directory", []string{"-C", "--json", "languages"}, []string{"-C", "--json", "languages"}, false},
		{"global flag before -C", []string{"--json", "-C", "dir", "languages"}, []string{"-C", "dir", "languages"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rest, on := takeJSON(tc.args)
			qt.Assert(t, qt.Equals(on, tc.on))
			qt.Assert(t, qt.DeepEquals(rest, tc.rest))
		})
	}
}

// TestRun_JSONBeforeOrAfterCommand is the case that fails when --json is
// still parsed only inside each subcommand: before the command it was an
// unknown command, not the same encoding.
func TestRun_JSONBeforeOrAfterCommand(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	before, stderr, code := runApp(t, "-C", cwd, "--json", "languages")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	after, stderr, code := runApp(t, "-C", cwd, "languages", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(before, after))
	qt.Assert(t, qt.StringContains(before, "{\n  \"schema\": 1"))

	var top map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(before), &top)))
	qt.Assert(t, qt.DeepEquals(mapKeys(top), []string{"languages", "schema"}))
}

func TestRun_JSONUnsupportedCommand(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()

	for _, cmd := range []string{"show", "blame", "completion", "man", "help", "version"} {
		_, stderr, code := runApp(t, "-C", cwd, "--json", cmd)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage), qt.Commentf("%s", cmd))
		qt.Assert(t, qt.StringContains(stderr, "rgit: "+cmd+" does not support --json"))
		qt.Assert(t, qt.Not(qt.StringContains(stderr, usageLine)))
		if cmd == "show" || cmd == "blame" {
			qt.Assert(t, qt.StringContains(stderr, "use rgit "+cmd+" --porcelain"))
		} else {
			qt.Assert(t, qt.StringContains(stderr, "run rgit "+cmd+" without --json"))
		}
	}
}

// TestRun_DiffJSONAgreesWithPorcelain pins that --json lists the same
// FILE/SYMBOL/STATUS/ADDED/DELETED rows --porcelain prints, including an
// empty symbol, as one object. Conflicts with --porcelain, --patch, and
// --quiet are 129; --exit-code still exits 1 when committable.
func TestRun_DiffJSONAgreesWithPorcelain(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")
	gittest.Write(t, dir, "notes.txt", "hello\n")

	porcelain, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))

	before, stderr, code := runApp(t, "-C", dir, "--json", "diff")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	after, stderr, code := runApp(t, "-C", dir, "diff", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Equals(before, after))

	var top map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(after), &top)))
	qt.Assert(t, qt.DeepEquals(mapKeys(top), []string{"diffs", "schema"}))
	qt.Assert(t, qt.Equals(strings.TrimSpace(string(top["schema"])), "1"))
	qt.Assert(t, qt.StringContains(after, "{\n  \"schema\": 1"))

	var rows []map[string]string
	qt.Assert(t, qt.IsNil(json.Unmarshal(top["diffs"], &rows)))
	assertPorcelainRows(t, porcelain, rows, "file", "symbol", "status", "added", "deleted")
	sawEmptySymbol := false
	for _, row := range rows {
		if row["symbol"] == "" {
			sawEmptySymbol = true
		}
	}
	qt.Assert(t, qt.IsTrue(sawEmptySymbol))

	stdout, _, code := runApp(t, "-C", dir, "diff", "--json", "--exit-code")
	qt.Assert(t, qt.Equals(code, exitcode.Code(1)))
	qt.Assert(t, qt.Equals(stdout, after))

	for _, args := range [][]string{
		{"diff", "--json", "--porcelain"},
		{"diff", "--porcelain", "--json"},
		{"diff", "--json", "--patch"},
		{"diff", "--json", "--quiet"},
	} {
		_, stderr, code = runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage), qt.Commentf("%v\n%s", args, stderr))
		qt.Assert(t, qt.StringContains(stderr, "mutually exclusive"))
	}
}

// TestRun_DiffJSONUnquotesTabPath pins that writeDiffJSON reverses QuotePath
// so a FILE with a tab is C-quoted in --porcelain and raw in --json.
func TestRun_DiffJSONUnquotesTabPath(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	name := "a\tb.go"
	gittest.Write(t, dir, name, "package a\n")

	porcelain, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(porcelain, strconv.Quote(name)))

	js, stderr, code := runApp(t, "-C", dir, "diff", "--json")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	var top struct {
		Diffs []struct {
			File string `json:"file"`
		} `json:"diffs"`
	}
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(js), &top)))
	saw := false
	for _, row := range top.Diffs {
		if row.File == name {
			saw = true
		}
	}
	qt.Assert(t, qt.IsTrue(saw), qt.Commentf("%s", js))
}

// TestRun_CommitJSONAgreesWithPorcelain pins that --json names the HEAD
// sha porcelain would print as H, lists the same target rows, omits sha
// on --dry-run, and still names it with empty targets on --allow-empty.
func TestRun_CommitJSONAgreesWithPorcelain(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	writeAppFile(t, dir, "a.go", "package a\n\n// A returns one.\nfunc A() int {\n\treturn 111\n}\n\nfunc B() int {\n\treturn 2\n}\n")

	dryPorcelain, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "--porcelain", "-m", "fix(a): bump A", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.Not(qt.StringContains(dryPorcelain, "H\t")))

	dryJSON, stderr, code := runApp(t, "-C", dir, "commit", "--dry-run", "--json", "-m", "fix(a): bump A", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))

	var dryTop map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(dryJSON), &dryTop)))
	qt.Assert(t, qt.DeepEquals(mapKeys(dryTop), []string{"schema", "targets"}))
	assertCommitJSONTargets(t, dryTop["targets"], dryPorcelain)

	stdout, stderr, code := runApp(t, "-C", dir, "commit", "--json", "-m", "fix(a): bump A", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	sha := strings.TrimSpace(gittest.Git(t.Context(), t, dir, "rev-parse", "HEAD"))

	var top map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(stdout), &top)))
	qt.Assert(t, qt.DeepEquals(mapKeys(top), []string{"left", "schema", "sha", "targets"}))
	qt.Assert(t, qt.Equals(strings.Trim(string(top["sha"]), "\"\n"), sha))
	assertCommitJSONTargets(t, top["targets"], dryPorcelain)

	emptyJSON, stderr, code := runApp(t, "-C", dir, "commit", "--allow-empty", "--json", "-m", "chore: empty", "a.go:A")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	emptySHA := strings.TrimSpace(gittest.Git(t.Context(), t, dir, "rev-parse", "HEAD"))
	var emptyTop map[string]json.RawMessage
	qt.Assert(t, qt.IsNil(json.Unmarshal([]byte(emptyJSON), &emptyTop)))
	qt.Assert(t, qt.DeepEquals(mapKeys(emptyTop), []string{"left", "schema", "sha", "targets"}))
	qt.Assert(t, qt.Equals(strings.Trim(string(emptyTop["sha"]), "\"\n"), emptySHA))
	var emptyTargets []map[string]string
	qt.Assert(t, qt.IsNil(json.Unmarshal(emptyTop["targets"], &emptyTargets)))
	qt.Assert(t, qt.Equals(len(emptyTargets), 0))

	for _, args := range [][]string{
		{"commit", "--json", "--porcelain", "-m", "fix(a): x", "a.go:A"},
		{"commit", "--json", "--quiet", "-m", "fix(a): x", "a.go:A"},
	} {
		_, stderr, code = runApp(t, append([]string{"-C", dir}, args...)...)
		qt.Assert(t, qt.Equals(code, exitcode.InvalidUsage), qt.Commentf("%v\n%s", args, stderr))
		qt.Assert(t, qt.StringContains(stderr, "mutually exclusive"))
	}
}

// TestRun_DiffPorcelainCQuotesControlInFile pins that a C1 byte in a path
// is C-quoted in --porcelain (so stripControl never sees it) and raw in --json.
func TestRun_DiffPorcelainCQuotesControlInFile(t *testing.T) {
	t.Parallel()
	dir := tempRepo(t)
	name := "p\u0085.go"
	gittest.Write(t, dir, name, "package p\n")

	porcelain, stderr, code := runApp(t, "-C", dir, "diff", "--porcelain")
	qt.Assert(t, qt.Equals(code, exitcode.Success), qt.Commentf("%s", stderr))
	qt.Assert(t, qt.StringContains(porcelain, strconv.Quote(name)))
	qt.Assert(t, qt.Not(qt.StringContains(porcelain, name)))
}

func assertCommitJSONTargets(t *testing.T, raw json.RawMessage, porcelain string) {
	t.Helper()
	var rows []map[string]string
	qt.Assert(t, qt.IsNil(json.Unmarshal(raw, &rows)))
	body := strings.TrimRight(porcelain, "\n")
	if body == "" {
		qt.Assert(t, qt.Equals(len(rows), 0))
		return
	}
	assertPorcelainRows(t, body, rows, "file", "symbol", "added", "deleted")
}
