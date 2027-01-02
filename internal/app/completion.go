// Package app implements the `rgit completion` command surface: prints a shell completion script
// for bash, zsh, fish, or PowerShell. There is nothing to resolve or synthesize here, so
// unlike diff and commit this needs no repository at all -- see
// docs/USAGE.md § Shell completion.
package app

import (
	"fmt"
	"io"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/exitcode"
)

const completionHelp = `usage: rgit completion <bash|zsh|fish|pwsh>

Print a shell completion script for that shell to stdout.

  bash: source <(rgit completion bash)
  zsh:  source <(rgit completion zsh)   # after compinit has run
  fish: rgit completion fish | source
  pwsh: rgit completion pwsh | Invoke-Expression

Persistent installation: docs/INSTALL.md § Shell completion.

Full reference: docs/USAGE.md
`

// runCompletion's --help check is a loop rather than a sole-argument test:
// help wins wherever it appears, the same rule as every other
// hand-parsed command, e.g. `rgit completion bash --help` -- not only
// `rgit completion --help` on its own -- so it can still see past the shell
// positional to find it.
func runCompletion(args []string, stdout, stderr io.Writer) exitcode.Code {
	var shell string
	haveShell := false
	for _, a := range args {
		if a == "--help" || a == "-h" {
			fmt.Fprint(stdout, completionHelp)
			return exitcode.Success
		}
		if haveShell {
			fmt.Fprintln(stderr, "rgit: completion requires exactly one shell argument (bash, zsh, fish, or pwsh)")
			printUsage(stderr, completionHelp)
			return exitcode.InvalidUsage
		}
		shell = a
		haveShell = true
	}
	if !haveShell {
		fmt.Fprintln(stderr, "rgit: completion requires exactly one shell argument (bash, zsh, fish, or pwsh)")
		printUsage(stderr, completionHelp)
		return exitcode.InvalidUsage
	}
	switch shell {
	case "bash":
		_, _ = io.WriteString(stdout, bashCompletionScript)
		return exitcode.Success
	case "zsh":
		_, _ = io.WriteString(stdout, zshCompletionScript)
		return exitcode.Success
	case "fish":
		// io.WriteString, not fmt.Fprint: the script's own printf '%s\n'
		// lines make go vet's printf checker flag Fprint as a possible
		// missing-arguments mistake, even though nothing here is ever
		// meant to be formatted. The error is discarded on purpose, the
		// same as every other diagnostic/result write in this package
		// (.golangci.yml's errcheck exemption covers fmt.Fprint* only,
		// not io.WriteString).
		_, _ = io.WriteString(stdout, fishCompletionScript)
		return exitcode.Success
	case "pwsh", "powershell":
		_, _ = io.WriteString(stdout, pwshCompletionScript)
		return exitcode.Success
	default:
		// The missing-shell branch above already prints completionHelp;
		// an unrecognized shell name is the same kind of usage error and
		// must not leave the caller with less guidance than a bare
		// `rgit completion` gets.
		fmt.Fprintf(stderr, "rgit: unknown shell %q; supported: bash, zsh, fish, pwsh\n", shell)
		printUsage(stderr, completionHelp)
		return exitcode.InvalidUsage
	}
}

// rgitSubcommands is the completion script's first-word candidate list:
// every subcommand app.go's Run dispatches, plus its own top-level
// aliases and flags -- including -C, which is why neither script can read
// the command out of a fixed word index any more: `rgit -C <path> commit`
// puts it at word three, and the two scripts walk past each -C pair to
// find it (offering directories for the pair's own argument). completion_test.go's TestCompletionSubcommands
// checks it against topLevelHelp's own Commands section, generated at
// test time rather than copied, so a new subcommand missing here fails
// the suite instead of only being missing from a shell's tab completion.
const rgitSubcommands = "diff commit show blame log context languages doctor completion symbols find land release restore-lockfiles setup-worktree help version -C -h --help --version --json"

// rgitDiffFlags and rgitCommitFlags are the static parts of completion:
// each subcommand's own flag surface, mirroring docs/USAGE.md § Flags plus
// the --sym/--file pair diff and commit share (internal/app/shared.go's
// newTargetFlagSet -- no other subcommand builds a flag set with it, or
// takes --sym/--file at all). They are duplicated here rather than
// introspected at runtime because the completion script is a standalone
// text blob with no Go runtime behind it once emitted -- but
// completion_test.go's
// TestCompletionFlags_MatchLiveFlagSets drives each command's own --help
// output (pflag's own FlagUsages rendering of the live FlagSet, not a
// second hand copy) and fails the suite the moment either list drifts from
// what diff.go or commit.go actually registers.
const rgitDiffFlags = "--unstaged --staged --cached --range --porcelain --json --exit-code --quiet -p --patch --name-only --name-status -w --ignore-all-space -b --ignore-space-change --ignore-blank-lines --color --no-color -U --unified --pathspec-from-file --pathspec-file-nul --sym --file -h --help"

const rgitCommitFlags = "-m --message -F --message-file -s --signoff --no-signoff --cleanup --allow-empty-message --trailer --amend --allow-empty --allow-conflict-markers " +
	"--dry-run -n --no-verify --fixup --squash -C --reuse-message --author --date --reset-author --porcelain --json -q --quiet --verbose " +
	"-S --gpg-sign --no-gpg-sign -i --include -o --only --stage-only --pathspec-from-file --pathspec-file-nul --sym --file -h --help"

// rgitLanguagesFlags, rgitDoctorFlags, rgitCompletionFlags, rgitShowFlags,
// rgitBlameFlags,
// rgitLogFlags, rgitContextFlags, rgitSymbolsFlags, and rgitFindFlags are the same kind of static mirror as
// rgitDiffFlags/rgitCommitFlags above, for the subcommands small enough
// that languages.go, doctor.go, blame.go, log.go, context.go, symbols.go,
// show.go, find.go, and this file parse their own args by hand rather than building a
// pflag.FlagSet.
// TestCompletionFlags_MatchLiveFlagSets checks all of them against their
// own --help output the same way.
const (
	rgitLanguagesFlags  = "--porcelain --json --in-repo -h --help"
	rgitDoctorFlags     = "--porcelain --json --deep -h --help"
	rgitCompletionFlags = "-h --help"
	rgitShowFlags       = "--source --follow-rename --porcelain -h --help"
	rgitBlameFlags      = "-p --porcelain --follow-rename --source -w -M -C -e -s -l -t -f -n -c --root --line-porcelain --date --since --ignore-rev --ignore-revs-file -h --help"
	rgitLogFlags        = "--porcelain --json -p --patch --follow --follow-rename --source --since --until -n --max-count --author --grep --first-parent --after --before --oneline -S -G --skip --committer --no-merges --merges --reverse -i --all -h --help"
	rgitContextFlags    = "--json --brief -h --help"
	rgitSymbolsFlags    = "--for-commit --with-lines --with-filename --limit --match --source --porcelain --json -h --help"
	rgitFindFlags       = "--bodies --limit --names --json -h --help"
	rgitReleaseFlags    = "--repo --dry-run --no-push -h --help"
	rgitLandFlags       = "--repos --branch --sha --no-gate --allow-conflict-markers --catch-up --dry-run --push --keep-worktree --json --stream --jobs --install -h --help"
)

const completionSymbolsHelper = `# Symbol candidates come from rgit symbols FILE (commit uses --for-commit).
_rgit_symbols() {
    local file="$1" cmd="$2" d
    local -a c=()
    shift 2
    for d in "$@"; do c+=(-C "$d"); done
    if [[ "$cmd" == "commit" ]]; then
        rgit "${c[@]}" symbols --for-commit "$file" 2>/dev/null
    else
        rgit "${c[@]}" symbols "$file" 2>/dev/null
    fi
}

# The file of an anchor ends at the first colon after an existing path, else
# at the first colon: symbols carry colons (a:hover, describe:x.it:y), file
# names almost never do.
_rgit_anchor_file() {
    local s="$1" i first=""
    for (( i = 0; i < ${#s}; i++ )); do
        [[ "${s:$i:1}" == ":" ]] || continue
        [[ -z "$first" ]] && first="${s:0:$i}"
        if [[ -e "${s:0:$i}" ]]; then printf '%s' "${s:0:$i}"; return; fi
    done
    printf '%s' "$first"
}
`

// bashCompletionScript is emitted verbatim by `rgit completion bash`. The
// one dynamic piece -- symbol names after "FILE:" -- shells back out to
// `rgit symbols FILE`, or its commit-safe mode for `commit`, lists declarations
// the corresponding command can accept. Any failure of that call (not a repo,
// rgit not on PATH, anything) is swallowed by the 2>/dev/null and leaves the
// candidate list empty -- completion must never put an error on the prompt.
//
// Symbol completion only fires for diff, commit, show, blame, and log --
// the five commands that actually take a FILE:SYMBOL anchor. context takes no
// targets at all (context.go's own arg-count check refuses any), and
// languages/doctor/completion take none either, so offering symbol names
// after a colon there would dangle a candidate none of them would accept.
const bashCompletionScript = `# rgit bash completion -- generated by ` + "`rgit completion bash`" + `.
# Load once:  source <(rgit completion bash)
# Persist:    rgit completion bash > ~/.local/share/bash-completion/completions/rgit

_rgit_diff_flags="` + rgitDiffFlags + `"
_rgit_commit_flags="` + rgitCommitFlags + `"
_rgit_show_flags="` + rgitShowFlags + `"
_rgit_blame_flags="` + rgitBlameFlags + `"
_rgit_log_flags="` + rgitLogFlags + `"
_rgit_context_flags="` + rgitContextFlags + `"
_rgit_languages_flags="` + rgitLanguagesFlags + `"
_rgit_doctor_flags="` + rgitDoctorFlags + `"
_rgit_completion_flags="` + rgitCompletionFlags + `"
_rgit_symbols_flags="` + rgitSymbolsFlags + `"
_rgit_find_flags="` + rgitFindFlags + `"
_rgit_land_flags="` + rgitLandFlags + `"
_rgit_release_flags="` + rgitReleaseFlags + `"

` + completionSymbolsHelper + `
_rgit_completion() {
    local cur cmd i d v r
    local -a cdirs=()
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"

    # The global "-C <path>" options sit before the command, so the command
    # is not at a fixed index -- walk past each pair to find it.
    i=1
    # The words are as typed: drop one layer of quotes and expand a leading ~,
    # as the shell will before rgit sees the path.
    while [[ "${COMP_WORDS[i]}" == "-C" ]]; do
        d="${COMP_WORDS[i+1]}"
        case "$d" in \"*\"|\'*\') d="${d:1:${#d}-2}" ;; esac
        d="${d//\\ / }"
        # A leading $NAME or ${NAME} is looked up in the environment, never evaluated.
        if [[ "$d" =~ ^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?(.*)$ ]]; then
            v="${BASH_REMATCH[1]}"; r="${BASH_REMATCH[2]}"; d="${!v}$r"
        fi
        cdirs+=("${d/#\~/$HOME}")
        i=$((i+2))
    done
    cmd="${COMP_WORDS[i]}"

    if [[ $COMP_CWORD -le $i ]]; then
        if [[ "${COMP_WORDS[COMP_CWORD-1]}" == "-C" ]]; then
            COMPREPLY=( $(compgen -d -- "$cur") )
        else
            COMPREPLY=( $(compgen -W "` + rgitSubcommands + `" -- "$cur") )
        fi
        return 0
    fi

    local flags=""
    case "$cmd" in
        diff) flags="$_rgit_diff_flags" ;;
        commit) flags="$_rgit_commit_flags" ;;
        show) flags="$_rgit_show_flags" ;;
        blame) flags="$_rgit_blame_flags" ;;
        log) flags="$_rgit_log_flags" ;;
        context) flags="$_rgit_context_flags" ;;
        languages) flags="$_rgit_languages_flags" ;;
        doctor) flags="$_rgit_doctor_flags" ;;
        symbols) flags="$_rgit_symbols_flags" ;;
        find) flags="$_rgit_find_flags" ;;
        land) flags="$_rgit_land_flags" ;;
        release) flags="$_rgit_release_flags" ;;
        completion)
            flags="$_rgit_completion_flags"
            if [[ $COMP_CWORD -eq $((i+1)) && "$cur" != -* ]]; then
                COMPREPLY=( $(compgen -W "bash zsh fish pwsh" -- "$cur") )
                return 0
            fi
            ;;
        help)
            if [[ $COMP_CWORD -eq $((i+1)) ]]; then
                COMPREPLY=( $(compgen -W "` + rgitSubcommands + `" -- "$cur") )
                return 0
            fi
            return 0
            ;;
        *) return 0 ;;
    esac

    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "$flags" -- "$cur") )
        return 0
    fi

    # Readline splits the word at ":" (COMP_WORDBREAKS), so FILE:SYM arrives as
    # FILE, ":", SYM and only the text after the colon is replaced: reply with
    # bare symbol names. An unsplit word is replaced whole, so it keeps FILE:.
    # Anchors hold colons themselves (a.test.ts:describe:x.it:y, a:hover), so
    # the whole anchor is rebuilt from the split words and cut at the colon
    # that ends the file.
    local full="$cur" i=$COMP_CWORD
    while (( i > 0 )) && [[ "${COMP_WORDS[i]}" == ":" || "${COMP_WORDS[i-1]}" == ":" ]]; do
        full="${COMP_WORDS[i-1]}$full"; (( i-- ))
    done
    if [[ "$full" == *:* ]]; then
        local file symprefix
        file="$(_rgit_anchor_file "$full")"; symprefix="${full:$(( ${#file} + 1 ))}"
        case "$cmd" in
            diff|commit|show|blame|log)
                local -a syms=()
                mapfile -t syms < <(_rgit_symbols "$file" "$cmd" "${cdirs[@]}")
                # A plain prefix match: compgen -W would expand $(...) and backticks in names read from the file.
                local s
                COMPREPLY=()
                for s in "${syms[@]}"; do [[ "$s" == "$symprefix"* ]] && COMPREPLY+=("${file}:$s"); done
                if [[ "$full" != "$cur" ]]; then
                    local lead="${full%"${full##*:}"}" n
                    for n in "${!COMPREPLY[@]}"; do COMPREPLY[n]="${COMPREPLY[n]#"$lead"}"; done
                fi
                return 0
                ;;
        esac
    fi

    COMPREPLY=( $(compgen -f -- "$cur") )
}

complete -F _rgit_completion rgit
`

// zshCompletionScript is `rgit completion zsh`'s output. It is a plain
// compadd-based completer rather than the _arguments/_describe machinery,
// since the shape here (one flag list per subcommand, one dynamic lookup)
// does not need it -- see bashCompletionScript's doc comment for the
// dynamic-symbol contract, identical here, including the same restriction
// to diff, commit, show, blame, and log.
const zshCompletionScript = `#compdef rgit
# rgit zsh completion -- generated by ` + "`rgit completion zsh`" + `.
# Load once (after compinit): source <(rgit completion zsh)
# Persist: rgit completion zsh > "$fpath[1]/_rgit", then re-run compinit

_rgit_diff_flags=(` + rgitDiffFlags + `)
_rgit_commit_flags=(` + rgitCommitFlags + `)
_rgit_show_flags=(` + rgitShowFlags + `)
_rgit_blame_flags=(` + rgitBlameFlags + `)
_rgit_log_flags=(` + rgitLogFlags + `)
_rgit_context_flags=(` + rgitContextFlags + `)
_rgit_languages_flags=(` + rgitLanguagesFlags + `)
_rgit_doctor_flags=(` + rgitDoctorFlags + `)
_rgit_completion_flags=(` + rgitCompletionFlags + `)
_rgit_symbols_flags=(` + rgitSymbolsFlags + `)
_rgit_find_flags=(` + rgitFindFlags + `)
_rgit_land_flags=(` + rgitLandFlags + `)
_rgit_release_flags=(` + rgitReleaseFlags + `)

` + completionSymbolsHelper + `
_rgit() {
    local cur cmd d
    local -a cdirs=()
    local -i i
    cur="${words[CURRENT]}"

    # Same walk past the global "-C <path>" options as the bash script's.
    i=2
    while [[ "${words[i]}" == "-C" ]]; do d="${(Q)words[i+1]}"
        if [[ "$d" =~ '^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?(.*)$' ]]; then d="${(P)match[1]}${match[2]}"; fi
        cdirs+=("${d/#\~/$HOME}"); (( i += 2 )); done
    cmd="${words[i]}"

    if (( CURRENT <= i )); then
        if [[ "${words[CURRENT-1]}" == "-C" ]]; then
            _files -/
        else
            compadd -- ` + rgitSubcommands + `
        fi
        return
    fi

    local -a flags
    case "$cmd" in
        diff) flags=("${_rgit_diff_flags[@]}") ;;
        commit) flags=("${_rgit_commit_flags[@]}") ;;
        show) flags=("${_rgit_show_flags[@]}") ;;
        blame) flags=("${_rgit_blame_flags[@]}") ;;
        log) flags=("${_rgit_log_flags[@]}") ;;
        context) flags=("${_rgit_context_flags[@]}") ;;
        languages) flags=("${_rgit_languages_flags[@]}") ;;
        doctor) flags=("${_rgit_doctor_flags[@]}") ;;
        symbols) flags=("${_rgit_symbols_flags[@]}") ;;
        find) flags=("${_rgit_find_flags[@]}") ;;
        land) flags=("${_rgit_land_flags[@]}") ;;
        release) flags=("${_rgit_release_flags[@]}") ;;
        completion)
            flags=("${_rgit_completion_flags[@]}")
            if (( CURRENT == i+1 )) && [[ "$cur" != -* ]]; then
                compadd -- bash zsh fish pwsh
                return
            fi
            ;;
        help)
            if (( CURRENT == i+1 )); then
                compadd -- ` + rgitSubcommands + `
            fi
            return
            ;;
        *) return ;;
    esac

    if [[ "$cur" == -* ]]; then
        compadd -- "${flags[@]}"
        return
    fi

    if [[ "$cur" == *:* ]]; then
        case "$cmd" in
            diff|commit|show|blame|log)
                local file="$(_rgit_anchor_file "$cur")"
                local out
                out="$(_rgit_symbols "$file" "$cmd" "${cdirs[@]}")"
                # Splitting "" with (f) still yields one empty element, not
                # zero -- guard it, or a file with no candidates offers a
                # bare "FILE:". Narrowing candidates against what's already
                # typed after the colon is compadd's own job here, the same
                # as it already is for the flag and subcommand lists above
                # -- zsh's completion system matches added candidates
                # against the current word automatically, unlike bash's
                # compgen, which needs "-- $cur" to do it explicitly.
                if [[ -n "$out" ]]; then
                    local -a syms
                    syms=("${(@f)out}")
                    compadd -P "${file}:" -- "${syms[@]}"
                fi
                return
                ;;
        esac
    fi

    _files
}

(( $+functions[compdef] )) && compdef _rgit rgit
`

// fishCompletionScript is `rgit completion fish`'s output. Unlike bash's
// compgen/COMPREPLY or zsh's compadd, fish has no notion of a per-command
// completion function registered by name -- completions are driven by one
// dynamic candidate generator (__rgit_complete, run for its stdout on every
// tab) registered once via `complete`, so the walk-past-"-C", pick-flags-
// by-subcommand, and dynamic-symbol logic all live inside that one
// function rather than being split across cases the way bash's
// case-driven dispatch is. Flag lists are the same shared constants the
// bash and zsh scripts embed, so completion_test.go's
// TestCompletionFlags_MatchLiveFlagSets already covers fish's flags too --
// there is nothing fish-specific to duplicate a drift guard for.
const fishCompletionScript = `# rgit fish completion -- generated by ` + "`rgit completion fish`" + `.
# Load once:  rgit completion fish | source
# Persist:    rgit completion fish > ~/.config/fish/completions/rgit.fish

function __rgit_diff_flags; string split ' ' -- '` + rgitDiffFlags + `'; end
function __rgit_commit_flags; string split ' ' -- '` + rgitCommitFlags + `'; end
function __rgit_show_flags; string split ' ' -- '` + rgitShowFlags + `'; end
function __rgit_blame_flags; string split ' ' -- '` + rgitBlameFlags + `'; end
function __rgit_log_flags; string split ' ' -- '` + rgitLogFlags + `'; end
function __rgit_context_flags; string split ' ' -- '` + rgitContextFlags + `'; end
function __rgit_languages_flags; string split ' ' -- '` + rgitLanguagesFlags + `'; end
function __rgit_doctor_flags; string split ' ' -- '` + rgitDoctorFlags + `'; end
function __rgit_completion_flags; string split ' ' -- '` + rgitCompletionFlags + `'; end
function __rgit_symbols_flags; string split ' ' -- '` + rgitSymbolsFlags + `'; end
function __rgit_find_flags; string split ' ' -- '` + rgitFindFlags + `'; end
function __rgit_land_flags; string split ' ' -- '` + rgitLandFlags + `'; end
function __rgit_release_flags; string split ' ' -- '` + rgitReleaseFlags + `'; end

# The file of an anchor ends at the first colon after an existing path, else at
# the first colon: symbols carry colons (a:hover, describe:x.it:y).
function __rgit_anchor_file
    set -l parts (string split ':' -- $argv[1])
    set -l first $parts[1]
    for i in (seq 1 (math (count $parts) - 1))
        set -l p (string join ':' -- $parts[1..$i])
        if test -e "$p"
            printf '%s\n' $p
            return
        end
    end
    printf '%s\n' $first
end

# Symbol candidates come from rgit symbols FILE (commit uses --for-commit).
function __rgit_symbols
    set -l c
    for d in $argv[3..-1]
        set c $c -C "$d"
    end
    if test "$argv[2]" = commit
        rgit $c symbols --for-commit "$argv[1]" 2>/dev/null
    else
        rgit $c symbols "$argv[1]" 2>/dev/null
    end
end

function __rgit_complete
    # commandline -opc is every already-typed token including "rgit"
    # itself (tokens[1]) but never the one the cursor is still on -- unlike
    # bash's COMP_WORDS/zsh's words, which include it. That split is why
    # this walk differs from the bash/zsh scripts' own: a trailing,
    # unpaired "-C" (its argument is what cur is completing right now)
    # must not be mistaken for an already-consumed pair.
    set -l tokens (commandline -opc)
    set -l cur (commandline -ct)

    set -l i 2
    set -l cdirs
    while test $i -le (count $tokens); and test "$tokens[$i]" = "-C"; and test (count $tokens) -ge (math $i + 1)
        set -l d (string unescape -- $tokens[(math $i + 1)])
        set -l m (string match -r -- '^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?(.*)$' "$d")
        if test (count $m) -eq 3
            set d "$$m[2]$m[3]"
        end
        set cdirs $cdirs (string replace -r -- '^~' "$HOME" "$d")
        set i (math $i + 2)
    end

    if test $i -le (count $tokens); and test "$tokens[$i]" = "-C"
        __fish_complete_directories $cur
        return
    end

    if test $i -gt (count $tokens)
        printf '%s\n' ` + rgitSubcommands + `
        return
    end

    set -l cmd $tokens[$i]
    set -l flags
    switch $cmd
        case diff
            set flags (__rgit_diff_flags)
        case commit
            set flags (__rgit_commit_flags)
        case show
            set flags (__rgit_show_flags)
        case blame
            set flags (__rgit_blame_flags)
        case log
            set flags (__rgit_log_flags)
        case context
            set flags (__rgit_context_flags)
        case languages
            set flags (__rgit_languages_flags)
        case doctor
            set flags (__rgit_doctor_flags)
        case symbols
            set flags (__rgit_symbols_flags)
        case find
            set flags (__rgit_find_flags)
        case land
            set flags (__rgit_land_flags)
        case release
            set flags (__rgit_release_flags)
        case completion
            set flags (__rgit_completion_flags)
            if test (count $tokens) -eq $i; and not string match -q -- '-*' $cur
                printf '%s\n' bash zsh fish pwsh
                return
            end
        case help
            if test (count $tokens) -eq $i
                printf '%s\n' ` + rgitSubcommands + `
            end
            return
        case '*'
            return
    end

    if string match -q -- '-*' $cur
        printf '%s\n' $flags
        return
    end

    # Symbol completion only fires for diff, commit, show, blame, and log -- the
    # four commands that actually take a FILE:SYMBOL anchor, matching the
    # bash and zsh scripts' own restriction.
    if string match -q -- '*:*' $cur; and contains $cmd diff commit show blame log
        set -l file (__rgit_anchor_file $cur)
        for s in (__rgit_symbols "$file" "$cmd" $cdirs)
            printf '%s:%s\n' $file $s
        end
        return
    end

    # No flag, no colon: an ordinary path argument. -f below suppresses
    # fish's own automatic file completion for rgit entirely (it would
    # otherwise layer onto every candidate list above, including the
    # subcommand and flag ones), so it is requested explicitly here instead
    # -- the same fallback bash's "compgen -f" and zsh's "_files" give.
    __fish_complete_path $cur
end

complete -c rgit -f -a '(__rgit_complete)'
`

// pwshCompletionScript is a PowerShell 7 native completer. Native argument
// completers receive the command AST, the current word, and the cursor
// position; the AST supplies already-typed arguments while the current word
// preserves the token being completed.
const pwshCompletionScript = `# rgit pwsh completion -- generated by ` + "`rgit completion pwsh`" + `.
# Load once:  rgit completion pwsh | Invoke-Expression
# Persist:    Add the same command to your PowerShell profile

$rgitSubcommands = '` + rgitSubcommands + `'.Split(' ')
$rgitDiffFlags = '` + rgitDiffFlags + `'.Split(' ')
$rgitCommitFlags = '` + rgitCommitFlags + `'.Split(' ')
$rgitShowFlags = '` + rgitShowFlags + `'.Split(' ')
$rgitBlameFlags = '` + rgitBlameFlags + `'.Split(' ')
$rgitLogFlags = '` + rgitLogFlags + `'.Split(' ')
$rgitContextFlags = '` + rgitContextFlags + `'.Split(' ')
$rgitLanguagesFlags = '` + rgitLanguagesFlags + `'.Split(' ')
$rgitDoctorFlags = '` + rgitDoctorFlags + `'.Split(' ')
$rgitCompletionFlags = '` + rgitCompletionFlags + `'.Split(' ')
$rgitSymbolsFlags = '` + rgitSymbolsFlags + `'.Split(' ')
$rgitFindFlags = '` + rgitFindFlags + `'.Split(' ')
$rgitLandFlags = '` + rgitLandFlags + `'.Split(' ')
$rgitReleaseFlags = '` + rgitReleaseFlags + `'.Split(' ')

Register-ArgumentCompleter -Native -CommandName rgit -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)

    $elements = @($commandAst.CommandElements)
    $arguments = [System.Collections.Generic.List[string]]::new()
    $currentIndex = -1

    for ($elementIndex = 1; $elementIndex -lt $elements.Count; $elementIndex++) {
        $element = $elements[$elementIndex]
        if ($element.Extent.StartOffset -gt $cursorPosition) {
            break
        }

        if ($element.Extent.StartOffset -le $cursorPosition -and $cursorPosition -le $element.Extent.EndOffset) {
            $currentIndex = $arguments.Count
            [void]$arguments.Add([string]$wordToComplete)
        } else {
            [void]$arguments.Add([string]$element.Extent.Text)
        }
    }

    if ($currentIndex -lt 0) {
        $currentIndex = $arguments.Count
        [void]$arguments.Add([string]$wordToComplete)
    }

    function Emit-Completion {
        param([string]$Text)

        if ($Text.StartsWith([string]$wordToComplete, [System.StringComparison]::OrdinalIgnoreCase)) {
            [System.Management.Automation.CompletionResult]::new(
                $Text,
                $Text,
                [System.Management.Automation.CompletionResultType]::ParameterValue,
                $Text)
        }
    }

    function Complete-Paths {
        try {
            $pathPrefix = Split-Path -Parent $wordToComplete
            foreach ($item in @(Get-ChildItem -Path ("{0}*" -f $wordToComplete) -Force -ErrorAction SilentlyContinue)) {
                $completionText = if ([string]::IsNullOrEmpty($pathPrefix)) {
                    $item.Name
                } else {
                    Join-Path -Path $pathPrefix -ChildPath $item.Name
                }
                Emit-Completion -Text $completionText
            }
        } catch {
            return
        }
    }

    $commandIndex = 0
    $cdir = $null
    while ($commandIndex -lt $arguments.Count -and $arguments[$commandIndex] -eq '-C') {
        if ($currentIndex -eq $commandIndex) {
            break
        }
        if ($currentIndex -eq ($commandIndex + 1)) {
            Complete-Paths
            return
        }
        if ($commandIndex + 1 -lt $arguments.Count) {
            $cdir = $arguments[$commandIndex + 1]
        }
        $commandIndex += 2
    }

    if ($commandIndex -ge $arguments.Count) {
        return
    }

    $command = $arguments[$commandIndex]
    if ($currentIndex -le $commandIndex) {
        foreach ($subcommand in $rgitSubcommands) {
            Emit-Completion -Text $subcommand
        }
        return
    }

    $flags = @()
    switch ($command) {
        diff { $flags = $rgitDiffFlags }
        commit { $flags = $rgitCommitFlags }
        show { $flags = $rgitShowFlags }
        blame { $flags = $rgitBlameFlags }
        log { $flags = $rgitLogFlags }
        context { $flags = $rgitContextFlags }
        languages { $flags = $rgitLanguagesFlags }
        doctor { $flags = $rgitDoctorFlags }
        symbols { $flags = $rgitSymbolsFlags }
        find { $flags = $rgitFindFlags }
        land { $flags = $rgitLandFlags }
        release { $flags = $rgitReleaseFlags }
        completion {
            $flags = $rgitCompletionFlags
            if ($currentIndex -eq ($commandIndex + 1) -and -not $wordToComplete.StartsWith('-')) {
                foreach ($shell in @('bash', 'zsh', 'fish', 'pwsh')) {
                    Emit-Completion -Text $shell
                }
                return
            }
        }
        help {
            if ($currentIndex -eq ($commandIndex + 1)) {
                foreach ($subcommand in $rgitSubcommands) {
                    Emit-Completion -Text $subcommand
                }
            }
            return
        }
        default { return }
    }

    if ($wordToComplete.StartsWith('-')) {
        foreach ($flag in $flags) {
            Emit-Completion -Text $flag
        }
        return
    }

    # The file ends at the first colon after an existing path, else the first
    # colon: symbols carry colons (a:hover, describe:x.it:y).
    $colon = $wordToComplete.IndexOf(':')
    for ($at = $colon; $at -ge 0; $at = $wordToComplete.IndexOf(':', $at + 1)) {
        if (Test-Path -LiteralPath $wordToComplete.Substring(0, $at)) {
            $colon = $at
            break
        }
    }
    if ($colon -ge 0 -and $command -in @('diff', 'commit', 'show', 'blame', 'log')) {
        $file = $wordToComplete.Substring(0, $colon)
        $symbolArgs = @()
        if ($cdir) {
            $symbolArgs += @('-C', $cdir)
        }
        $symbolArgs += 'symbols'
        if ($command -eq 'commit') {
            $symbolArgs += '--for-commit'
        }
        $symbolArgs += $file

        try {
            $symbols = @(& rgit @symbolArgs 2>$null)
        } catch {
            return
        }

        foreach ($symbol in $symbols) {
            Emit-Completion -Text ('{0}:{1}' -f $file, $symbol)
        }
        return
    }

    Complete-Paths
}
`
