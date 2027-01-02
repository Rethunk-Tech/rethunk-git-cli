# Usage

Command reference. Internals: [`AGENTS.md`](../AGENTS.md). Anchors:
[`ANCHORS.md`](ANCHORS.md).

## Commands

```console
$ rgit diff
  auth.go      ValidateToken       +12/-3
               oldHelper           DELETED  +0/-14
               @imports            +1/-0
               (unanchorable)      +2/-0   -> use --file auth.go
  Makefile     (no symbols)        +2/-0
  newfile.go   @header             +2/-0
               NewFunc             +13/-0
  config.ini   (untracked)         +4/-0   -> use --file config.ini
  script.sh    (mode 644->755)     +0/-0   -> use rgit commit script.sh
  logo.png     (binary)            -/-

$ rgit commit -m "auth: reject expired tokens" \
    auth.go:ValidateToken auth.go:@imports
```

An untracked file with a grammar attributes per symbol. `config.ini` and
binaries collapse to one `(untracked)` row.

## Global flags

`-C <path>` **before** the command. `--version` only before the command (or
as `rgit version`). `--json` and `-h`/`--help` before or after it.

`--json` prints one object on stdout (`diff`, `commit`, `log`, `context`,
`languages`, `doctor`, `symbols`, `find`, `land`) and nothing else there (`release` takes no `--json`). Human narration
stays on stderr. Other commands: 129. Envelope:
[`CODES.md`](CODES.md#output-records).

`-C <path>` is `git -C`: discover the repo from there; relative pathspecs
and anchors resolve against it. Must precede the command — `git commit -C`
already means reuse a message. Repeats accumulate (`-C a -C b` is
`-C a/b`); `-C ""` is a no-op. Missing argument: 129. Unenterable: 128.
Glued `-C<path>` is 129, as in git.

## Argument shape

Positionals carry pathspecs, revisions, and anchors. `--file` and `--sym`
are explicit equivalents.

Git pathspec magic is **leading**-colon. An interior colon is free for
`FILE:NAME`.

**For `diff`, a bare `A..B` or `A...B` is pulled out before the table.**
`git rev-parse --verify` fails on range syntax. Only a token that is not
an existing worktree/index/HEAD path is a range — `../shared/util.go`
contains `..` and is a path. At most one range; a second is 129. `--range`
is the explicit form and exclusive with the positional. An omitted range
endpoint defaults to `HEAD`, as in git. `REV^!` is `REV^..REV`.

First match wins:

| # | Test | Result |
| --- | --- | --- |
| 1 | After `--` | Pathspec, always |
| 2 | Starts with `:` | Git pathspec magic, verbatim |
| 3 | *(`diff` only)* `git rev-parse --verify` | Revision or `rev:path` |
| 4 | Path in worktree, index, HEAD, or either end of a range, or a wildcard matching a tracked path | Pathspec |
| 5 | Splits at some `:` into existing path + name, last colon first | Symbol anchor |
| 6 | None | Error listing each try |

`src/notes:draft.md` exists → rule 4. `auth.go:ValidateToken` does not →
rule 5. Force with `--sym` or `--file` when both exist.

Rule 5 tries the **last** colon first, then leftwards — a path containing
a colon still splits as before; a *name* containing one
(`s.css:a:hover`) still resolves. Rule 3 splits at the **first** colon
(`HEAD~1:f.go`).

**Exactly two `rev:path` positionals naming the same path** compare that
file across revisions: `rgit diff HEAD~1:auth.go HEAD:auth.go`. Combining
with `--file`, `--staged`/`--unstaged`, a range, or bare revisions is 129.
A single unpaired `rev:path` is 129.

**Paths are relative to the cwd, not the repo root.** Leading-colon magic
(`:/`, `:(top)`) is root-relative. Output is always root-relative.

```console
rgit commit -m "chore: bump deps" package.json bun.lock
rgit commit -m "fix(auth): reject expired" auth.go:ValidateToken auth.go:@imports
rgit commit -m "docs: note expiry" README.md auth.go:ValidateToken
rgit diff main...HEAD -- src/
rgit commit -m "chore: format" 'src/*.go'
rgit commit -m "chore: sweep" . ':(exclude)docs/*'
rgit diff ':/src'
```

## Diff scope

Default is **everything committable**: staged + unstaged vs `HEAD`, plus
untracked — `git diff HEAD` ∪ untracked, **not** `git diff`.

| Scope | Flag | Git equivalent |
| --- | --- | --- |
| Everything committable (default) | — | `git diff HEAD` + untracked |
| Unstaged only | `--unstaged` | `git diff` |
| Staged only | `--staged` / `--cached` | `git diff --staged` |
| Revision range | positional or `--range` | `git diff A..B` / `A...B` |

`--sym` / `--file` filter; `--sym` omits `(unanchorable)` in that file.
Filter matches the resolved canonical form.
For a wrapped TypeScript function alias or grouped CSS/SCSS selector, the
shared declaration is reported under its first name; filtering by any name
in the group selects that row.

No commits yet: default scope falls back to the empty tree; `commit`
writes the root commit. A directory target also stages untracked files
beneath it; the root target (`.`, `:/`) stays tracked-only and warns with the
untracked files it skipped, so name them or their directories (a fresh
repo's first commit needs that).

## Output

Aligned layout by default. `--porcelain` is
[`CODES.md`](CODES.md#output-records). `[ts-only] no live language server
reached in time; extents unverified` prints once per `commit` invocation,
not once per row. `diff` never dials a language server.

A `chmod +x` with no content edit is `MODE`. Stage with a pathspec;
`--sym` cannot express it.

JSON, JSONC, JSON5, YAML, and TOML files render as one path row: `commit`
refuses `FILE:key` on those files, so the listing names the path instead.

`--sym FILE:member` on a member of a container new to `HEAD` warns:
`commit` would stage the whole container
([`ANCHORS.md`](ANCHORS.md#qualification)). The unfiltered listing does
not.

`-p`/`--patch` appends git's own patch after the report. Exclusive with
`--porcelain`.

With `--sym` or a bare anchor (and no pathspec), `-p` instead prints the patch
between each file's base blob and the blob `rgit commit FILE:SYMBOL` would
stage, so it shows only the named symbols. This holds for the default and
`--unstaged` scopes (base HEAD and the index). `--staged`, ranges and
revisions print git's own patch (colour off) cut to the hunks that overlap the named symbols.

## Show

```console
$ rgit show auth.go:ValidateToken
func ValidateToken(tok string) error {
 if tok == "" {
  return ErrEmpty
 }
 return nil
}

$ rgit show --source v1.4.0 auth.go:ValidateToken | diff - <(rgit show auth.go:ValidateToken)
```

Writes the resolved extent, no added newline. One anchor, no
`--porcelain`: raw bytes. Several: `FILE:ANCHOR<TAB>NBYTES`
then exactly those bytes. `--porcelain` forces framing for one too
([`CODES.md`](CODES.md#rgit-show---porcelain)). All anchors resolve before any write.

Default source: worktree, else `HEAD`. `--source <rev>` reads `<rev>:FILE`
(both spellings). Unknown revision: 128. Path absent at a known
revision: 3. Current name only unless `--follow-rename`, which prints the
oldest segment (same walk as `blame`/`log`). Combined with `--source`,
the walk starts at that revision. A plain path or zero anchors: 129.
Unresolvable anchor: 3/4/9, never a whole-file dump. Nothing is written.
One `--source` per invocation.

## Blame

```console
$ rgit blame auth.go:ValidateToken
^1a2b3c4 (Alice Example 2024-01-15 10:00:00 -0800  9) func ValidateToken(tok string) error {
 5d6e7f8 (Bob Example   2024-03-02 14:22:11 -0800 10)     if tok == "" {
 ...

$ rgit blame --source v1.4.0 auth.go:ValidateToken
```

`git blame -L start,end -- FILE` on the resolved extent. Worktree when
present, else `HEAD`. `--source` as `show`. `--follow-rename` uses the
rename-boundary walk and reads committed blobs. Combined with `--source`,
the walk starts at that revision. Unresolvable: 3/4/9, never a
whole-file blame.

`-p` is `--porcelain` (git blame's meaning, not patch). `--porcelain`
passes through to `git blame --porcelain`. `-w`, `-M[N]`, `-C[N]`, `-e`, `-s`,
`-l`, `-t`, `-f`, `-n`, `-c`, `--root`, `--line-porcelain`, `--date=FORMAT`,
`--since=DATE`, `--ignore-rev REV` and `--ignore-revs-file FILE` are
forwarded to `git blame` as typed and as often as typed (`-C -C -C` is git's
third level). Several anchors
are blamed one after another, stopping at the first that fails.

## Log

```console
$ rgit log auth.go:ValidateToken
a1b2c3d fix(auth): reject expired tokens
9e8f7d6 feat(auth): add ValidateToken
```

`git log -L start,end:FILE` — one record per touching commit, newest
first. **Patch-free by default**; `-p`/`--patch` is git's own `-L` output.
`--since`/`--until`, `-n`/`--max-count`, and `--follow-rename` combine;
each rename segment gets the same filters.

Resolved against **`HEAD`**, not the worktree. `--source <rev>` resolves
at that revision and starts `git log -L` there. Combined with
`--follow-rename`, the walk starts at that revision and still
re-resolves at each later rename. `git log -L` can lose a rename that
also moves the symbol; `--follow-rename` re-resolves at each boundary.
Query the current name. [`LIMITATIONS.md`](LIMITATIONS.md#history-across-renames).

`--porcelain`: `HASH<TAB>SUBJECT`. `--json`: one object, each commit with
`author` and `date`. Each exclusive
with the other and with `-p`. [`CODES.md`](CODES.md#output-records).

### Log across renames

```console
$ rgit log new.go:Foo --follow-rename
b6f3975 edit
2793187 rename + reorder
c8fdd8a init
```

Continues past a rename that plain `log FILE:SYMBOL` stops at. One parse
per rename. [`LIMITATIONS.md`](LIMITATIONS.md#history-across-renames).

### Log by date and path

```console
$ rgit log bun.lock
a1b2c3d chore: bump lockfile
9e8f7d6 chore: add lockfile

$ rgit log --since=2024-01-01 -n 5 -- src/auth
a1b2c3d fix(auth): reject expired tokens
```

Path positionals (with or without `--since`/`--until`) and no
`FILE:SYMBOL` select ordinary git history — same six-rule table, so
`src/notes:draft.md` stays a pathspec. Dates are forwarded unparsed.
With no argument at all, `log` is plain `git log`: the repository's history.

A positional that is not an existing path but resolves as a revision or
an `A..B`/`A...B` range selects the history walked, as in `git log`. A
deleted file is still a path. Anything else is 129.

`--follow` is git's `--follow` on exactly one path (else 129). A
`FILE:SYMBOL` does not accept `--follow`; that form uses `--follow-rename`.
`-n`/`--max-count` limits either form; `-N` is the same count.
A path form given `--follow-rename` or `--source` is 129 ("needs FILE:SYMBOL;
for a path use `--follow`"); an anchor given `--follow` is 129 too.

Several `FILE:SYMBOL` anchors run one after another under a `FILE:SYMBOL`
header line. With `--porcelain` each record leads with `FILE:SYMBOL<TAB>`
instead of a header, and `--json` records carry an `anchor` field. A single
anchor is unchanged.

Forwarded to git unchanged in both forms: `-S STRING`, `-G REGEX`,
`--skip=N`, `--committer=PATTERN`, `--no-merges`, `--merges`, `--reverse`,
`-i`, `--all`. `--after`/`--before` are `--since`/`--until`; `--oneline`
is accepted and changes nothing. A flag git refuses beside `-L` is git's
refusal.

`--author=PATTERN`, `--grep=PATTERN` (each repeatable) and `--first-parent`
filter either form, forwarded to git. A count, date or filter with no path
lists the whole repository's history.

```console
$ rgit log v1.4.0..HEAD auth.go:ValidateToken --author=Alice
a1b2c3d fix(auth): reject expired tokens
```

One `A..B`/`A...B` beside `FILE:SYMBOL` walks that range; the anchor is
resolved at `B`. With `--source` or `--follow-rename`: 129.

## Context

One-call orientation. It never dials a language server, so it emits no
`W ts-only` record and no extent-disagreement warnings (`rgit commit` still
cross-checks); it costs milliseconds on a dirty tree
instead of 1-2s. `--json` is that stream as one object
([`CODES.md`](CODES.md#rgit-context---json)). `--brief` prints the `B`
record with dirty and untracked file counts appended as two extra fields,
and omits every other record. Any other argument is 129. Grammar:
[`CODES.md`](CODES.md#rgit-context).

**Capped at 16 KiB.** `B`/`H`, then `S`, `W`, `F` (survive first), then
`T`, then `C` (last 20). Trailing `X` names withheld rows. `--json`
encodes what the cap kept; the JSON text is not measured against 16 KiB.

## Help

`rgit --help` / `-h` / `help` print the command list on stdout and exit 0.
`rgit help <command>` prints that command's `--help` text and exits 0.
`rgit help --help` and `rgit help -h` stay the top-level listing. An
unknown `rgit help frobnicate` is 129 and names the command.
`diff` and `commit` `--help`/`-h` are generated from the flag set. Other
commands print hand-written usage. A bare `rgit` is 129, not help.

`rgit --version` and `rgit version` print `rgit <version>` first and exit 0:

```console
$ rgit --version
rgit v4.0.0
optional grammars: sql
built with go1.27.1, linux/amd64
```

Stamped via `-ldflags "-X main.version=vX.Y.Z"`. Else the toolchain
embed: `go build` in a checkout reports `git describe --tags --always
--dirty`. Neither: `dev`. Scripts
parse the first line only. Line 2 is gated grammars; line 3 is
toolchain/platform.

## Languages

Lists every compiled grammar. SQL is `-tags rgit_sql`
([`INSTALL.md`](INSTALL.md#sql-support)). `--version` line 2 names the
same gated grammars.

```console
$ rgit languages
css         .css
go          .go
html        .html .htm
json        .json
json5       .json5
jsonc       .jsonc
markdown    .md .markdown .mdx
python      .py .pyi
rust        .rs
scss        .scss
shell       .sh .bash
sql         .sql                     (build-tag gated)
toml        .toml
tsx         .tsx .jsx .js .mjs .cjs
typescript  .ts .mts .cts
yaml        .yaml .yml
zsh         .zsh .zshrc .zshenv .zprofile
```

Sample is a `-tags rgit_sql` build. `--porcelain` /
`--json`: [`CODES.md`](CODES.md#rgit-languages---porcelain). Exclusive
(129). `CROSS-CHECK` is compile-time wiring (`wired` / `ts-only` for
TOML, SQL, JSON5). A `.sql` anchor without the tag is exit 9 and names
the tag.

**`--in-repo`** lists grammars with a matching file in this repo
(advisory). Extension-then-shebang; tracked files sample `HEAD` when the
worktree copy is gone; untracked (not ignored) count. Requires a git
repo.

## Doctor

Reports git on `PATH` and its version vs
[`INSTALL.md`](INSTALL.md#prerequisites), `gate` and `gh` (optional; `land`
runs the first and reads branch rules and opens PRs with the second), the tree-sitter CLI, language
servers on `PATH`, and the `languages` listing. A warning row `TOOL (lags clone)` appears when an installed
rgit, repo-ops, gate, canon or bosun is older than the newest `v*` tag of its clone under
`/usr/local/src/com.github/<Org>/<repo>`, with the reinstall command where the clone documents one (a
missing tool or clone is skipped). Exits 0 unless rgit
cannot function — a missing server, CLI, or below-floor git is
informational.

In a repository with a `lefthook.yml`, a `git hooks` row (kind `env`) is `MISSING` when `lefthook` is not
on `PATH` or a hook the file declares is not installed where git looks (`core.hooksPath`, or the common
git folder for a linked worktree). The detail names the command to run; `doctor` changes nothing.

`--porcelain` / `--json`: [`CODES.md`](CODES.md#rgit-doctor---porcelain).
Exclusive (129). No grammar rows — `languages --porcelain` owns those.

**`--deep`** dials each on-PATH server (same handshake as `commit`)
and appends `(reachable)` or `(degraded -- handshake timed out or
unanswered)`. Not the default. A server not on `PATH` is never dialed.

## Symbols

```console
$ rgit symbols auth.go
ValidateToken

$ rgit symbols --with-lines auth.go
12,27<TAB>ValidateToken
```

Lists resolvable symbols from the worktree, or `HEAD` if the worktree
copy is gone. A directory argument expands to the tracked and
untracked-not-ignored files beneath it (unsupported ones skipped silently)
and prefixes `FILE<TAB>` like several files do. Path in neither: error. A symlink, gitlink, binary, or
other special path is exit 10, as `commit` is — the target's declarations
are not listed under the link. `--for-commit` omits structured-data
symbols `commit` refuses; a supported structured-data file still exits 0
with no output.

`--with-lines` is git's `-L` range
([`CODES.md`](CODES.md#rgit-symbols---with-lines)). Several files prefix
`FILE<TAB>` as `grep` does; `--with-filename` forces it for one.
`--limit N` caps the listing; `--match REGEX` keeps names that match;
`--source REV` lists the file as of REV (files only, no directory expansion).
`--porcelain` is NUL-terminated. `--json`:
[`CODES.md`](CODES.md#rgit-symbols---json). Exclusive with `--porcelain`
(129). All files resolve before any write. Filter and limit apply after
that, to the combined listing.

No file argument: usage on stderr, 129. Unreadable: 128. Unsupported
language: 9. Binary: 10.

When `core.ignorecase` is true, extension lookup is case-insensitive for
`symbols`, `find`, `commit`, `diff`, `show`, `blame`, `log`, and `languages`; the path is
unchanged.

## Find

```console
$ rgit find parseShell
internal/app/parse.go:40-88 function parseShell
func parseShell(args []string) { ... }
```

Finds declared symbols matching `QUERY` in tracked and untracked-not-ignored files
under each `DIR` (default: the repository root of `-C` or cwd); a file path
as `DIR` searches that file alone, including extensionless
shebang scripts the way `symbols` does. Match order: exact name,
case-insensitive exact, prefix, substring, subsequence (fuzzy: `prsShl`
matches `parseShell`). A query with a dot also matches `Receiver.Method` /
`Class.method`.

`--bodies N` (default 3) prints each hit's own bytes — the same extent
`show` would — for the top N hits; remaining hits print the header only.
`--limit N` (default 20) caps the listing and stops parsing once that many
exact-name hits exist; until then every listed grammar file is read.
`--names` prints header lines only. `--json`: [`CODES.md`](CODES.md#rgit-find---json).

Header line: `path:start-end kind name`. Exit 0 with hits, 1 with none
(stderr names the dirs searched and the file count). No query: 129.
Does not start language servers. Tracked symlinks and other special
paths are skipped rather than searched through their target.

## Land

```console
$ rgit land --repos ~/src/foo ~/src/bar
/src/foo: pushed 3f2a9c1d0e5b7a8c9d0e1f2a3b4c5d6e7f8a9b0c
/src/bar: PR https://github.com/acme/bar/pull/12 (queued)

$ rgit land --branch feat --push
removed worktree /tmp/feat
deleted branch feat
/src/foo feat abcdef1 ~/.cache/land-branch/foo-feat-1234.log direct
```

Runs each repo's full gate (`gate` in the repo directory) on HEAD, then pushes
its ahead commits on the default branch: a direct push when
branch rules allow it, otherwise a timestamped `land/` branch, PR, and
merge or merge-queue request.

- **Default branch:** the remote's recorded HEAD (`refs/remotes/REMOTE/HEAD`); failing that, the HEAD the
  remote reports, which is then recorded; with no remote, or an empty one, the branch the main checkout
  is on; last, `init.defaultBranch`, `main` or `master` if that branch exists. REMOTE is the current
  branch's remote, else `origin`, else the only remote.
- **First push:** a default branch with no upstream is gated and published (`DIR: pushed SHA (first push,
  upstream set)`) when the remote (the branch's, else `origin`, else the only one) does not have that
  branch yet. If the remote already has it, the repo is skipped (exit 14) with the
  `git branch --set-upstream-to` command to run; a GitHub ruleset that blocks creating the branch skips
  it too, named, before the gate. `--sha` and `release` take the same route.
- **Push remote:** where a bare `git push` of the default branch goes: `branch.<default>.pushRemote`, then
  `remote.pushDefault`, then the branch's upstream remote, then `origin`. Rules, PRs and the push use it
  (a remote under another name replaces `origin` in the `origin moved` line); ahead and behind are counted
  against the upstream. A changed submodule pin must be on a branch or tag of the submodule's own remote.
- **Rules lookup:** if the `gh` lookup fails, the last successful one (cached in `~/.cache/rgit/github-settings.json`) is used, with a warning.
- **Skips:** dirty or off-default repos are skipped (exit 14); untracked, non-ignored files make the repo red, since the gate would run with them; a repo with nothing to push is skipped with exit 0.
- **Catch-up:** before anything else, each repo on a clean default branch that is behind its
  remote and not ahead is fast-forwarded and `make install`ed, printing
  `DIR: caught up to SHA`, plus `(merged PR #N)` when a new commit subject
  carries `#N` (a rebase-merged PR has none); a diverged or dirty branch is
  left alone.
- **Diverged:** a default branch that is both ahead and behind is rebased onto its
  upstream before the gate; a conflicting rebase is aborted and the repo skipped
  (exit 14).
- **PRs:** bosun watches each open PR (nomad-hud records the PR line).
- **`--jobs N`:** lands up to N repos at once (default: a quarter of the CPUs, at least 2); N must be a positive integer.
- **Time limits:** a gate that runs past 30 minutes, or a `gh` or `make` call past 5 minutes, is
  killed so it cannot hold the land lock; the failure says so (`gate exceeded the 30m land limit; killed`).
- **`--install`:** runs `make install`
  from each directly pushed, clean HEAD after every repo in the run has
  been pushed. A merged or queued PR is not installed. No Makefile, or a
  Makefile with no `install` target: one skip line naming the reason.
  Success: `DIR: installed <describe>`. Install failure: the failing tail,
  exit 5.

A push rejected because origin moved is never rebased and retried: land
exits 1 with `DIR: error: origin moved; nothing pushed, re-run` on stderr (`origin moved
during the gate` with `--branch`), since the commit that would go out is not
the one that was verified. Success prints the pushed SHA.

The gate runs before any push, PR or queue step. A red gate pushes nothing
for that repo: its line is `DIR: red (gate failed: NAMES; log PATH)` and land
exits 1. If HEAD moved while the gate ran, nothing is pushed
(`HEAD moved during the gate; nothing pushed, re-run`); if the gate edited tracked
files or left new untracked ones, nothing is pushed and the line names them (`gate modified tracked files (NAMES)`,
`untracked files appeared during the gate (NAMES)`). `--no-gate` skips the
gate, for callers that already gated the commit.

`--sha SHA` lands that one ahead commit (an ancestor of HEAD, not yet
upstream) instead of HEAD, by the same direct, PR or queue route. It
neither rebases nor resets: the checkout may be dirty and newer local
commits stay local. Not with `--branch`. A gate can run only on the checkout,
so `--sha` is gated when SHA is HEAD and the tracked tree is clean, and is
refused otherwise (red, exit 1) unless `--no-gate` is given.

`--catch-up` runs only the catch-up step per repo (no gate, push or PR, and no install unless `--install` is given) and takes only `--repos`, `--json` and `--install`. It exits 0 when there is nothing to do and 5 when an install failed; `--json` prints `{"repos":[{"repo":DIR,"moved":BOOL,"head":SHA}]}`.

`--dry-run` prints each repo in run order with its route (push, PR or queue), gate status
(`would run`, `would reuse pass`, or skipped under `--no-gate`) and ahead commits, then exits 0
without catch-up, gate or push; `--json` prints the same as one object. It combines only with
`--repos`, `--no-gate` and `--json`. Each real land also applies the [conflict marker refusal](#conflict-markers), skipped by `--allow-conflict-markers`. A repo whose `package.json` or `go.mod` change pins another
run repo's unpushed commit by SHA runs after that repo, and is skipped if that repo is red.

`--branch BR` lands local branch BR onto the default branch in one repo
(`--repos DIR` or the current directory). Run from a linked
worktree, BR's own included, it lands in that repo's main checkout; a worktree of a
bare repository is refused (exit 129), since there is no checkout to fast-forward.

- **Default:** the rebase, gate, and local fast-forward,
  then stop: no push, `land/` branch, or PR;
  `--install` still runs `make install`. Last stdout line:
  `<repo> <branch> <sha> <gate log> local`.
- **Dirty checkout:** it rebases onto the local
  default branch whether or not the checkout is dirty, so unpushed
  default-branch commits stay in the base, and it fast-forwards a dirty
  checkout when the dirty files are not ones the branch changes.
- **`--push`:** takes the push route instead (direct, PR, or queue); the last
  line ends `<direct|PR|queue>`. Without `--branch`, `--push` is usage
  (`--push needs --branch`).
- **Several branches:** repeat `--branch` to land several locally behind
  one gate: each is rebased in the order given onto the one before, the gate runs
  once on the last (which holds them all), and a rebase conflict (exit 2, the
  branch named) or red gate (exit 3, naming the last branch) merges nothing; if
  the default branch moves during the gate, land refuses the fast-forward (exit
  15, the new commits named) and restores the branch tips as a red gate does; on
  green each branch's worktree and branch go, one summary line per branch. Not
  with `--push`.

| Condition | What happens |
| --- | --- |
| BR pushed and its worktree clean | Linked worktree removed (`git worktree remove`); local BR deleted (`git branch -d`); stdout `removed worktree PATH`, `deleted branch BR` |
| BR's pre-existing worktree holds ignored files | Removed with `git worktree remove --force` only when BR is an ancestor of the default branch (local or remote) and the worktree has no tracked or untracked changes, no stash for BR, and no process (`/proc/*/cwd`, this one included) has its cwd in it. Otherwise kept, and stderr names the reason |
| `--keep-worktree` | Neither the worktree nor BR is removed |
| Dirty worktree, red gate, rebase conflict, or queued-not-merged PR | Worktree and branch left in place |
| Dirty main | Default (local): fast-forwarded when the dirty files are not ones BR changes; otherwise exit 13 naming the overlap. `--push`: left alone; BR rebased onto `origin/<default>` in BR's worktree and pushed from there |
| Clean main | Must be on the default branch; BR rebased onto it, fast-forwarded, and (with `--push`) pushed |
| Before `gate -C <worktree>` | Ignored untracked `.env`, `.env.local`, `.env.*.local` in the main checkout are symlinked into the worktree at the same relative path when that path is absent; links removed after the gate, success or fail. `.env.example` and tracked files are left alone |

| Failure | Stderr | Exit |
| --- | --- | --- |
| BR's worktree has uncommitted changes | the worktree and the files | 14 |
| The gate edited tracked files, left untracked ones, or HEAD moved during it | the files | 14 |
| Rebase conflict | `conflict: hand to solver`, the worktree and the conflicting files | 2 |
| `gate -C <worktree>` red | log path and last 40 lines | 3 |
| Merge queue that does not enqueue | names the branch | 4 |
| `--install` failure | the failing tail | 5 |
| Local ff-merge refused: the dirty checkout edits files BR changes | the overlapping paths | 13 |
| Default branch moved during the gate | the new commits; rerun | 15 |

## Restore lockfiles

`rgit restore-lockfiles` restores each tracked lockfile (`go.sum`, `go.work.sum`, `bun.lock`,
`bun.lockb`, `yarn.lock`, `package-lock.json`, `npm-shrinkwrap.json`, `pnpm-lock.yaml`,
`Cargo.lock`, `uv.lock`, `poetry.lock`) that has an unstaged change, as resolver churn from an
unrelated command leaves. It keeps one whose manifest is modified, staged or untracked at or
below its directory, and leaves alone a lockfile that is staged, deleted, unmerged or untracked.
Do not run it when the lockfile change is the work, such as an update within existing ranges.

## Set up a worktree

After `git worktree add`, `rgit -C <worktree> setup-worktree` symlinks each ignored
`node_modules` of the main checkout and copies its ignored `.env`, `.env.local` and
`.env.*.local` files. Whatever is already there stays. A `node_modules` is skipped when its
`package.json` has `link:` dependencies, or when git would not ignore the symlink (the pattern
`node_modules/` matches only a directory). It refuses the main checkout.

## Release

```console
$ rgit release v1.3.0 --repo ~/src/foo
/src/foo: bumped package.json version
/src/foo: bumped CHANGELOG.md heading
/src/foo: pushed 3f2a9c1d0e5b7a8c9d0e1f2a3b4c5d6e7f8a9b0c
/src/foo: tagged v1.3.0 at 3f2a9c1d0e5b7a8c9d0e1f2a3b4c5d6e7f8a9b0c
/src/foo: installed make install
```

One call per version (`vX.Y.Z` or `vN.M`): bump, commit `chore(release): vX.Y.Z`, `land` (gate, direct
push), annotated tag on the pushed commit, push the tag, `make install` as
`land --install` does. Refused (14) before any change when the tag exists locally
or on the remote, tracked files are dirty, HEAD is not the default branch, it is
behind its upstream, or `CHANGELOG.md` exists with no `## [X.Y.Z]` section yet and
an empty or missing `## [Unreleased]` (the heading matches case-insensitively;
blank lines and `###` headings are not entries). A red gate exits 1 and no tag is
made; the same `rgit release` for that tag then lands the unpushed
`chore(release): TAG` commit, even under later fix commits, without bumping or
committing again. A land that goes to a PR exits 14 before the tag. When the tag
push fails, the local tag stays; the same `rgit release` pushes it (if the tag is on
the pushed `chore(release)` commit) and installs, with no new commit.

A local tag that sits after the unpushed `chore(release): TAG` commit is accepted when every commit
between the two is a dependency bump (subject starting `chore(deps`, `build(deps` or `deps`, or a
commit touching only `go.mod`, `go.sum`, `package.json`, `bun.lock`, `package-lock.json`,
`pnpm-lock.yaml`, `uv.lock`, `pyproject.toml`, `Cargo.toml`, `Cargo.lock` and `CHANGELOG.md`): the
release lands the commits (gate, push) and pushes the tag as it is, with no new release commit and
no tag rewrite, directly or as the plain rerun after `--no-push`. Any other tag position, a tag
not descending from that commit, a non-dependency commit in between, or a tag already on the
remote is refused with the reason.

`--no-push` (or `RGIT_RELEASE_NO_PUSH=1`) does everything but publish: bump, prepare
commands, release commit, the gate on that commit, the annotated local tag and the local
install. The commit push, the tag push and the `[release]` hooks are held, and the last
stderr line says so: `push held: rerun rgit release vX.Y.Z to push vX.Y.Z and run N hook(s)`.
That plain rerun pushes the commit and the tag, then runs the hooks. `--dry-run --no-push`
marks the held steps.

### Release hooks

`.rgit.toml` at the repo root may list commands to run after the tag is pushed:

```toml
[release]
hook = ["packaging/aur/release.sh hook"]
```

An unknown key or a wrong type is refused (129) before any change; no file or no `hook` is the flow above. After the tag push and the install (an install failure does not stop the hooks; it is exit 5 once they pass), each hook runs in order with `sh -c`, from the repo root, stdin `/dev/null`, output on stderr, and `RGIT_RELEASE_VERSION` (no `v`), `RGIT_RELEASE_TAG`, `RGIT_RELEASE_SHA` (the tagged commit), `RGIT_RELEASE_REPO` and `RGIT_RELEASE_REMOTE` set. A hook exiting non-zero stops the rest and exits 1. When HEAD moved past the tagged commit, the hooks committed: those commits are landed (gate, push) once, after the last hook; a dirty tree is land's refusal.

Rerunning `rgit release TAG` resumes at the hooks, skipping bump, commit, land, tag and install, when the tag is on the remote and locally at a `chore(release): TAG` commit that is pushed and in HEAD's history, and also tags and pushes a pushed `chore(release): TAG` commit that has no tag (the PR route). A resume reruns every hook, so hooks must be idempotent, and they commit their own changes. Hooks are committed repo code, trusted like the gate. `--dry-run` prints `would run hook N/M: CMD` and runs nothing.

`prepare` also covers a version `rgit release` has no site for, such as a Claude Code plugin's `.claude-plugin/plugin.json`. A one-line `jq` rewrite is enough, and the file it changes joins the release commit:

```toml
[release]
prepare = ["jq --arg v \"$RGIT_RELEASE_VERSION\" '.version = $v' plugins/NAME/.claude-plugin/plugin.json > plugin.json.tmp && mv plugin.json.tmp plugins/NAME/.claude-plugin/plugin.json"]
```

### Release order of several repos

`rgit release plan REPO...` is read-only and writes nothing. A Go `require` line or `package.json`
dependency that names another listed repo (its `go.mod` module path without `/vN`, or its
`package.json` `name`) is an edge. It prints the levels (leaves first; `cycle: A, B` when there
is one), each repo's newest local `vX.Y.Z` tag and whether the remote has it, each pin that lags the
newest tag of the repo it names (`lag app: pinned v1.0.0 on lib; newest v1.1.0 (local only)`; a
pseudo-version, a non-tag git ref or an older version counts, `link:`/`file:`/`workspace:` pins do
not) and `push X before Y` per edge. Exit 1 when any pin lags or there is a cycle, else 0 (129 with
no repo, 128 for a path that is not a repo). A component named `plan` is therefore not releasable
by name.

```console
$ rgit release plan app lib mid
level 0: lib
level 1: mid
level 2: app
tag lib: v1.1.0 local only (not pushed)
tag mid: v0.1.0 pushed
tag app: none
lag mid: pinned v1.0.0 on lib; newest v1.1.0 (local only)
push lib before mid
push mid before app
```

#### Releasing the whole order

`rgit release run [--push] [--dry-run] [--minor REPO]... REPO...` follows that order. Per layer,
leaves first, each repo with commits since its newest tag gets `rgit release vNEXT --no-push` (gate,
local tag, nothing published). Before the next layer `repo-ops apply --local-tags` runs in each
dependent of a released repo, so its pins follow the unpushed local tag and the bump is committed on
the clone (skipped with a note when `repo-ops` is not on PATH). The first red gate or failed step
stops the run, names the repo and step, leaves everything done local and exits non-zero.

NEXT is the newest tag with its patch raised (`v0.0.1` for an untagged repo); `--minor REPO` raises the
minor instead. There is no automatic bump selection, and `--major` is refused: a breaking release
stays a hand-run `rgit release vN.0.0`. A cycle or a non-repo path is refused. Without `--push` nothing
is pushed; with it, once the chain is green, each released repo is pushed in layer order, one at a time,
by a plain `rgit release vNEXT` (never forced), stopping at the first failure. `--dry-run` lists the
release, apply and push actions in order and changes nothing.

#### Extra version sites

`sites` names files `rgit release` has no built-in site for. Each entry is a `path` (repo-root
relative; a glob such as `.*-plugin/plugin.json` covers several files) plus exactly one of `key`
(a JSON key path, `version` or `meta.version`; the string value is replaced in place, formatting
kept) or `pattern` (a regexp whose first capture group is the version text, for YAML and the like):

```toml
[release]
sites = [
  { path = "skills/manifest.json", key = "version" },
  { path = ".claude-plugin/plugin.json", key = "version" },
  { path = "plugin.yaml", pattern = '(?m)^version:\s*"?([^"\s]*)' },
]
```

Each bumped file is printed (`bumped skills/manifest.json version`) and joins the release commit. A
path with no file, a key that is absent or not a string, or a pattern with no match is refused (14)
before anything changes. Sites also work in a `[release.COMPONENT]` table, still relative to the repo root.

#### Component tags

A repo that releases parts of itself under prefixed tags (`cli-v1.2.3` beside a plain `v1.2.3`) names each part in `.rgit.toml`:

```toml
[release.cli]
tag-prefix = "cli-"
paths = ["cli"]
hook = ["scripts/publish-cli.sh"]
```

`rgit release cli v1.2.3` tags `cli-v1.2.3` (commit `chore(release): cli-v1.2.3`). The component is a separate argument, not parsed from the tag, so a plain `vX.Y.Z` never changes meaning and a typo cannot cut a tag under another prefix. Only the sites and `CHANGELOG.md` beneath each of `paths` (default: the repo root) are bumped, the changelog check and the tag message read the first `CHANGELOG.md` among them, and the Go module major rewrite applies within them. `tag-prefix` is required; `prepare` and `hook` work as above, with `RGIT_RELEASE_TAG` the prefixed tag and `RGIT_RELEASE_VERSION` the bare version. The plain `[release]` keys do not apply to a component, and `tag-prefix` or `paths` there are refused. An unknown component is refused (129) before any change.

The annotated tag's message is `vX.Y.Z`, a blank line, then the body of the
`## [X.Y.Z]` section of `CHANGELOG.md` at the tagged commit; with no changelog or
section it is just `vX.Y.Z`.

Sites bumped when present:

- `package.json` `"version"`
- `pyproject.toml` `[project]`/`[tool.poetry]` `version` (then `uv lock` when `uv.lock` exists)
- `Cargo.toml` `[package]` `version` (then `cargo update -p NAME --offline`; a
  failure only warns, the gate fixes `Cargo.lock`)
- a tracked Go file's `var Version = "..."` whose current value is a version (`1.2.3`, `v1.2`, pre-release allowed; `"dev"` ldflags placeholders are left alone) (`vendor/`, `testdata/` and `third_party/` skipped; more than one remaining file is refused)
- tracked `*.csproj` / `Directory.Build.props` `<Version>` elements (`vendor/`, `testdata/`, `third_party/`, `bin/`, `obj/` skipped)
- tracked `manifest.json` `"version_number"` (Thunderstore, any directory, written `X.Y.Z`)
- `manifest.json` `"version"`, only when the file has `"manifest_version"` (a
  WebExtension)
- tracked `build/config.yml` `info.version` (Wails; any directory, the top-level schema `version:` is left alone; a file without `info.version` is not a site)
- the `| X.Y.x (current) | Yes |` row of `SECURITY.md` (new row inserted, the old one
  loses `(current)`)
- `CHANGELOG.md` `## [Unreleased]` (a dated `## [X.Y.Z]` heading
  goes under a fresh one)

A higher major on a Go module path ending `/vN` rewrites
it to `/vM` in `go.mod` and tracked `.go` files. Every site changed is printed;
with none, `no version site found; tagging only`. Go CLIs versioned from
`git describe` need no file. `--repo PATH` defaults to the current directory. `--dry-run` runs the refusal checks, prints each site with its old and new lines, the land route and the tag, and writes nothing.

## Shell completion

`rgit completion bash|zsh|fish|pwsh` prints a script to stdout.

Completes subcommands, flags, paths, and names after `FILE:` via `rgit
symbols FILE` (or `--for-commit` for `commit`), including names that hold colons (`a.test.ts:describe:x`,
`a:hover`): the file ends at the first colon after an existing path, else the
first colon. Failure (no repo, not on
`PATH`) offers nothing. Install: [`INSTALL.md`](INSTALL.md#shell-completion).

## Flags

`blame`: `-p`/`--porcelain`, `--follow-rename`, `--source`, `-w`, `-M`, `-C`,
`-e`, `-s`, `--date`, `--help`.
`languages`: `--porcelain`, `--json`, `--in-repo`, `--help`.
`log`: `--porcelain`, `--json`, `-p`/`--patch`, `--follow`,
`--follow-rename`, `--source`, `-n`/`--max-count`/`-N`, `--since`/`--until`,
`--author`, `--grep`, `--first-parent`, `--help`.
`show`: `--source`, `--follow-rename`, `--porcelain`, `--help`.
`symbols`: `--for-commit`, `--with-lines`, `--with-filename`,
`--limit`, `--match`, `--source`, `--porcelain`, `--json`, `--help`.
`find`: `--bodies`, `--limit`, `--names`, `--json`, `--help`.
`doctor`: `--porcelain`, `--json`, `--deep`, `--help`.
`context`: `--json`, `--brief`, `--help`/`-h`.
`completion`: `--help`/`-h` plus the shell argument.

| Flag | Behavior |
| --- | --- |
| `--sym FILE:NAME` | Explicit anchor. Repeatable. Also on `show`, `blame` and `log`. |
| `--file PATH` | Explicit pathspec. Repeatable. |
| `--pathspec-from-file FILE` | (`commit`, `diff`) One target per line, or stdin when `-`. Exclusive with `-F -` when both would take stdin (129). |
| `--pathspec-file-nul` | NUL-delimited `--pathspec-from-file`. |
| `-m MSG`, `--message MSG` | Repeatable; values join as blank-line paragraphs. A value may span lines, as in git. |
| `-F FILE`, `--message-file FILE` | Message from file or stdin. Exclusive with `-m`. |
| `-s`, `--signoff` | `Signed-off-by:`. Forwarded. |
| `--no-signoff` | Forwarded; wins over `--signoff` and `commit.signoff`. |
| `--cleanup=MODE` | Forwarded (`strip`, `whitespace`, `verbatim`, `scissors`, `default`). |
| `--allow-empty-message` | Forwarded. |
| `--allow-conflict-markers` | Skip the [conflict marker refusal](#conflict-markers). |
| `--no-edit` | Accepted no-op: rgit never opens an editor. |
| `--trailer TOKEN:VALUE` | Repeatable, forwarded. |
| `--amend` | Amend previous. No `-m`/`-F`: reuse HEAD (`--no-edit`). No targets: amend the index as it stands. |
| `--allow-empty` | Permit no changes; suppresses exit 11. No targets: commit the index; still needs a message unless another auto-message flag is set. |
| `-i`, `--include` | Stage named targets into the index, then commit it (git's `--include`). Needs a target. Exclusive with `--only` and `--stage-only`. The way to take already-staged work along when naming targets. |
| `-o`, `--only` | Commit only the named targets; other staged paths stay. Default when any target is given. Needs a target unless `--amend`. Private index + `rgit-commit.lock`. Another writer moving HEAD mid-commit: 128, nothing committed. |
| `-C <commit>`, `--reuse-message=<commit>` | Git's `--reuse-message`. Exclusive with `-m`. |
| `--reedit-message`, `-c` | Refused (129): they need an editor. |
| `-a`, `--all` | Not supported; name `.` for the tracked-only whole-repo target. |
| `--push` | Removed (129): run `rgit land` after committing. |
| `--stage-only` | Stage into the real index and stop: no message, no hooks. Needs a target. Exclusive with `--include`, `--only`, `--amend`, `--allow-empty`, `-m`/`-F`, `--fixup`, `--squash`, `--reuse-message`. No unstage of one symbol — `git restore --staged FILE` takes the whole file. A path is staged when its index entry differs from the worktree, or is unmerged (a resolved deletion too), even if the worktree equals `HEAD`. If that leaves a stopped rebase, cherry-pick or revert with nothing to commit, a notice names the command that moves on. |
| `--dry-run` | Preview; needs no message. No objects, no staging, no hooks. Same `+N/-M` as `diff`. |
| `-n`, `--no-verify` | Skip hooks. |
| `--fixup <commit>` | Autosquash (`amend:`/`reword:` forwarded). Generates its subject; `-m`/`-F` append. |
| `--squash <commit>` | Same message rule as `--fixup`. |
| `--author <author>` | Forwarded. |
| `--date <date>` | Forwarded. |
| `--reset-author` | Forwarded; git accepts it only with `--amend` or `--fixup=amend:`. |
| `--porcelain` | (`commit`) `H<TAB>SHA` then target records. `--dry-run`: targets only. |
| `--json` | (`commit`) Same facts as `--porcelain` as one object. Omits `sha` when porcelain would omit `H`. A real commit adds `left` (`dirty` paths, `upstream`, `ahead`). Exclusive with `--porcelain` and `-q`. |
| `-q`, `--quiet` | (`commit`) Empty stdout; stderr still carries warnings. |
| `--verbose` | (`commit`) Print hook output even on a successful commit. On success, hooks are otherwise silent. |
| `-S`, `-S<key-id>`, `--gpg-sign`, `--gpg-sign=<key-id>` | GPG-sign. See `-S` parsing below. |
| `--no-gpg-sign` | Override `commit.gpgsign=true`. |
| `--unstaged` | (`diff`) Worktree vs index. |
| `--staged`, `--cached` | (`diff`) Index vs `HEAD`. |
| `--range REVS` | (`diff`) Explicit range. |
| `--porcelain` | (`diff`) TSV records. |
| `--json` | (`diff`) Porcelain rows as one object. Exclusive with `--porcelain`, `-p`, and `--quiet`. |
| `--exit-code` | (`diff`) 1 if committable, 0 if clean. |
| `--quiet` | (`diff`) Implies `--exit-code`, suppresses output. |
| `-p`, `--patch` | (`diff`) Git's patch after the report. Exclusive with `--porcelain` and `--json`. |
| `--stat` | (`diff`) Accepted as a no-op: every row already carries `+N/-M`. |
| `--name-only` | (`diff`) One line per changed file. Exclusive with `--name-status`, `--porcelain`, `--json`, `-p`. |
| `--name-status` | (`diff`) `FILE<TAB>STATUS`, one line per status the file's rows carry. Same exclusions. |
| `-w`, `--ignore-all-space` | (`diff`) Forwarded to git: file totals and the `-p` patch ignore whitespace, and a file whose only change is whitespace is not listed. Per-symbol counts ignore it too, so a symbol changed only in whitespace has no row. |
| `-b`, `--ignore-space-change` | (`diff`) Forwarded to git like `-w`; per-symbol counts ignore changes in the amount of whitespace too. |
| `--ignore-blank-lines` | (`diff`) Forwarded to git for file totals and the `-p` patch. |
| `--color[=WHEN]`, `--no-color` | (`diff`) Forwarded to the `-p` patch only; the report is never coloured. |
| `-U<n>`, `--unified=<n>` | (`diff`) Patch with `n` lines of context; implies `-p`. |
| `-w`, `-M`, `-C`, `-e`, `-s`, `--date FORMAT` | (`blame`) Forwarded to `git blame`. |
| `--porcelain` | (`show`) Length-framed extents. |
| `--with-filename` | (`symbols`) `FILE<TAB>` prefix. |
| `--limit N` | (`symbols`) At most N records, after `--match`. |
| `--match REGEX` | (`symbols`) Keep symbol names matching REGEX. |
| `--source REV` | (`symbols`) List `REV:FILE` instead of the worktree; files only. |
| `--porcelain` | (`symbols`) NUL records. |
| `--json` | Global. One object on stdout for `diff`, `commit`, `log`, `context`, `languages`, `doctor`, `symbols`, `find`, `land`. Before or after the command. Other commands: 129. |
| `land --stream` | With `--json`: JSON lines before the final object. `{"starts":true}` first; `{"start":{"path":P,"step":"gate"}}` or `"step":"push"` as a repo leaves the queue and again as it pushes (a push tried again by another route repeats it); `{"repo":{...}}` as each repo is decided. Only `repo` lines are results. A repo skipped before its gate has no `start` line. Needs `--json`. |
| `--json` | (`symbols`) One object. Exclusive with `--porcelain`. |
| `--bodies N` | (`find`) Print bodies for the top N hits (default 3). |
| `--names` | (`find`) Header lines only. |
| `--limit N` | (`find`) At most N hits, after ranking (default 20). |
| `--json` | (`find`) One object. |
| `--follow-rename` | (`show`, `blame`, `log`) Re-resolve at each rename. Combined with `--source`, starts at that revision. Plain path: 129. |
| `--source REV` | (`show`, `blame`, `log`) Read/blame/walk `REV:FILE`. Unknown rev: 128. Absent path: 3. |
| `--since DATE`, `--until DATE` | (`log`) Date bounds. Forwarded unparsed. |
| `--author PATTERN`, `--grep PATTERN` | (`log`) Author and message filters. Repeatable, forwarded unparsed. |
| `--first-parent` | (`log`) First parent of each merge only. |
| `--follow` | (`log`, path form) Exactly one path (else 129). Not on `FILE:SYMBOL`. |
| `-n N`, `--max-count=N` | (`log`) Cap; under `--follow-rename`, per segment (total may exceed `N`). |
| `--json` | (`log`) `hash`/`subject` object. Exclusive with `--porcelain` and `-p`. |

`commit` needs `-m` or `-F` unless `--amend`, `--fixup`, `--squash`,
`--reuse-message`, `--dry-run`, or `--stage-only`. It needs a target unless `--amend`, `--fixup`, `--squash`, `--reuse-message` or `--allow-empty` is given (`--dry-run` and `--stage-only` alone exit 129).
Zero targets means skip staging, not `git add -A`. Named targets imply
`--only`. During merge, cherry-pick, or revert, omitting `-m`/`-F` reuses
Git's message; naming a target then needs `-i` (partial commit is refused).

`-S` is rewritten to the long form before pflag: an optional-value
shorthand would misread `-SDEADBEEF` as a flag chain. Everything after
`-S` in the same token is the key id (`-Ss` is key `s`). `-sS` is
refused (129): write `-s -S`.

Success relays `git commit`'s summary, then each target's `+N/-M`. Hook output is held and printed only when the commit fails; `--verbose` prints it always. Last line: `left: N dirty (a, b, c, …) · M ahead of UPSTREAM`, or `left: clean`; the ahead part is omitted with no upstream; not printed with `-q` or `--porcelain`.
`--porcelain`: [`CODES.md`](CODES.md#output-records).

```console
$ rgit commit -m "fix(auth): reject expired tokens" \
              -m "Tokens past exp were accepted because the clock check ran
before decode. Closes #42." \
              auth.go:ValidateToken
```

### Conflict markers

`commit` (with `--stage-only`) and `land` refuse a file that **adds** a complete marker set: lines
starting `<<<<<<<`, then `=======`, then `>>>>>>>`, in that order. They name the file and lines.
`--stage-only` then leaves the index as it was. Text already in the file, a lone `=======`
underline, and lines a merge, pick or rebase brings from the other side do not count. Pass
`--allow-conflict-markers` for fixtures and docs that need the text; `land` needs it again for the
commits that add them.

**Invalid combinations:** `--include` + `--only`; `--stage-only` with any
of its exclusions (including `--include`);
`--staged`/`--unstaged` + a revision; `--staged` + `--unstaged`; `--range`
+ a positional range; `-m` + `-F`; `--porcelain` + `--quiet` (`diff`);
`--porcelain` + `-p` (`diff`, `log`); `--json` + `-p` (`diff`, `log`);
`--porcelain` + `--json` (`diff`, `commit`, `languages`, `doctor`, `symbols`, `log`);
`--json` + `--quiet` (`diff`, `commit`) → 129.
One path as both path and symbol → 5 (`greet.go greet.go:A`).

`FILE:SYMBOL` on JSON/JSONC/JSON5/YAML/TOML → 12. Name the path.
[`CODES.md`](CODES.md#exit-12-is-commits-alone).

A missing conventional-commit shape warns; the commit proceeds.

## Behaviour inherited from git

`rgit commit` with targets is `git commit --only` at symbol granularity:

- Named targets commit **only those**. Already-staged work stays in the
  index. `-i`/`--include` takes it along. `--only` is accepted.
- A hook rejecting the commit rolls staging back to its pre-commit state
  (under `--only` nothing was staged). Snapshot, temp index, restore on
  failure. Only the entries rgit staged are reverted; staging another
  session did meanwhile stays. Index entries only — no worktree file is
  written. Staging holds git's `index.lock`.
- `--only` during a merge, cherry-pick, or revert is refused ("cannot do a
  partial commit during a merge"), as in git. To conclude one, stage
  everything and run `rgit commit -m MSG` with no targets (or a lone `.`
  from the repo root): it commits the index.
- Hooks are not policed. `--no-verify` disables them.
- Merge / cherry-pick / revert without `-m`/`-F` uses `--no-edit`. Rebase
  remains `git rebase --continue`.
- `commit.cleanup` and `commit.gpgsign` are honoured.
  `commit.template` is **not** — `rgit` never opens an editor.

When stdin is not a terminal, `GIT_TERMINAL_PROMPT=0`.

## Ordinal-anchor warnings

An ordinal (`auth.go:init#2`) is positional. Resolving one prints:

```text
[warning] anchor 'dup.go:init#2' is positional; inserting a symbol above it repoints it -- qualify it where the language allows
```

`commit`, `diff --sym`, `show`, `blame`, and `log` all print it. A bare
or qualified anchor that matches the same symbol does not.

## Targets with nothing to commit

Warning, not failure, per unchanged target:

```text
[warning] target 'auth.go:oldHelper' has no uncommitted changes; skipping
```

Exit **11** only when every named target is unchanged. `--allow-empty`
suppresses it.

## Exit codes

[`CODES.md`](CODES.md#exit-codes).
