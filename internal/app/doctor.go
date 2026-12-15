// Package app implements the `rgit doctor` command surface: reports environment health at *run*
// time -- what a caller can actually reach right now -- rather than at
// install time, which cmd/rgit-install's own runPrereqChecks already
// covers for a build from source. Its output shape ("[ok]/MISSING name
// detail") is matched deliberately, so the two commands read as one tool;
// internal/prereq holds that shared probe-and-format mechanism. The check
// *list* stays reimplemented here rather than imported, because doctor's
// own fatal/informational split differs from the installer's (see
// runEnvironmentChecks).
package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsp"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/prereq"
	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/resolve"
)

const doctorHelp = `usage: rgit doctor [--porcelain | --json] [--deep]

Report environment health: git on PATH, the optional gate and gh (rgit land
runs and uses them), the optional tree-sitter CLI (only needed to rebuild
with SQL support), which language servers this binary can
reach for the extent cross-check, and which grammars it was compiled with.

Exits non-zero only when rgit genuinely cannot function -- a missing
language server or the tree-sitter CLI is informational, since degraded
[ts-only] resolution is normal and documented, not an error.

--deep dials each language server for real -- the identical handshake rgit
commit performs for the cross-check -- and reports "reachable"
or "degraded" in its detail column instead of the default's bare "on PATH"
answer, which is not proof a server actually answers. Slower, and not the
default for exactly that reason: a cold CI host with no servers installed
should stay instant.

--porcelain lists stable tab-separated records instead of the aligned
human report: see docs/CODES.md#output-records. Grammars are not repeated
here -- "rgit languages --porcelain" already covers them.

--json lists those same checks as one JSON object: see
docs/CODES.md#rgit-doctor---json. Mutually exclusive with --porcelain.

Full reference: docs/USAGE.md
`

// runDoctor's flag surface is doctor.go's own precedent for a command this
// small: hand-parsed rather than pulling in pflag.
func runDoctor(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) exitcode.Code {
	porcelain, deep := false, false
	asJSON := jsonFlag(ctx)
	for _, a := range args {
		switch a {
		case "--help", "-h":
			fmt.Fprint(stdout, doctorHelp)
			return exitcode.Success
		case "--porcelain":
			porcelain = true
		case "--json":
			asJSON = true
		case "--deep":
			deep = true
		default:
			return refuseExtraArgs("doctor", []string{a}, stderr, doctorHelp)
		}
	}
	if refuseFormatConflict(stderr, porcelain, asJSON, false, false) {
		printUsage(stderr, doctorHelp)
		return exitcode.InvalidUsage
	}

	essential, fatal := runEnvironmentChecks(ctx)
	essential = append(essential, fleetLagChecks(ctx, fleetClones, fleetTools)...)

	lspServers := lsp.Servers()
	servers := make([]prereq.Check, 0, len(lspServers))
	for _, s := range lspServers {
		label := s.Bin + " (" + strings.Join(s.Languages, ", ") + ")"
		servers = append(servers, prereq.LookPath(label, s.Bin, "not on PATH -- see docs/INSTALL.md § Language servers"))
	}
	if deep {
		root := dir
		if root == "" {
			root, _ = os.Getwd()
		}
		for i, s := range lspServers {
			deepenServerCheck(ctx, &servers[i], s, root)
		}
	}

	switch {
	case porcelain:
		fmt.Fprint(stdout, renderDoctorPorcelain(essential, servers))
	case asJSON:
		if err := writeDoctorJSON(stdout, essential, servers); err != nil {
			fmt.Fprintf(stderr, "rgit: doctor: %v\n", err)
			return exitcode.GitFailure
		}
	default:
		// One width across both sections, not one per section: the language
		// server names are far longer than git's, and measuring separately
		// would leave the report's two blocks with detail columns that do not
		// line up with each other.
		width := prereq.Width(append(slices.Clip(essential), servers...)...)

		fmt.Fprintln(stdout, "Environment:")
		for _, c := range essential {
			prereq.Print(stdout, width, c)
		}

		fmt.Fprintln(stdout, "\nLanguage servers (optional -- a missing one falls back to [ts-only]; install with docs/INSTALL.md § Language servers):")
		for _, c := range servers {
			prereq.Print(stdout, width, c)
		}

		fmt.Fprintln(stdout, "\nGrammars compiled in:")
		fmt.Fprint(stdout, renderLanguages(resolve.Languages()))
	}

	if fatal != nil {
		fmt.Fprintf(stderr, "rgit: %v\n", fatal)
		return exitcode.GitFailure
	}
	return exitcode.Success
}

// renderDoctorPorcelain renders essential and servers as docs/CODES.md's
// stable tab-separated record: KIND<TAB>NAME<TAB>STATUS<TAB>DETAIL, one line
// per check, no header. KIND is "env" for essential/optional environment
// checks and "server" for language servers -- the same two sections the
// human report prints, just machine-shaped. STATUS is "ok" or "MISSING",
// matching the human report's own two spellings exactly, so a caller
// grepping either output for one recognizes the other. Grammars are
// deliberately excluded: "rgit languages --porcelain" already owns that
// listing, and repeating it here would be a second place to keep in sync.
func renderDoctorPorcelain(essential, servers []prereq.Check) string {
	var buf strings.Builder
	for _, c := range essential {
		writeDoctorRecord(&buf, "env", c)
	}
	for _, c := range servers {
		writeDoctorRecord(&buf, "server", c)
	}
	return buf.String()
}

// deepenServerCheck upgrades check.Detail from a bare PATH answer to a real
// handshake result for the identical dial rgit diff/commit already perform
// for the extent cross-check (internal/lsp.Dial) -- "on PATH" is not proof
// a server actually answers, only that a binary exists. A server not on
// PATH at all is left alone: there is nothing to dial, and MISSING already
// says everything --deep could add. Dial's own timeouts (dialBudget,
// queryDeadline) already bound this, which is why --deep needs none of its
// own here.
func deepenServerCheck(ctx context.Context, check *prereq.Check, s lsp.ServerInfo, root string) {
	if !check.OK || len(s.Languages) == 0 {
		return
	}
	client, degraded := lsp.Dial(ctx, s.Languages[0], root)
	if client != nil {
		_ = client.Close()
	}
	if degraded {
		check.Detail += " (degraded -- handshake timed out or unanswered)"
		return
	}
	check.Detail += " (reachable)"
}

// doctorReport is the machine-readable form of the checks --porcelain already
// lists: one object, one entry per check, grammars excluded. Field names are
// the porcelain columns in lowercase so a consumer of either format reads
// the same four facts.
type doctorReport struct {
	Schema int           `json:"schema"`
	Checks []doctorCheck `json:"checks"`
}

type doctorCheck struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

func writeDoctorJSON(w io.Writer, essential, servers []prereq.Check) error {
	out := doctorReport{Schema: jsonSchema, Checks: make([]doctorCheck, 0, len(essential)+len(servers))}
	for _, c := range essential {
		out.Checks = append(out.Checks, doctorCheckFrom("env", c))
	}
	for _, c := range servers {
		out.Checks = append(out.Checks, doctorCheckFrom("server", c))
	}
	return encodeJSON(w, out)
}

func doctorCheckFrom(kind string, c prereq.Check) doctorCheck {
	return doctorCheck{Kind: kind, Name: c.Name, Status: doctorStatus(c), Detail: c.Detail}
}

func writeDoctorRecord(buf *strings.Builder, kind string, c prereq.Check) {
	fmt.Fprintf(buf, "%s\t%s\t%s\t%s\n", kind, c.Name, doctorStatus(c), c.Detail)
}

func doctorStatus(c prereq.Check) string {
	if c.OK {
		return "ok"
	}
	return "MISSING"
}

// withGHAuth appends whether gh holds a login: land's rule lookup fails without one and then
// pushes direct, so a gh on PATH alone says little. The check stays OK either way. `gh auth
// token` answers offline; its output is the secret and is discarded.
func withGHAuth(ctx context.Context, c prereq.Check) prereq.Check {
	if !c.OK {
		return c
	}
	probe := exec.CommandContext(ctx, c.Detail, "auth", "token") //nolint:gosec // c.Detail is the path exec.LookPath returned
	if err := probe.Run(); err != nil {
		c.Detail += " (not authenticated -- rgit land cannot read branch rules; run gh auth login)"
		return c
	}
	c.Detail += " (authenticated)"
	return c
}

// runEnvironmentChecks probes what rgit needs to run at all, not to build
// it from source. Only git is fatal here (AGENTS.md's delegation boundary:
// rgit shells out to git for everything git already does), unlike
// cmd/rgit-install's runPrereqChecks, which also fails closed on a missing
// go toolchain, CGO_ENABLED, and C compiler -- those three matter only to a
// build from source, never to running an already-built rgit, so doctor
// leaves them out rather than reporting a build-time fact as a run-time
// failure.
//
// The tree-sitter CLI is reported here for the reason the exit-9 rebuild
// hint (shared.go's unsupportedLanguageHint) exists: installing it and
// rebuilding with -tags rgit_sql is the fix for a gated .sql miss, and a
// caller who just saw that hint should be able to check the one thing
// standing between them and it without hunting through docs/INSTALL.md.
func runEnvironmentChecks(ctx context.Context) (checks []prereq.Check, fatal error) {
	git := prereq.LookPath("git", "git", "not found on PATH -- rgit shells out to git for everything (AGENTS.md)")
	checks = append(checks, git)
	if !git.OK {
		fatal = fmt.Errorf("git not found on PATH -- rgit cannot function without it")
	} else {
		// Informational, not fatal: an old git degrades individual commands
		// with whatever error that git version produces rather than failing
		// doctor outright, matching how a missing language server degrades
		// rather than blocks.
		checks = append(checks, prereq.CheckGitVersion(ctx, git.Detail, prereq.MinGitVersion))
	}

	checks = append(checks,
		prereq.LookPath("gate", "gate", "optional -- rgit land runs it on HEAD before pushing (--no-gate skips it)"),
		withGHAuth(ctx, prereq.LookPath("gh", "gh", "optional -- rgit land reads branch rules and opens PRs with it")))

	ts := prereq.LookPath("tree-sitter CLI", "tree-sitter", "optional -- only needed to rebuild with SQL support, see docs/INSTALL.md § SQL support")
	checks = append(checks, ts)

	return checks, fatal
}
