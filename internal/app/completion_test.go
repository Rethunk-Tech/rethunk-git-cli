// Drift coverage for completion.go's hand-duplicated candidate lists.
// Neither test reconstructs flag or subcommand registration a second
// time -- that would just relocate the duplication this file exists to
// catch -- they instead read back what the real command surface already
// produces (topLevelHelp's own Commands section, and each subcommand's
// own --help, which is pflag's own FlagUsages rendering of its live
// FlagSet) and compare it against the completion constants.
package app

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

// TestCompletionSubcommands checks rgitSubcommands against topLevelHelp's
// own Commands section (app.go) rather than a second hand-picked list:
// every documented subcommand must appear, and every word in
// rgitSubcommands must be either a documented subcommand or one of Run's
// own top-level aliases/flags ("help", "version", "-h", "--help", "--version" --
// none of which is a row in Commands:, since they are not dispatched the
// same way a subcommand is).
func TestCompletionSubcommands(t *testing.T) {
	t.Parallel()
	documented := commandNamesFromHelp(topLevelHelp)
	if len(documented) == 0 {
		t.Fatal("could not parse any subcommand names out of topLevelHelp -- did its Commands: section move or change shape?")
	}

	got := tokenSet(rgitSubcommands)

	for _, name := range documented {
		if !got[name] {
			t.Errorf("topLevelHelp documents %q as a subcommand but rgitSubcommands omits it", name)
		}
	}

	aliases := map[string]bool{"help": true, "version": true, "-h": true, "--help": true, "--version": true, "--json": true, "-C": true}
	for tok := range got {
		if aliases[tok] {
			continue
		}
		found := slices.Contains(documented, tok)
		if !found {
			t.Errorf("rgitSubcommands has %q, which topLevelHelp does not document as a subcommand and is not a known top-level alias/flag -- stale entry?", tok)
		}
	}
}

// TestGeneratedAssets_MentionEveryTopLevelCommand is the drift lock for
// generated shell completions and the man page: each generator must succeed
// and name every documented top-level command.
func TestGeneratedAssets_MentionEveryTopLevelCommand(t *testing.T) {
	t.Parallel()
	commands := commandNamesFromHelp(topLevelHelp)
	if len(commands) == 0 {
		t.Fatal("could not parse any subcommand names out of topLevelHelp")
	}

	tests := []struct {
		name string
		run  func() (string, exitcode.Code)
	}{
		{"bash", func() (string, exitcode.Code) {
			var stdout, stderr strings.Builder
			code := runCompletion([]string{"bash"}, &stdout, &stderr)
			return stdout.String(), code
		}},
		{"zsh", func() (string, exitcode.Code) {
			var stdout, stderr strings.Builder
			code := runCompletion([]string{"zsh"}, &stdout, &stderr)
			return stdout.String(), code
		}},
		{"fish", func() (string, exitcode.Code) {
			var stdout, stderr strings.Builder
			code := runCompletion([]string{"fish"}, &stdout, &stderr)
			return stdout.String(), code
		}},
		{"pwsh", func() (string, exitcode.Code) {
			var stdout, stderr strings.Builder
			code := runCompletion([]string{"pwsh"}, &stdout, &stderr)
			return stdout.String(), code
		}},
		{"powershell", func() (string, exitcode.Code) {
			var stdout, stderr strings.Builder
			code := runCompletion([]string{"powershell"}, &stdout, &stderr)
			return stdout.String(), code
		}},
		{"man", func() (string, exitcode.Code) {
			var stdout, stderr strings.Builder
			code := runMan(t.Context(), "test", nil, &stdout, &stderr)
			return stdout.String(), code
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, code := tt.run()
			if code != exitcode.Success {
				t.Fatalf("generation for %s exited %d", tt.name, code)
			}
			if out == "" {
				t.Fatalf("generation for %s produced no output", tt.name)
			}
			for _, cmd := range commands {
				if !strings.Contains(out, cmd) {
					t.Errorf("%s output does not mention top-level command %q", tt.name, cmd)
				}
			}
		})
	}
}

// flagTokenRe matches a usage line's own flag declaration -- the fixed
// "  -x, --long" / "      --long" prefix pflag.FlagUsages emits -- and
// nothing past it, so a flag's own description text (commit's --gpg-sign
// entry spells out "-S/-S<key-id>/--gpg-sign=<key-id>" in prose) is never
// mistaken for a second flag declaration.
var flagTokenRe = regexp.MustCompile(`(?m)^\s*(?:-(\w), )?--([\w-]+)`)

// TestCompletionFlags_MatchLiveFlagSets checks each completion flag constant
// against its command's own --help output. diff.go and commit.go build their
// pflag.FlagSet as a local variable and never return it, so this reads
// pflag's own FlagUsages rendering back out of --help rather than
// reconstructing flag registration a third time.
//
// Two tokens can never appear in that output and are documented,
// per-command exceptions rather than a false failure: "-h"/"--help" are
// handled by parseFlagsOrHelp's shared pflag.ErrHelp path, never a
// registered flag on either FlagSet, and commit's "-S" is rewritten to
// --gpg-sign by expandGPGSignShorthand before Parse ever sees it
// (commit.go), so it is not a registered shorthand either.
func TestCompletionFlags_MatchLiveFlagSets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		stdout   string
		constant string
		extra    []string
	}{
		{"diff", runDiffHelp(), rgitDiffFlags, []string{"-h", "--help"}},
		{"commit", runCommitHelp(), rgitCommitFlags, []string{"-h", "--help", "-S"}},
		{"show", runShowHelpText(), rgitShowFlags, []string{"-h", "--help"}},
		{"blame", runBlameHelpText(), rgitBlameFlags, []string{"-h", "--help", "-w", "-M", "-C", "-e", "-s", "-l", "-t", "-f", "-n", "-c", "--root", "--line-porcelain", "--date", "--since", "--ignore-rev", "--ignore-revs-file"}},
		{"log", runLogHelpText(), rgitLogFlags, []string{"-h", "--help", "--after", "--before", "--oneline", "-S", "-G", "--skip", "--committer", "--no-merges", "--merges", "--reverse", "-i", "--all"}},
		{"context", runContextHelpText(), rgitContextFlags, []string{"-h", "--help"}},
		{"languages", runLanguagesHelp(), rgitLanguagesFlags, []string{"-h", "--help"}},
		{"doctor", runDoctorHelp(), rgitDoctorFlags, []string{"-h", "--help"}},
		{"completion", runCompletionHelpText(), rgitCompletionFlags, []string{"-h", "--help"}},
		{"symbols", runSymbolsHelpText(), rgitSymbolsFlags, []string{"-h", "--help"}},
		{"find", runFindHelpText(), rgitFindFlags, []string{"-h", "--help"}},
		{"land", runLandHelpText(), rgitLandFlags, []string{"-h", "--help"}},
		{"release", runReleaseHelpText(), rgitReleaseFlags, []string{"-h", "--help"}},
	}
	pwshFlagVariables := map[string]string{
		"diff":       "$rgitDiffFlags",
		"commit":     "$rgitCommitFlags",
		"show":       "$rgitShowFlags",
		"blame":      "$rgitBlameFlags",
		"log":        "$rgitLogFlags",
		"context":    "$rgitContextFlags",
		"languages":  "$rgitLanguagesFlags",
		"doctor":     "$rgitDoctorFlags",
		"completion": "$rgitCompletionFlags",
		"symbols":    "$rgitSymbolsFlags",
		"find":       "$rgitFindFlags",
		"land":       "$rgitLandFlags",
		"release":    "$rgitReleaseFlags",
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			live := map[string]bool{}
			for _, m := range flagTokenRe.FindAllStringSubmatch(tt.stdout, -1) {
				if m[1] != "" {
					live["-"+m[1]] = true
				}
				live["--"+m[2]] = true
			}
			for _, e := range tt.extra {
				live[e] = true
			}

			got := tokenSet(tt.constant)

			for tok := range live {
				if !got[tok] {
					t.Errorf("%s: live flag %q is missing from the completion constant", tt.name, tok)
				}
			}
			for tok := range got {
				if !live[tok] {
					t.Errorf("%s: completion constant has %q, which is not a live flag -- stale entry?", tt.name, tok)
				}
			}

			wantAssignment := pwshFlagVariables[tt.name] + " = '" + tt.constant + "'.Split(' ')"
			if !strings.Contains(pwshCompletionScript, wantAssignment) {
				t.Errorf("%s: pwsh script does not embed the completion flag list", tt.name)
			}
		})
	}
}

func TestPwshCompletion_SymbolAndSilentDegrade(t *testing.T) {
	t.Parallel()

	for _, want := range []string{
		"--for-commit",
		"2>$null",
		"catch {\n            return",
		"$symbolArgs += @('-C', $cdir)",
		"$command -in @('diff', 'commit', 'show', 'blame', 'log')",
	} {
		if !strings.Contains(pwshCompletionScript, want) {
			t.Errorf("pwsh completion script does not contain %q", want)
		}
	}
}

func tokenSet(s string) map[string]bool {
	out := map[string]bool{}
	for tok := range strings.FieldsSeq(s) {
		out[tok] = true
	}
	return out
}

// runDiffHelp and runCommitHelp run their own subcommand with --help and
// return what it printed to stdout -- pflag's own FlagUsages rendering of
// the live FlagSet each command built for itself.
func runDiffHelp() string {
	var stdout, stderr strings.Builder
	runDiff(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runCommitHelp() string {
	var stdout, stderr strings.Builder
	runCommit(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

// runLanguagesHelp, runDoctorHelp, runCompletionHelpText, and
// runSymbolsHelpText are runDiffHelp/runCommitHelp's counterparts for the
// four subcommands small enough to parse their own args by hand rather than
// via pflag -- none takes a context.Context.
func runLanguagesHelp() string {
	var stdout, stderr strings.Builder
	runLanguages(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runDoctorHelp() string {
	var stdout, stderr strings.Builder
	runDoctor(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

// runCompletionHelpText is named distinctly from completionHelp (the
// constant it renders) to avoid a name collision.
func runCompletionHelpText() string {
	var stdout, stderr strings.Builder
	runCompletion([]string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

// runBlameHelpText is named distinctly from blameHelp (the constant it
// renders), matching runCompletionHelpText's own reasoning; runBlame takes
// a context.Context the way runDiff and runCommit do.
// runShowHelpText mirrors runBlameHelpText for runShow.
func runShowHelpText() string {
	var stdout, stderr strings.Builder
	runShow(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runBlameHelpText() string {
	var stdout, stderr strings.Builder
	runBlame(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

// runLogHelpText mirrors runBlameHelpText for runLog, which also takes a
// context.Context.
func runLogHelpText() string {
	var stdout, stderr strings.Builder
	runLog(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

// runContextHelpText mirrors runLogHelpText for runContext, which also
// takes a context.Context.
func runContextHelpText() string {
	var stdout, stderr strings.Builder
	runContext(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runSymbolsHelpText() string {
	var stdout, stderr strings.Builder
	runSymbols(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runFindHelpText() string {
	var stdout, stderr strings.Builder
	runFind(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runLandHelpText() string {
	var stdout, stderr strings.Builder
	runLand(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func runReleaseHelpText() string {
	var stdout, stderr strings.Builder
	runRelease(context.Background(), "", []string{"--help"}, &stdout, &stderr)
	return stdout.String()
}

func TestHandWrittenHelpFullReferenceFooter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		help                string
		wantBlankLineBefore bool
	}{
		{"blame", runBlameHelpText(), true},
		{"log", runLogHelpText(), true},
		{"context", runContextHelpText(), true},
		{"diff", runDiffHelp(), true},
		{"commit", runCommitHelp(), true},
		{"top-level", topLevelHelp, false},
		{"languages", runLanguagesHelp(), true},
		{"doctor", runDoctorHelp(), true},
		{"completion", runCompletionHelpText(), true},
		{"symbols", runSymbolsHelpText(), true},
		{"find", runFindHelpText(), true},
		{"land", runLandHelpText(), true},
		{"release", runReleaseHelpText(), true},
	}

	const footer = "Full reference: docs/USAGE.md"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := assertHelpFooterSuffix(tt.help, footer, tt.wantBlankLineBefore); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func assertHelpFooterSuffix(help, footer string, wantBlankLineBefore bool) error {
	if wantBlankLineBefore {
		if !strings.HasSuffix(help, "\n\n"+footer+"\n") {
			return fmt.Errorf("help does not end with blank-line footer suffix %q", "\n\n"+footer+"\n")
		}
		return nil
	}
	if !strings.HasSuffix(help, "\n"+footer+"\n") {
		return fmt.Errorf("help does not end with single-newline footer suffix %q", "\n"+footer+"\n")
	}
	if strings.HasSuffix(help, "\n\n"+footer+"\n") {
		return fmt.Errorf("help ends with blank-line footer suffix %q", "\n\n"+footer+"\n")
	}
	return nil
}
