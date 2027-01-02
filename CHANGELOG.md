# Changelog

Notable changes to `rgit`. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- `rgit restore-lockfiles` restores lockfiles that changed while no manifest did.
- `rgit setup-worktree` links `node_modules` and copies `.env` files into a linked worktree, overwriting nothing.
- `rgit doctor` reports a `git hooks` row when a repository's `lefthook.yml` declares hooks git will not run, with the command that installs them.
- `rgit commit` (with `--stage-only`) and `rgit land` refuse files that add a complete set of merge conflict markers; `--allow-conflict-markers` passes text that is meant to be there.

### Fixed
- `rgit commit --stage-only` and `-i` stage a path whose index entry differs from a worktree that equals `HEAD`, and a conflict resolved by deleting a file `HEAD` also deleted. `--stage-only` names the command that moves on when a rebase, cherry-pick or revert is left with nothing to commit.
- `rgit land` no longer overwrites an ignored file, such as a `.env`, when the branch or the remote brings a tracked file of that name: it refuses and names the file.

### Changed
- `--help` of every command is shorter: usage, flags and exit codes. `docs/USAGE.md` keeps the detail.

## [4.2.0] - 2026-12-27

### Added
- `rgit land --json --stream` writes `{"starts":true}`, then a `{"start":{"path":...,"step":"gate"|"push"}}` line as each repo starts its gate or a push.
- `rgit commit` names the untracked files it leaves out for every target, not only for `.`.
- `rgit land --catch-up` runs only the catch-up (fast-forward a clean default branch to origin, dropping local commits already upstream), with no gate, push, PR or install; `--json` reports `moved` and `head` per repo.
- `rgit land --catch-up --install` runs the clone's `make install` after a catch-up that moved HEAD.

### Fixed
- `rgit land --branch` without a push also gates with `--isolate` in a repo with a pre-push hook, so a deploy or push after it reuses the pass.
- rust-analyzer no longer runs `cargo check --workspace` when `rgit` opens a crate.
- LSP broker sockets fall back to a short `/tmp/rgit-<uid>-<hash>` directory when a long `XDG_RUNTIME_DIR` or `TMPDIR` would push the socket path past the 108-byte unix limit, and closing a socket client twice returns the same result.

- `rgit release` leaves vendor/, testdata/ and third_party/ Go files unchanged when rewriting a module path for a major bump.
- `rgit release` refuses a [release] JSON site whose document does not parse, instead of splicing a truncated file.
- LSP stdio scratch dirs whose owner pid was recycled by a non-`rgit` process are swept after a day idle.
- `rgit commit` cleans up abandoned temporary index copies without removing live ones.
- `rgit release` hook resume refuses a dirty worktree and a remote tag that is not the local release commit.
- `rgit commit` refuses a path inside a leftover gitlink when `.gitmodules` and `<path>/.git` are absent.
- `rgit commit` drops resolver indexes after planning so they are not retained through staging.
- INSTALL.md's language-server table lists TSX for `vtsls`, matching `Servers()`.
- `rgit-install` reads GOMOD, CGO_ENABLED, CC, GOBIN, GOPATH and CGO_CFLAGS from one `go env -json`.
- `rgit land` refuses to push when the gate leaves a new untracked file, as it already did for edited tracked files.
- LSP `languageId` maps `.mdx` the same as `.md` / `.markdown`.
- `rgit release` bumps the top-level `package.json` `version`, not a nested key of the same name.
- `rgit release run` counts commits from the newest local or remote tag, so a tag that exists only on the remote is not treated as unreleased.
- `rgit release` restore after a failed prepare keeps paths that git quotes or that contain spaces.
- `rgit release` applies every extra site in the same file in one rewrite so a second key or pattern cannot drop the first.
- `rgit blame` reuses repository discovery and parsed files across anchors.
- `rgit context` skips a second HEAD rev-parse on a born branch and reads core.ignorecase, core.filemode and core.sparseCheckout in one git config call.
- Internal existence probes skip did-you-mean scans; ambiguous names still match Resolve.
- `rgit find` caches declarations by file content to avoid reparsing unchanged files.
- `rgit land --dry-run` answers ahead and behind from one `rev-list --left-right --count` instead of also listing `@{u}..HEAD`.
- `rgit commit` looks up prefetched index tags by path instead of scanning the whole listing for each target.
- `rgit` batches anchor classification lookups instead of spawning git for each target.
- `rgit land --dry-run` uses cached upstream refs without fetching.
- `rgit` streams clean output chunks through without allocating and reuses a scratch buffer when stripping control bytes.
- `internal/gitx` parses NUL-delimited git output as views into the original bytes instead of copying each full listing.
- `rgit commit` collapses adjacent identical hook-output lines, so processing is linear in hook output size.
- `rgit context --brief` counts changes from git status without parsing diffs or fetching blobs.
- `rgit diff` skips line diffs and whitespace normalization for unchanged symbols and avoids copying changed text into strings.
- `rgit land`'s 30m gate limit starts after `gate` finishes waiting for another gate in the same repo; a separate bound covers that wait so a stuck peer cannot hold `rgit-land.lock` forever.
- `rgit land --branch` refuses the fast-forward (exit 15) when the default branch moves during the gate, names the new commits, and restores the branch tips; it does not merge an ungated combination.
- `rgit land` restores multi-branch tips when nothing merges, so a failed gate can be retried.
- `rgit land --branch BR...` takes every following non-flag word as a branch and accepts `--repos DIR` on either side; two or more repos with `--branch` are refused with the repos named.

### Added

- `rgit release run [--push] [--dry-run] [--minor REPO]... REPO...` releases the named repos in `rgit release plan` order: `release --no-push` per layer, `repo-ops apply --local-tags` in the dependents between layers, stop at the first red step, and with `--push` push leaf-first.
- `rgit release` accepts a local tag placed after the unpushed `chore(release)` commit when only dependency bumps lie between, and pushes it as is.
- `rgit release plan REPO...` prints the release order, lagging pins and push-before lines of several repos, read-only.
- `[release] sites` in `.rgit.toml` bumps extra version files (JSON key path or regexp, path or glob).

## [4.1.0] - 2026-12-15

### Fixed

- `rgit release` resumes from a squash-merged release and titles its release PR with the release commit subject.
- `rgit release` bumps `info.version` of every tracked `build/config.yml` (Wails v3) instead of the top-level schema `version:`.

### Added

- `rgit release --no-push` (or `RGIT_RELEASE_NO_PUSH=1`) bumps, commits, gates, tags locally and reinstalls, holding the pushes and `[release]` hooks; a plain rerun pushes the commit and tag, then runs the hooks.
- `rgit release COMPONENT vX.Y.Z` releases a `[release.COMPONENT]` of `.rgit.toml` under its `tag-prefix` (`cli-v1.2.3`), bumping only the sites and `CHANGELOG.md` beneath its `paths`, with its own `prepare` and `hook`.

- `rgit release` bumps tracked `.csproj` / `Directory.Build.props` `<Version>` and Thunderstore `manifest.json` `version_number`.
- `rgit release` runs the `[release] hook` commands of the repo's `.rgit.toml` after the tag push (env `RGIT_RELEASE_*`), then lands any commits they make; a failed hook exits 1 and a rerun resumes at the hooks.
- `rgit release` tags with the version's `CHANGELOG.md` section as the message, refuses (14) an empty or missing `## [Unreleased]` when the version has no section yet, accepts `vN.M`, and bumps a WebExtension `manifest.json`.
- `rgit symbols --source REV FILE...` lists the symbols of `REV:FILE`; `symbols --json` records carry `kind`, as `find --json` does.
- `rgit log` takes several anchors (a `FILE:SYMBOL` header line, an `anchor` field on porcelain and JSON records), `--sym`, and forwards `-S`, `-G`, `--skip`, `--committer`, `--no-merges`, `--merges`, `--reverse`, `-i`, `--all`; `--after`/`--before` alias `--since`/`--until` and `--oneline` is accepted. Bare `rgit log` is plain history.
- `rgit blame` forwards `-l`, `-t`, `-f`, `-n`, `-c`, `--root`, `--line-porcelain`, `--since`, `--ignore-rev` and `--ignore-revs-file`, repeats `-C` as typed and accepts `-M<n>`/`-C<n>`; `show` and `blame` take `--sym`.
- `rgit diff -p --sym FILE:SYMBOL` prints the patch `rgit commit FILE:SYMBOL` would stage, not the whole file's, in the default and `--unstaged` scopes.
- `rgit diff -p --sym FILE:SYMBOL` under `--staged`, ranges and revisions keeps only git's hunks that overlap the named symbols.
- `rgit diff -b`/`--ignore-space-change` and `--ignore-blank-lines` are forwarded to git (`-b` also in per-symbol counts); `--color[=WHEN]` and `--no-color` reach the patch.
- `rgit log` takes `--author=`, `--grep=`, `--first-parent` and `-NUM`, one `A..B`/`A...B` range beside `FILE:SYMBOL`, and lists whole-repo history for a bare count or filter; `--json` commits carry `author` and `date`.
- `rgit diff --name-only` and `--name-status` list the changed files from the report's rows, and `rgit diff REV^!` is `REV^..REV`.
- `rgit diff -w`/`--ignore-all-space` and `-U<n>`/`--unified=<n>` are forwarded to git: `-w` for both the file totals and the patch, `-U` for the patch, which it implies.
- `rgit blame` forwards `-w`, `-M`, `-C`, `-e`, `-s` and `--date=` to `git blame`.
- `rgit blame` takes several anchors and blames them one after another.
- `rgit find` also searches untracked, non-ignored files and takes a file path as scope; `rgit symbols DIR` lists the tracked and untracked-not-ignored grammar files beneath it with the `FILE<TAB>` prefix.
- TypeScript and JavaScript call statements with a string-literal first argument are anchors, `callee:literal`: `a.test.ts:describe:parser`, nested `'a.test.ts:describe:parser.it:adds two numbers'`. Test blocks and route registrations commit by symbol.
- `rgit commit` accepts git's `--no-edit` (no-op), `-n`, `-C COMMIT`, `--cleanup=MODE`, `--no-signoff` and `--allow-empty-message`.
- `rgit commit .` lists the untracked files the root target skipped instead of only saying there is nothing to commit.
- `rgit release --dry-run` prints each bump site, the land route and the tag, and writes nothing.
- `rgit release vX.Y.Z [--repo PATH]` bumps every known version site, commits, lands, tags the pushed commit, pushes the tag and installs.
- `rgit land --branch BR --branch BR2 ...` lands several branches locally behind one gate: each is rebased onto the one before, the gate runs once on the last, and a conflict or red gate merges nothing. Not with `--push`.
- `rgit land --branch` removes a pre-existing worktree that holds only ignored files (and deletes the branch) when it has no changes, no stash for the branch and no process with its cwd in it, instead of keeping it; otherwise it keeps it and names why. `--keep-worktree` opts out.
- `rgit land --branch` unlocks and removes a clean worktree locked by a Claude Code agent (and deletes the branch); a dirty one, or one with another lock reason, is kept with the reason named.
- `rgit commit FILE:SYM` warns when the symbol uses an import only the worktree's `@imports` has (Go, TypeScript, Python), naming the binding and `FILE:@imports`; staging is unchanged.
- `rgit land --jobs N` is listed in `--help`, the shell completions and docs; land's SIGUSR1 drain registration now ends with the run.
- The cached GitHub settings file drops repos not read for a week when another repo is saved.
- `rgit land` bounds each gate (30 min), `gh` and `make` (5 min) child with a timeout, so a hung one cannot hold the land lock.
- `rgit land` runs a bare `gate --result` and lets gate decide pass reuse; red gates are named from that run's own result, and `--dry-run` asks `gate --json` whether a pass would be reused. Needs a gate with `--result`.
- `rgit land` passes `-R OWNER/REPO` (the land destination's slug) to every `gh pr` command.
- `rgit land` refuses a gate whose HEAD, status or untracked listing cannot be read, requires `--branch` to start from a clean worktree, and caps the untracked-file list in its refusals.
- `rgit doctor` reports whether `gh` is authenticated.
- `rgit land` publishes a default branch that has no upstream when the remote does not have the branch yet: it gates HEAD, pushes, sets the upstream and prints `DIR: pushed SHA (first push, upstream set)`. A branch the remote already has stays skipped, naming `git branch --set-upstream-to`.
- `rgit land --branch` run from a linked worktree lands in the repo's main checkout instead of exiting 129; only a worktree of a bare repository is refused.
- `rgit land` caches GitHub branch rules and allowed merge methods for 24 hours, and drops a repo's entries when a push or PR is refused over changed settings.

### Changed

- `rgit find` skips parsing a file whose bytes cannot hold a plain-identifier query once enough better-than-subsequence hits are found, and opens and stats each file once.
- A symbol moved within its file commits by name: `rgit commit FILE:SYM` deletes it at its `HEAD` position and inserts it at its worktree one, and `rgit diff` gives that symbol both hunks instead of an `(unanchorable)` remainder.
- Stdio language servers (vtsls, pyright, marksman and the rest) stay alive between invocations, one per server and repository root behind a socket in `rgit-<uid>/`, so only the first cross-check in a repo pays the spawn and handshake. At most 8 live at once; each exits after `RGIT_LSP_IDLE_TIMEOUT` (default `30m`) unused. Not on Windows.
- `find`, `diff`, `show`, `log`, `blame`, `context`, `commit` and `land` spawn far fewer git processes (find: one index listing instead of two probes per file; diff: modes from one `--raw --numstat`), tree-sitter allocates through libc instead of cgo trampolines, and `find` bounds the source it parses at once.
- `rgit symbols` with several files classifies them from one `ls-files -v` and one `ls-files -u` read instead of two spawns per file.
- Unrecognized-argument refusals on `find`, `symbols`, `land`, and `release` use the same `unrecognized argument` wording as the other commands.
- `rgit context` text C rows print a 12-character commit hash; `--json` still carries the full 40.
- `rgit land` names the dirty tracked files in its skip line.
- `rgit land --branch --json` always prints one object with the exit code, also on failure.
- `rgit commit` and `rgit diff` take a wildcard that matches tracked paths (`'src/*.go'`) as a pathspec; one that matches nothing points at `:(glob)`.

### Fixed

- `rgit release` skips submodule gitlinks when scanning tracked files for version sites, and bumps a Go `var Version` only when its current value is a version (not an ldflags `"dev"` placeholder).
- `rgit release` stages only the files its bump wrote, finds its unpushed `chore(release)` commit under later fix commits, and a rerun pushes a tag whose push failed.
- The LSP broker and its server start with cwd `/` instead of the workspace, and the broker exits once its workspace directory is gone, so neither blocks removing a worktree.
- `rgit land --branch` removes a temporary worktree it created when the land does not complete (red gate, rebase conflict, or any error after prep) and keeps the branch; a pre-existing worktree is left in place.
- Test fixture repositories retain their configured identity during parallel runs.
- `rgit diff` gives the blank line between a new file's `@header` and `@imports` to `@imports`, as `commit --dry-run` does, instead of leaving it `(unanchorable)`.
- `rgit find --limit 0` no longer reports "no symbols matching" for a query that matches; it prints nothing and exits 0.
- `rgit diff` with an unknown revision in a range prints `not a valid revision range: X` instead of git's command line; `diff --help` no longer shows `-U` default `-1`, and `-U` with `--porcelain`/`--json` names `-U`.
- `rgit commit --dry-run` on part of a new file gives the blank line after `@header` to the next symbol, as `rgit diff` does.
- A `gopls` workspace that needs more than the 2 s query deadline now finishes loading behind the keep-alive broker instead of being dropped with each invocation, so the next commit is verified (about 10 ms warm) rather than `[ts-only]` every time.
- At the 8-broker cap, a new language-server broker stops the least recently used one instead of every cross-check spawning a one-shot server.
- `rgit diff -w` ignores whitespace in per-symbol counts too, so symbol rows sum to the file totals.
- A symbol moved to the top of a CRLF file no longer leaves a phantom `(unanchorable)` row.
- A path or anchor below a deinitialised submodule exits 10 like an initialised one; the gitlink is read from the index.
- `rgit commit` no longer panics when a file's last symbol is deleted beside a change to a symbol whose extent ends in the blank lines before it.
- `rgit commit SUB` on a submodule with uncommitted changes inside warns `commit inside SUB` and exits 11 instead of previewing `+0/-0`; a path or anchor below a submodule exits 10 naming `rgit -C SUB commit` instead of 128 with git's text.
- `rgit land --sha` and `rgit release` publish a default branch that has no upstream through the same first push as a bare `rgit land`, instead of stopping at `no upstream`.
- A first push that a GitHub ruleset forbids (branch creation restricted) is skipped before the gate with `no upstream; a ruleset on OWNER/REPO blocks creating BRANCH`, instead of gating and relaying the rejected push.
- A first push that another branch rule refuses (a pull-request or status-check rule, `GH013`) is red with one line naming the rule and the branch, instead of the raw rejected push.
- Two `rgit land` processes saving the cached GitHub settings at once no longer drop each other's entries: the load, change and save run under a file lock (`github-settings.json.lock`).
- Shell completion of anchors whose symbol holds colons or spaces (`a.test.ts:describe:x.it:y`, CSS `a:hover`) works in bash, zsh, fish and pwsh.
- `rgit find` walks every grammar file, so a name past the 4096th file is found instead of reported missing, and it finds staged but uncommitted shebang scripts.
- `rgit log FILE:SYMBOL` on an anchor missing from `HEAD` says whether the worktree has it or points at `--source REV`, instead of a bare "unresolved".
- `rgit log REV` and `rgit log A..B` list that revision's history instead of nothing, and a positional that is no path, revision or deleted file exits 129 instead of an empty success.
- `rgit commit FILE:SYM` no longer commits a symbol as deleted when a syntax error in the worktree file hides it from the parse; it exits 3 naming the line the parse gave up near, and `rgit diff` marks that row `UNPARSED`.
- `rgit land` finds a default branch that is not `main` or `master` without `refs/remotes/origin/HEAD`: from a remote not named `origin`, from the HEAD the remote reports (then recorded), or, with no remote or an empty one, from the main checkout's branch.
- `rgit land` pushes where `git push` would (`branch.<default>.pushRemote`, then `remote.pushDefault`, before the upstream remote), and checks a submodule pin against the submodule's own remote instead of `origin`.
- `rgit land` names a pull-request policy on a host other than github.com (`HOST requires a pull request; land opens PRs on github.com only`) instead of relaying the raw push rejection.
- `rgit land --jobs` keeps every repo's cached GitHub settings when several repos save at once.
- `rgit land` says which time limit killed a gate, `gh` or `make` child instead of `signal: killed`.
- `rgit land` probes `gate --help` under its own context, so SIGINT or a hung gate no longer stalls it there.
- `rgit diff` reports a submodule with uncommitted changes inside as one `(submodule has uncommitted changes)` row (`SUBMODULE` in `--porcelain`) pointing into the submodule, instead of a `(mode 000->755)` row advising a parent commit that stages nothing.
- `rgit commit` with a glob or magic pathspec that matches only unchanged tracked files warns and exits 11, in the dry run and the real run, instead of exiting 128 with git's status output.
- `rgit diff` and `rgit commit` count every blank line an added or removed symbol takes with it, so a Python top-level def reads `+4/-0` as git's summary does, not `+3/-0` plus an `(unanchorable)` line.
- Deeply nested Rust `mod` blocks resolve in linear time (10000 levels: 1.3s to 0.08s).
- `rgit commit --stage-only PATH` stages an unmerged path as resolved even when its worktree content matches `HEAD`.
- A Markdown file with about 255 nested blockquotes (or other open blocks) no longer aborts rgit; the tree-sitter-markdown scanner is vendored with upstream v0.5.4's serialize cap.
- `rgit commit --file PATH` works when a global Git pathspec environment variable is set.
- Cancelling an LSP handshake no longer stops or unlinks the shared daemon.
- `rgit land` no longer mistakes a git stderr warning (an unreadable excludes file) for dirty or untracked files.
- `rgit land --branch` exits 3 with the reason when the gate cannot run, and 128 (not 2) when the rebase fails without a conflict.
- `rgit land --branch` fast-forwards the commit it gated, and refuses when the branch moved before the gate started.
- `rgit land --branch` looks up branch rules for the same remote plain land pushes to, using its push URL.
- `rgit land` PR route passes the merge strategy on its first merge attempt, which `gh` needs when not interactive.
- `rgit land --sha --install` installs only when HEAD is the pushed commit.
- `rgit land` holds the commit lock while it catches the default branch up to its remote.
- `rgit land` no longer lists gates gate cancelled or interrupted after a fail-fast as failed.
- `rgit land` reports a red gate whose log cannot be written with the gate output instead of a log path that does not exist.
- Test fixtures refuse a git template directory owned by another uid before `git init --template`.
- `rgit show --porcelain` C-quotes FILE in the length-framed header.
- `rgit commit`, `diff`, and `log` accept an absolute path inside the worktree, matching git.
- `--pathspec-from-file` unquotes C-quoted records the way git does, unless `--pathspec-file-nul`.
- `rgit blame --porcelain`, `rgit log -p`, and `rgit find --json` pass control bytes through; porcelain FILE C-quotes them instead of dropping them.
- `rgit diff` attributes wrapped TypeScript function aliases and grouped CSS/SCSS rules to their first name, including when filtered by an alias.
- CSS and SCSS selector and at-rule names collapse whitespace, keeping wrapped names on one output line.
- `rgit find DIR` and `rgit symbols` with an absolute path accept a working directory reached through a symlink instead of treating the path as escaping the repository.
- `rgit symbols`, `find`, `show`, `blame`, and `log` no longer follow a tracked symlink to advertise the target's declarations; `diff` still classifies each side (worktree, index, revision) on its own.
- `make build` (and cross / completions-man) ignore a `git describe` tag that is not a safe version spelling, so it cannot inject shell into `-ldflags`.
- `rgit` documents exit 141 (broken pipe) in the exit table and binds it as `exitcode.BrokenPipe`.
- `xcheck -strict` fails when a corpus file could not be read, resolved, or answered, even if another file measured.
- `make install` no longer appends to `~/.local/state/deploys.jsonl`.
- Deeply nested declarations resolve without quadratic sibling traversal or JSON descendant copying.
- Deeply nested declarations resolve without quadratic sibling traversal or JSON, YAML and CSS descendant copying.
- A SIGINT or SIGTERM now stops `symbols` and anchor resolution on a huge file instead of running the resolve to the end.
- Rust generic impl members resolve as `Stack::push` as well as `Stack<T>::push`.
- An unsupported `.SQL` anchor with `core.ignorecase` names the same `rgit_sql` rebuild hint as `.sql`.
- Folded JavaScript and JSX extensions (`.JS`, `.JSX`) use the javascript/javascriptreact LSP languageIds instead of typescriptreact.
- `rgit find` includes extensionless shebang scripts and stops parsing once `--limit` exact hits exist.
- `rgit release` after a red gate lands the existing unpushed `chore(release)` commit instead of making a second empty one.
- `rgit release` bumps a Go `var Version` only outside `vendor/`, `testdata/` and `third_party/`, and refuses when more than one such file remains.
- Extensionless scripts take their grammar from the same revision or diff side as the content being resolved, so a deleted or interpreter-changed historical file is not sniffed from a later worktree or `HEAD`.
- `rgit log --json` and `FILE:SYMBOL` log stream git's output instead of buffering the whole history before printing.
- `rgit log --json` shares gitx's HASH<TAB>SUBJECT parser with `rgit context` instead of splitting the same `%H%x09%s` lines twice.
- Argument classification and `--sym` parsing that fail inside git (path lookup) exit 128, not 129.
- `rgit commit FILE:SYMBOL` on an unborn branch with `core.fileMode=false` (exFAT/NTFS/WSL) no longer fails looking up `HEAD`.
- `rgit commit` stages a new file as `100644` when `core.fileMode=false`, matching `git add`.
- `rgit commit FILE:SYMBOL` on a new CRLF file keeps the worktree's trailing `\r\n` instead of appending a bare LF.
- `rgit commit FILE:SYMBOL` stages new same-file declarations referenced transitively (A→B→C), not only the first hop.
- Python `from __future__ import` is part of `@imports` (and so of a new-file commit by those anchors).
- Markdown heading slugs keep Unicode letters and digits, so accented and non-Latin headings are addressable and no longer collide on ASCII-only folds.
- JSON and JSONC keys with escape sequences use the full quoted inner text as the anchor name.
- YAML block-scalar lines that start with `#` stay in the key's extent instead of being trimmed as comments.
- A shebang directly above the first declaration stays `@header` instead of being staged with that symbol.
- SQL statement extents include the terminating `;`.
- TOML table extents no longer swallow the next table's doc comment.
- TypeScript class-field extents include the field's trailing `;`.
- TypeScript class-member extents include the member's decorator and the doc comment above it.
- `rgit diff` reports file-level counts and a warning when parsing times out or stalls.
- `rgit diff` and symbol staging stop scheduling file work when cancelled.
- `rgit diff` accepts open-ended revision ranges, defaulting omitted endpoints to `HEAD`.
- `rgit diff -p` streams git's patch instead of holding the whole body on the report.
- `rgit diff` reads changed blobs in windows of at most 256 MiB (one file always admitted) instead of 256 files, sized by one `git cat-file --batch-check` on diffs of more than 16 blobs.
- `rgit diff`/`commit` blob batching keeps TooLarge on a promisor retry instead of materializing an oversize blob.
- `rgit commit --only` skips a three-way staged merge when a side exceeds the 16MiB blob cap, and sweeps leftover `rgit-merge-*` dirs.
- `rgit commit PATH` commits the removal of a tracked file that `.gitignore` now matches, instead of failing on git's "paths are ignored" hint.

- `rgit land` cancelled by SIGINT or SIGTERM exits 130 and names the step it stopped at.
- `rgit land` stops its gate, git and gh on SIGINT/SIGTERM.
- `rgit land --branch --push` fetches and fast-forwards a clean main first, so a stale main no longer reads as an origin move.
- `rgit land` exits 4 for an unqueued PR under `--sha` and `--branch --push`, and `--branch` leaves local main alone.
- `rgit land` fetches each repo once instead of twice.
- `rgit commit` explains an ambiguous anchor it cannot qualify (shared declaration, shifted ordinal) and says to commit the whole file.
- `rgit land` no longer writes the fleet-touch inbox nothing reads.
- `rgit land --branch` refuses (exit 14) when the branch's worktree holds untracked, non-ignored files, since the gate would run with them.

### Removed

- `rgit land --wait`: land returns after the push or merge request and bosun watches the PR and its CI.

## [3.0.7] - 2026-11-21

### Fixed

- `rgit land` falls back to the last known branch rules (cached per repo) when the `gh` rules lookup fails, instead of pushing direct past a PR rule; with no cache it warns and pushes direct.

## [3.0.6] - 2026-11-21

### Changed

- `rgit commit` with a directory or glob target stages tracked files only, like `git commit --only`; a file named directly is still added.
- `rgit land` refuses a repo with untracked, non-ignored files, naming them, since the gate runs in the checkout and could pass on files the pushed commit lacks.

### Fixed

- `rgit land` pushes, opens the PR from, and reports the commit it gated, and `--install` skips when HEAD is not that commit, so a commit made after the gate never ships.
- `rgit land` resets local main after a PR only while HEAD is still the branched commit; a commit made meanwhile is kept with a warning.
- `rgit land` exits 4 when the PR is neither queued nor set to auto-merge (or its state is unknown) and leaves main as it is.
- `rgit land` pushes with `--recurse-submodules=check`, so a gitlink to a submodule commit its remote lacks is refused.
- `rgit commit --dry-run` counts a symbol's lines against the LF blob under `eol=crlf`, matching `rgit diff`.
- `rgit commit` with targets runs user hooks through an exec wrapper instead of a symlink, so a hook that finds files relative to `$0` (husky v9) runs.
- `rgit land --branch` keeps a pre-existing worktree that holds ignored files instead of deleting them.

## [3.0.5] - 2026-11-21

### Changed

- `rgit land` gates with `gate --fuzz` (gate v0.10.3 skips the fuzz gate on a local run, and runs it in a pre-push hook), so the hook's pass matches land's and the push does not rerun everything.

### Fixed

- The push-hook land test skips under a gate without `--isolate`, and CI installs gate v0.10.0.

## [3.0.4] - 2026-11-21

### Fixed

- `rgit land` runs the gate with `--isolate` in a repo that has a pre-push hook, so the hook's gate on the push reuses the pass instead of running everything again.
- `rgit land --branch --push` on a clean main gates and pushes from the branch worktree, so the hook's gate sees the same root and reuses land's pass. `--isolate` is passed only when a push follows; plain `--branch` runs the gate as before.

## [3.0.3] - 2026-11-21

### Fixed

- `rgit land` catch-up fast-forwards any clean default branch that is behind its remote and not ahead, not only one whose new commits carry `#N`, so a rebase-merged PR no longer leaves the clone behind. A diverged or dirty clone is still left alone.

## [3.0.2] - 2026-11-21

### Fixed

- An interrupt (SIGINT or SIGTERM) that kills git after a `--only` commit has landed no longer leaves the index staging that commit's reversal, which the next plain `git commit` would have recorded. rgit syncs the index anyway, and if that fails it prints the exact `git reset -- PATHS` to run.
- `rgit commit -i` and `--stage-only` keep work already staged in the same file: symbols are spliced into the staged blob, not HEAD's, as `docs/USAGE.md` says. Before, staging `a.go:B` after `a.go:A` unstaged A.
- Naming every symbol of a deleted file deletes the file. Before, it committed an empty file.
- An ordinal anchor such as `init#2` is refused (exit 4) when the number of same-named declarations differs between HEAD and the worktree, since it would pair the wrong function.
- A name in a Go multi-name `var` or `const` spec (`var p, q = 1, 2`) is refused (exit 4) because the spec is one extent and the sibling's change would be committed with it. Listed in `docs/LIMITATIONS.md`.
- A new member in an indented container keeps the blank line before it (a struct field or class method after a blank line).
- `rgit diff` names the source of a staged rename: `new.go (renamed from old.go)`, and `FileReport` carries `OldPath`.
- Under `eol=crlf` or `core.autocrlf`, naming a symbol whose only difference is its line endings exits 11 (nothing to commit), not git's 128.
- Per-symbol line counts match git and `commit --dry-run`: a one-line import addition is `+1/-0` (not `+2/-1`), a container no longer gains phantom lines when a member is added, a member in an indented container owns its blank line, and the first and later symbols of a new file split its blank line the same way in both commands.

## [3.0.1] - 2026-11-21

### Fixed

- `rgit land --branch BR` refuses to land when the gate edits tracked files or moves HEAD, with the same message and exit 1 as plain `land`. Before, it exited 0 on a tree the gate never saw.
- `rgit land --sha SHA` skips with exit 14 when the branch has no upstream, and when the tracked tree is dirty (without `--no-gate`), as plain `land` does. Before, no upstream exited 0 and a dirty tree reported red.
- CI's install-script checks live in `scripts/test-install.sh`, and `gate` now has `install-script` plus the opt-in `--e2e` gates `test-full`, `test-sql` and `xcheck-lsp`, so the CI jobs for the full test run, the SQL build tag and `make xcheck` can be run locally.
- `rgit land` help, the command list, `README.md` and `HUMANS.md` say that land gates first; `land --help` lists exit 14. The install guide's example shows v3, and the 3.0.0 notes no longer give a `go install` line that cannot work.

## [3.0.0] - 2026-11-21

### Added

- `rgit land` first fast-forwards a clean default branch to remote PR merges and installs, replacing the removed detached PR watcher.
- `rgit land --sha SHA` lands one ahead commit instead of HEAD through the repo's branch rules (direct push, or `land/` branch, PR and merge request), leaving a dirty tree and newer local commits alone. See [`docs/USAGE.md`](docs/USAGE.md#land).

### Changed

- **Breaking:** the module path is now `github.com/Rethunk-Tech/rethunk-git-cli/v4`; install with `scripts/install.sh` or the repo's `make install` (see [`docs/INSTALL.md`](docs/INSTALL.md)). `go install` of the module path does not work, because `go.mod` carries a local `replace`.
- **Breaking:** plain `rgit land` and `land --sha` now run the repo's full gate on HEAD before any push, PR or queue step. A red gate pushes nothing, prints `red (gate failed: NAMES; log PATH)` and exits 1; a HEAD or tree change during the gate pushes nothing. `--sha` is gated only when SHA is HEAD on a clean tree, otherwise refused. `--no-gate` skips the gate for callers that already ran it. See [`docs/USAGE.md`](docs/USAGE.md#land).
- **Breaking:** `rgit land --branch BR` now lands locally by default (rebase onto the local default branch, gate, fast-forward, `--install`) and no longer pushes. Pass `--push` for the push route. `--no-push` is removed. See [`docs/USAGE.md`](docs/USAGE.md).
- `rgit commit` with named targets commits only those targets, as `--only`: already-staged work stays in the index. `-i`/`--include` still takes that work along. `--only` remains accepted. See [`docs/USAGE.md`](docs/USAGE.md#flags).
- rust-analyzer no longer runs Cargo build scripts or proc macros from the repo it opens: initialize sends `cargo.buildScripts.enable`, `cargo.runBuildScripts`, and `procMacro.enable` as false.
- `rgit context` no longer cross-checks extents against a language server, so it never dials or spawns one: 552 ms to 234 ms on a 10-file dirty tree in a 3.6k-file repo, and 1-2 s saved where a stdio server (vtsls, marksman) would have started. It no longer emits `W ts-only` or extent-disagreement warnings; `rgit diff` and `rgit commit` still verify.
- The gopls daemon rgit spawns now idles for 2 hours (was 10 minutes), so a working session pays the module load once instead of after every pause.
- `rgit commit --only` seeds its private index with the real index's stat data, so git no longer rehashes every tracked file: 1.08 s to 0.22 s on a 50k-file checkout.
- `rgit context` with a large dirty tree: 2.96 s to 1.42 s for 10k modified and 20k untracked files.

### Fixed

- `rgit land` exits 14 when it skips a repo that needs action (dirty tracked files; wrong branch; behind origin; no upstream; not a repo). "Not ahead" and "already upstream" still exit 0. A gate that edits tracked files, or a HEAD that moves during it, is red and exits 1. `--json` is unchanged. See `docs/CODES.md`.
- `rgit land --json` prints exactly one JSON object on stdout: catch-up and install lines go to stderr, `--branch` honours `--json`, pushed results carry `sha` and skipped ones a `detail` reason.
- `rgit land` names the repo in the "origin moved" error, reports a gate that edited tracked files as such (not "HEAD moved"), and reports a dirty `--branch` worktree (exit 1) apart from a rebase conflict (exit 2, with the worktree and files). `--branch` setup errors exit 128/129 instead of 1; land's exit codes 2-5 are in `docs/CODES.md`.
- The pre-land catch-up runs only on a clean, not-ahead default branch, so it no longer prints `fatal:` on ordinary lands; local `land/<timestamp>` branches are deleted after the push.
- Committing a Go (or other) symbol by `FILE:SYMBOL` includes a comment on the symbol's last line; a partial qualified Python name (`Inner.meth`) gets did-you-mean candidates.
- `rgit symbols --bogus` exits 129; usage errors print the usage line and a pointer to `--help` instead of the whole help; `doctor` help and docs list the `gate` and `gh` checks.
- `rgit land --branch BR` lands a branch from a checkout with uncommitted changes that touch none of the files BR changes, instead of refusing outright. It rebases onto the local default branch rather than `origin/<default>`, so local unpushed default-branch commits stay in the base. When the dirty files do overlap, it names them and exits 13. See [`docs/CODES.md`](docs/CODES.md#exit-codes).
- `rgit land` names the hook or gate command that turned a repo red, instead of echoing lefthook's closing summary box.
- A worktree file that uses CRLF keeps its line endings when `rgit commit` splices a symbol into or out of it: the separator a splice writes is now the file's own line terminator, so the commit no longer leaves the file looking dirty. Before, the separator was a bare LF pair and the committed blob carried mixed endings.
- Naming one anchor twice (`rgit commit -m … a.go:A a.go:A`) stages it once and lists it once. Before, the target was reported twice, so any caller summing rows double-counted the edit.
- `rgit diff` and `rgit commit --dry-run` count a deleted container member the way the commit moves it: a Go struct field, Python method, or TypeScript class method no longer reports one phantom deleted line. Before, the preview and the real commit disagreed for every deleted member.
- `rgit show`'s `--porcelain` `NBYTES` counts the bytes it actually writes: a symbol whose text holds a form feed or an ESC is printed verbatim, so a reader consuming exactly `NBYTES` no longer runs past the extent and into the next record's header. Plain `rgit show` and `rgit diff -p` are byte-exact again too -- the patch equals git's, so it applies.
- `rgit diff` and `rgit context` report a path holding a tab, a quote, a backslash or a newline as the literal name: the reader uses `--numstat -z`, whose fields carry the name unquoted, instead of the newline form, where `core.quotePath=false` still C-quotes those characters. Before, `rgit context` called a modified tracked file `untracked` and `--brief` counted it as untracked.
- `rgit commit --only` refuses to move the branch when another writer committed between rgit's HEAD check and git reading HEAD: it exits 128 with `HEAD moved ... nothing was committed, retry` and leaves the branch, index, and working tree as they were. Before, the commit landed on top and reverted that writer's work (git older than 2.54 detected it only after the fact).
- `rgit diff` and `rgit context` in a CRLF checkout (`core.autocrlf`, or a `text eol=crlf` attribute) report only the symbols that changed, comparing the worktree after git's CRLF-to-LF conversion. Before, every symbol in a touched file showed as changed.
- A Go generic method resolves by its type name without type parameters, `stack.go:Stack.Len` for `Stack[T].Len` ([ANCHORS.md](docs/ANCHORS.md)). Before, it exited 3 with no suggestion.
- `rgit diff` and `rgit context` attribute a change inside a Go or TypeScript declaration whose doc comment holds a comma, or a TypeScript generic with two type parameters, to that declaration instead of `(unanchorable)`.
- `rgit commit --only` waits up to 5 s for another git process's `index.lock` when it updates the index after the commit lands. Giving up left the index staging that commit's reversal, which the next commit of staged work would have recorded.
- A digit, `{`, or `.` followed by a large code point (an emoji tag character, say) in a Markdown, shell, or zsh file no longer segfaults `rgit symbols`, `diff`, `context`, or `commit`.

### Removed

- **Breaking:** `rgit commit --push` and its exit 8. The flag now exits 129 with `--push was removed: run`rgit land`after committing`; push with `rgit land`, which gates first.
- `rgit show --with-header`, the deprecated alias for `--porcelain`. Use `--porcelain`. See [`docs/USAGE.md`](docs/USAGE.md#show).

## [2.4.1] - 2026-11-09

### Fixed

- `rgit commit` given both `-m` and `-F`, or a multi-line `-m`, refuses with the supported form: `-F -` and a quoted heredoc.
- The install script retries its downloads through transient GitHub errors.

## [2.4.0] - 2026-11-08

### Added

- `rgit commit` ends its output with what is left: dirty paths and commits ahead of upstream.
### Fixed

- Renaming the last symbol in a file no longer panics.

## [2.3.0] - 2026-10-27

### Fixed

- The module path is `github.com/Rethunk-Tech/rethunk-git-cli/v2`, matching the v2 tags; without the `/v2` suffix the Go proxy listed only v1 versions. `go install` cannot build rgit (its zsh grammar is a local `replace`), so install the release binary with `scripts/install.sh` ([`docs/INSTALL.md`](docs/INSTALL.md)).

### Added

- Hidden `rgit man` prints a groff man page generated from live `--help` text. See [`docs/INSTALL.md`](docs/INSTALL.md#shell-completion).
- Releases attach `rgit-completions-man.tar.gz` (bash, zsh, fish, and PowerShell completions plus `rgit.1`) and list it in `SHA256SUMS`. See [HUMANS.md](HUMANS.md).
- `rgit commit --json` prints the commit sha and the same target rows `--porcelain` lists, as one JSON object. `--dry-run` omits `sha`. Combined with `--porcelain` or `-q`/`--quiet` is exit 129. The human summary and `--porcelain` are unchanged. See [`docs/CODES.md`](docs/CODES.md#rgit-commit---json).
- `rgit diff --json` prints the same file, symbol, status, and count fields `--porcelain` lists, as one JSON object. Combined with `--porcelain`, `-p`/`--patch`, or `--quiet` is exit 129. The default listing and `--porcelain` are unchanged. See [`docs/CODES.md`](docs/CODES.md#rgit-diff---json).
- `rgit help <command>` prints that command's `--help` text. Bare `rgit help` and `rgit help --help` stay the top-level listing. See [`docs/USAGE.md`](docs/USAGE.md#help).
- `rgit log`, `blame`, and `show` accept `--source` together with `--follow-rename`: the rename walk starts at that revision. Each flag alone is unchanged. See [`docs/USAGE.md`](docs/USAGE.md#log).

### Fixed

- CI cross-compile and `make cross-*` refuse to write `dist/` binaries when the SQL parser was not generated, including a cache hit that restored no `parser.c`. `make install` still falls back to an SQL-less host binary. See [`docs/INSTALL.md`](docs/INSTALL.md#cross-builds).

## [2.2.4] - 2026-10-18

### Added

- `rgit version` prints the same three-line version report as `rgit --version`. See [`docs/USAGE.md`](docs/USAGE.md#help).
- Commands that take `--json` wrap stdout in a schema envelope (`schema` plus the payload). `--json` with `--porcelain` or with `-p`/`--patch` is exit 129.
- `rgit log --json` prints the same hash and subject fields `--porcelain` lists, as one JSON object. The aligned listing and `--porcelain` are unchanged. See [`docs/USAGE.md`](docs/USAGE.md#log).
- `rgit context --json` prints the branch, diagnostic, diff, stage, and commit records as one JSON object, the same facts the text stream lists. Any other argument, including a second output mode, is exit 129. The text stream is unchanged. See [`docs/USAGE.md`](docs/USAGE.md#context).
- `rgit symbols --json` prints each symbol as one JSON object, the same fields `--porcelain` lists, including `--with-lines` and `--with-filename`. `--json` with `--porcelain` is exit 129. The newline listing and `--porcelain` are unchanged. See [`docs/USAGE.md`](docs/USAGE.md#symbols).
- `rgit languages --json` prints the compiled grammars as one JSON object, the same rows `--porcelain` lists. `--json` with `--porcelain` is exit 129. The aligned listing and `--porcelain` are unchanged. See [`docs/USAGE.md`](docs/USAGE.md#languages).
- `rgit log --source REV FILE:SYMBOL` resolves the anchor at that revision and lists commits that touched its line range there. An unknown revision is exit 128; a path absent there is exit 3; `--source` with `--follow-rename` is exit 129. See [`docs/USAGE.md`](docs/USAGE.md#log).
- `rgit doctor --json` prints the environment and language-server checks as one JSON object, the same checks `--porcelain` lists. `--json` with `--porcelain` is exit 129. The aligned report and `--porcelain` are unchanged. See [`docs/USAGE.md`](docs/USAGE.md#doctor).
- `rgit show FILE:SYMBOL --follow-rename` prints the symbol's bytes from the oldest path segment, re-resolved at each rename boundary. Without the flag, `show` still reads the current path. `--source` with `--follow-rename`, a plain path, or no anchor is exit 129. See [`docs/USAGE.md`](docs/USAGE.md#show).
- `rgit blame --source REV FILE:SYMBOL` blames the symbol's extent at that revision. An unknown revision is exit 128; a path absent there is exit 3; `--source` with `--follow-rename` is exit 129. See [`docs/USAGE.md`](docs/USAGE.md#blame).
- `rgit commit -i` / `--include` stages named pathspecs and symbol targets into the commit along with work already staged, matching `git commit --include`. See [`docs/USAGE.md`](docs/USAGE.md#flags).
- `rgit log PATH...` prints patch-free path history without `--since` or `--until`. A path containing a colon stays a pathspec under the same classification as the dated form. With neither a path nor a date, `log` still requires a `FILE:SYMBOL` anchor. See [`docs/USAGE.md`](docs/USAGE.md#log-by-date-and-path).
- `rgit log --follow PATH` continues one path's history past renames, forwarded to `git log --follow`. Zero paths, or two or more, is exit 129. A `FILE:SYMBOL` anchor does not accept `--follow`. See [`docs/USAGE.md`](docs/USAGE.md#log-by-date-and-path).

### Fixed

- `rgit-install -generate-only` exits non-zero when the SQL parser is not generated, so `make cross` no longer writes SQL-less `dist/` binaries. `make install` still falls back to an SQL-less host binary. See [`docs/INSTALL.md`](docs/INSTALL.md#cross-builds).
- `rgit-install` drops a `git describe` value that would split `-ldflags` instead of stamping it into the binary.
- `rgit context` exits 128 when the current branch has an upstream but `git rev-list HEAD...@{u}` fails, instead of printing a `B` record with `0/0`. See [`docs/CODES.md`](docs/CODES.md#rgit-context).
- `rgit diff --worktree` refuses a mode file reached through a symlink that escapes the repository root.
- Batch `cat-file` and `log -L` refuse a path that contains a newline or a NUL.
- `rgit --sym FILE:NAME` splits the existing path instead of treating the combined token as a new pathspec.
- An HTML id containing a dot (`a#toc-mod.io`) cross-checks against `vscode-html-language-server`. The dot stays part of the id; only a `.class` suffix appended after the full `tag#id` is the server's class list. See [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#language-server-coverage).
- An HTML cross-check refuses both anchors when one element's id is another's `tag#id` plus a class token (`<a id="toc-mod" class="io">` and `<a id="toc-mod.io">`). The language server emits one name for both, so neither is paired. See [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#language-server-coverage).

## [2.2.3] - 2026-10-09

### Fixed

- A Rust doc comment (`///`) separated from the item below it by a blank line no longer extends the anchor: a blank line
  detaches it when the node ends after its newline.
- Rust impl members cross-check against rust-analyzer. Its `impl Type` and `impl Trait for Type` containers are read as
  the type, which left every impl member unnamed, so members of an `impl` block resolve and compare instead of
  degrading to `[ts-only]`.

## [2.2.2] - 2026-10-09

### Added

- `.zsh`, `.zshrc`, `.zshenv`, `.zprofile` and `#!/usr/bin/env zsh` scripts resolve `FILE:SYMBOL` anchors through the
  tree-sitter-zsh grammar, which parses `repeat`, glob qualifiers and parameter-expansion flags that the Bash grammar
  turns into errors. Cross-checked against `bash-language-server`. The grammar adds about 4.4 MB to the stripped binary.
- `.scss` files resolve `FILE:SYMBOL` anchors: rule sets (nested ones qualified by the parent selector), at-rules,
  `@mixin`/`@function` by name and top-level `$variable`s, with `@use`/`@forward`/`@import` as `@imports`. Cross-checked
  against `vscode-css-language-server`. `.sass` stays unsupported.
- `.json5` files resolve `FILE:KEY` anchors (unquoted, single- and double-quoted keys) in `[ts-only]` mode; no
  JSON5 language server reports symbols. `commit` refuses the anchor as it does for JSON.
- `.jsonc` files resolve `FILE:KEY` anchors like JSON, with `//` and `/* */` comments attributed as doc
  comments and the symbol cross-checked against `vscode-json-language-server`.

### Fixed

- A Rust inner doc comment (`//!`, `/*! */`) documents the enclosing module, not the first item below it.

## [2.2.1] - 2026-10-09

### Added

- `rgit commit --stage-only` stages paths or `FILE:SYMBOL` targets into the real index without committing,
  through the same resolution and atomic staging a commit uses; it needs no message and runs no hooks.
- `rgit context` reports which side each changed file sits on: one `T<TAB>FILE<TAB>WHERE`
  record per `F` file (`staged`, `unstaged`, `both` or `untracked`), after the `F` rows and
  before the `C` rows. The `F` rows are unchanged; the `T` tag is new, so a consumer that
  rejects unknown tags must learn it.

### Fixed

- `commit --only` is safe to run from several processes in one checkout at
  once: it stages into a private index instead of the shared one and waits
  its turn behind an OS lock, so every commit lands with exactly its own
  paths and other staged work stays staged. See
  [`docs/USAGE.md`](docs/USAGE.md#flags).

- A stuck `gopls` daemon that `rgit` started and whose handshake fails is now
  terminated rather than stranded until its idle timeout (Linux only). `rgit`
  records the daemon's PID beside its socket and signals it only while that
  PID's command line is still the one it launched.

- `rgit log --since` / `--until` no longer treats an existing path that
  contains a colon (`src/notes:draft.md`) as a `FILE:SYMBOL` anchor. Form
  selection uses the same six-rule table as `commit` and `diff`. See
  [`docs/USAGE.md`](docs/USAGE.md#log-by-date-and-path).

- `rgit-install` builds the SQL grammar with Go's default C optimization
  flags again; the previous installed binaries compiled the tree-sitter C
  unoptimized and used 2x the CPU.

- `rgit diff --staged` lists unmerged index entries once instead of spawning
  `git ls-files -u` per file.

- `diff` renames whose brace-form side is empty (`{ => sub}/f.go`) keep one
  path separator.

- `commit --only` expands path and directory targets against the index, and a
  directory target commits a rename inside it whole.

- A same-size edit made within the index's mtime tick is staged, not dropped,
  under load.

- Variable-file reads (installer, resolver, LSP socket directory, staging)
  stay inside their intended root and no longer follow symlinks out of it.

- Built with Go 1.27.2, which carries the `os` vulnerability fix.

## [2.2.0] - 2026-09-19

### Added

- `rgit show --porcelain` emits the length-framed records documented for
  multi-anchor `show`; `--with-header` remains as a deprecated alias.
  See [`docs/USAGE.md`](docs/USAGE.md#show) and
  [`docs/CODES.md`](docs/CODES.md).

### Changed

- Staging is atomic: a temp index is swapped over the caller's index only
  on success. A hook-rejected commit restores the pre-commit index
  snapshot; only index entries move, no worktree file is written. See
  [`docs/USAGE.md`](docs/USAGE.md#behaviour-inherited-from-git).

### Removed

- darwin/amd64 and darwin/arm64 release artifacts. Every CI and release job
  now runs on Linux, where zig cannot link darwin without a macOS SDK, so
  releases ship linux/amd64, linux/arm64 and windows/amd64 only.
  `scripts/install.sh` exits with an error on macOS instead of fetching a
  binary that no longer exists; build from source there.

### Fixed

- A `FILE:SYMBOL` anchor stages the new top-level declarations that symbol's
  own text references, so a union alias widened over two brand new interfaces
  no longer commits a `HEAD` referencing types that exist nowhere in it. Direct
  references only, same file, and only declarations `HEAD` lacks; edits to
  siblings already there stay excluded.

- `commit --only` on an unborn branch writes the root commit instead of
  failing on `git read-tree HEAD`, and a pathspec target's line counts no
  longer warn about a missing HEAD.

- `commit --only` copies paths a pre-commit hook staged into the real index,
  so a hook that bumps and `git add`s a file no longer leaves the index one
  version behind `HEAD` (`MM` in `git status`).

- `commit --only` accepts a path staged for deletion.

## [2.1.0] — 2026-09-09

### Added

- **Rust.** `.rs` resolves through a new grammar, closing
  [#1](https://github.com/Rethunk-Tech/rethunk-git-cli/issues/1): every item,
  plus struct fields, enum variants, trait and impl members, and the contents
  of an inline `mod` — where a crate's tests live. Members qualify with
  Rust's own `::` (`Config::new`, `tests::parses_empty`), and an impl block is
  named as Rust reads it (`impl Config`, `impl Render for Config`) so it does
  not collide with the struct of that name. `rust-analyzer` is wired for the
  extent cross-check, measured at 939 of 939 symbols agreeing across a real
  26-file crate.

- Two corpus property tests. `internal/synth` replaces every declaration in a
  file with its own bytes and requires the file back byte-identical, which
  drives the overlap coalescing and reverse-offset ordering against real
  nested extents (`SYNTH_CORPUS` points it at any file list; 211 fleet files
  pass). `cmd/rgit` perturbs one declaration, stages that anchor, and requires
  the staged blob to equal the worktree file, across every wired grammar —
  the colon-anchor defect above was its first finding.

- `rgit symbols --porcelain` terminates each record with NUL instead of a
  newline, fields and order unchanged, so a symbol may contain any byte but
  NUL. The newline form was only ever safe while no grammar admitted a
  newline into a name.

- `make xcheck` and a CI job run the LSP cross-check across every wired
  grammar, over fixtures carrying the shapes that have actually broken. The
  harness (`cmd/xcheck`, behind `-tags rgit_xcheck`) was committed but run by
  nothing; its first corpus runs found both defects above. `-strict` makes an
  unreachable server a failure rather than a quietly smaller table.

- `rgit show FILE:SYMBOL...` prints each named symbol's own bytes to stdout —
  the same extent `commit` would splice, verbatim, with no added newline.
  `--source <rev>` reads `<rev>:FILE` instead, which is the only way to read a
  symbol as of a tag, branch, or commit; the revision is verified first, so a
  typo'd one is exit 128 rather than a misreported missing symbol. One anchor
  prints raw bytes and pipes; several are framed `FILE:ANCHOR<TAB>NBYTES` so
  the stream stays unambiguous without a delimiter that a symbol's own text
  could collide with, and `--with-header` forces that framing for one.
  Nothing is written. See [`docs/USAGE.md`](docs/USAGE.md#show).

- CI cross-compiles every published target on each push: a `make cross` job
  (linux amd64/arm64, windows amd64) and a `make cross-darwin` job on a macOS
  runner. Before this, the Go code was compiled only for linux in CI, so a
  windows or darwin break first surfaced in `release.yml` at tag time, and
  `internal/lsp/owner_windows.go` was compiled by no CI job at all. Tests
  still run on linux only.

- `rgit symbols` accepts several files. Naming more than one prefixes every
  line with `FILE<TAB>`, as `grep` does; `--with-filename` forces the prefix
  for one. Both commands resolve every target before writing anything, so a
  failure leaves stdout untouched rather than half a listing.

- `.mdx` resolves through the Markdown grammar. MDX declares no headings of
  its own — an ESM `import`, a `<Component />`, a `{expression}` all parse as
  ordinary paragraph or `html_block` content — so a heading extent in an
  `.mdx` file is byte-identical to the same content in `.md`. MDX's own
  constructs stay unaddressable: [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md).

### Changed

- **A grouped CSS rule is indexed one anchor per selector**, each staging the
  whole rule: `.a, .b { … }` answers to `.a` or `.b`, and the list itself is
  no longer an anchor. Real stylesheets group selectors across lines — 66 of
  137 surveyed do — so naming the whole list gave the anchor embedded
  newlines, which broke `rgit symbols`' one-symbol-per-line output and its
  `start,end<TAB>symbol` records, fed fragments to the completion scripts
  that parse them, and left no selector in a group addressable on its own. A
  selector repeated across rules now collides like any other name (exit 4,
  ordinals to disambiguate). See
  [`docs/ANCHORS.md`](docs/ANCHORS.md#language-support).

### Fixed

- An item's outer attributes and doc comment are part of its extent in Rust.
  tree-sitter makes `#[test]` a *sibling* of the item it annotates, so
  deleting an attributed item left the attribute behind — measured, removing
  one `#[test]` function from a `mod` committed a file with two consecutive
  `#[test]` lines, which does not compile.

- A Rust struct field and enum variant carry their own trailing comma.
  Without it, deleting one field committed a file with a bare `,` on its own
  line.

- An anchor whose **name** contains a colon resolves. Argument classification
  split a token at its last colon only, so `s.css:a:hover` was read as the
  path `s.css:a` plus the name `hover` and refused — meaning `rgit` rejected
  anchors `rgit symbols` had just printed, for every CSS pseudo-class,
  pseudo-element, `:is()`/`:not()`, and `@media (max-width: 600px)` prelude:
  462 of 3054 anchors across 36 of 59 surveyed stylesheets. Rule 5 now tries
  the last colon first and works leftwards to the first split whose left side
  exists, so a path containing a colon still splits exactly as before. See
  [`docs/USAGE.md`](docs/USAGE.md#argument-shape).

- The CSS cross-check verifies what it could not before. A grouped rule's
  members are compared from their own selector's line, which is where
  `vscode-css-language-server` reports them (`Declaration.NameNode`); the
  staged extent is unchanged. Measured over the same six stylesheets, anchors
  the server never named fell from 108 of 296 to 20 of 460, with no
  disagreements.

- A multi-line Python assignment is stageable by anchor again when
  `pyright-langserver` is installed. pyright names the binding's own line
  where tree-sitter names the whole statement, so `rgit commit
  config.py:SETTINGS` on an ordinary multi-line dict failed with exit 6 and
  every `rgit diff` on the file warned — and only once the optional server
  `rgit doctor` recommends had been installed. 49 of 400 surveyed Python
  files carry at least one such binding. The compared extent now ends with
  the binding's first line (`declOnlyEndTrimmer`, the seam HTML and YAML
  already use); the staged extent is unchanged, and functions and classes
  keep their full-extent comparison.

## [2.0.0] — 2026-09-08

### Removed

- `rgit-install -with-servers`. Installing a language server is one command
  per language, printed verbatim in
  [`docs/INSTALL.md`](docs/INSTALL.md#language-servers); the flag shelled out
  to run those same commands from a catalog that duplicated
  `internal/lsp/servers.go`. That catalog is now single: `internal/lsp` is
  the only list of servers `rgit` knows about.

### Changed

- Building from source needs **Go 1.27+**. See
  [`docs/INSTALL.md`](docs/INSTALL.md#prerequisites).

- The LSP handshake announces the workspace through `workspaceFolders` and
  the matching client capability, rather than the `rootUri` the protocol
  deprecates in its favour. Servers that read only `rootUri` would see no
  workspace; every server `internal/lsp` wires reads `workspaceFolders`.

- The cross-check declines to compare an anchor the server names ambiguously
  instead of pairing it with whichever declaration the server listed first.
  Affected anchors report `[ts-only]` rather than a comparison, so exit 6
  fires on fewer extents and the ones it does fire on are real. See
  [`docs/CODES.md`](docs/CODES.md#a-missing-cross-check-is-never-a-failure).

### Fixed

- `rgit commit` staged a container's first new member **outside** the
  container. Naming `p.go:Point.Z` against a `Point` that HEAD has but whose
  fields it lacks spliced the field after the closing brace and committed it
  at exit 0, leaving a blob that does not parse. The same applied to a member
  landing ahead of every member HEAD knows, and to class methods in
  TypeScript. The cross-check could not see it: it compares the worktree
  extent, not the synthesized blob.

- `rgit symbols` read files outside the repository: a path climbing above the
  root was resolved and listed rather than refused, where `diff` and `blame`
  refused the same path. It now exits 129 like they do. See
  [`docs/CODES.md`](docs/CODES.md#exit-codes).

- `rgit blame --follow-rename` and `rgit log --follow-rename` stopped at the
  rename boundary with exit 9 for a file whose language comes from its
  shebang. The pre-rename name of an extensionless script has no extension to
  key on, and only the extension was consulted. See
  [`docs/ANCHORS.md`](docs/ANCHORS.md#language-support).

- `rgit diff` failed the whole report when an untracked file disappeared
  between being listed and being read; it now warns and skips that path, the
  way the same race is already handled when previewing counts.

- A refusal naming a gated grammar now says so wherever it happens. `rgit
  symbols` on a `.sql` file in a build without `-tags rgit_sql` gave a bare
  unsupported-language message while `commit` named the tag and the rebuild.
  See [`docs/INSTALL.md`](docs/INSTALL.md#sql-support).

- The LSP cross-check compared extents on four wrong bases, each of which
  reported a disagreement where none existed: a `Range` ending at column 0
  read one line too long, a half-open `Extent` end read as inclusive, a
  mapping's trailing comments left in the compared extent, and an ordinal
  pairing declarations the two sides had enumerated differently. Measured
  over 1063 files across nine grammars, disagreements fall from 2334 to 27,
  and the ones left are a server naming a construct differently rather than
  an extent either side got wrong.

- A YAML mapping at the end of a file claimed the comment block closing that
  file. Both the staged extent and the range `blame` and `log` bound
  themselves to included lines belonging to no declaration.

- Markdown and CSS anchors are cross-checked at all. A heading's slug never
  matched the server's raw heading text, and a rule's selector list never
  matched the per-selector symbols a server reports for it, so every such
  anchor degraded to `[ts-only]` while both sides agreed on the extent.

## [1.4.0] — 2026-08-19

### Added

- `rgit --version` gains a third line naming the Go toolchain and platform the
  binary was built for. The first line is unchanged and remains the only one
  scripts should parse. See [`docs/USAGE.md`](docs/USAGE.md#help).

- `rgit symbols --with-lines` emits each symbol's `start,end` line range ahead
  of its anchor, using git's own `-L` range grammar — the same range `blame`
  and `log` bound themselves to. See
  [`docs/USAGE.md`](docs/USAGE.md#symbols) and
  [`docs/CODES.md`](docs/CODES.md#rgit-symbols---with-lines).

### Fixed

- `go install github.com/Rethunk-Tech/rethunk-git-cli/cmd/rgit@vX.Y.Z`
  reported `dev`. That build comes from the module proxy rather than a
  checkout, so the toolchain stamps no VCS metadata at all and only the
  module's own version is available — which was being ignored. See
  [`docs/USAGE.md`](docs/USAGE.md#help).

- `rgit commit <paths...>` dropped every named path when one of them was
  already staged as a deletion: `git add` fails its whole invocation on the
  one pathspec that matches nothing, so the rest were silently never staged
  even though the printed summary and exit code both said they were. See
  [`docs/USAGE.md`](docs/USAGE.md#commands).

## [1.3.0] — 2026-08-15

### Added

- `rgit languages --in-repo` now counts untracked files and deleted tracked
  files whose grammar is only visible from `HEAD`. See
  [`docs/USAGE.md`](docs/USAGE.md#languages).

- `rgit context` now emits `W\tstash` when `refs/stash` exists and
  `W\tsparse` when `core.sparseCheckout` is true. See
  [`docs/CODES.md`](docs/CODES.md#rgit-context).

- `rgit commit --amend` / `--allow-empty` / `--fixup` / `--squash` /
  `--reuse-message` may omit targets and operate on the index as it stands.
  `--reuse-message=<commit>` forwards git's long form of `-C`;
  `--reedit-message` is refused. See
  [`docs/USAGE.md`](docs/USAGE.md#flags).

- `rgit commit --only` / `-o` commits named targets (synthesized extents
  included) and leaves other staged paths in the index. Zero targets are
  refused unless combined with `--amend`. See
  [`docs/USAGE.md`](docs/USAGE.md#flags).

- `rgit commit` and `rgit diff` accept `--pathspec-from-file` and
  `--pathspec-file-nul`. `-F -` together with `--pathspec-from-file=-`
  is refused (exit 129). See [`docs/USAGE.md`](docs/USAGE.md#flags).

- Argument classification treats a path in the index as existing, same
  order as git: worktree, then index, then `HEAD`. Gitignored paths that
  are already in the index are not exit 7. See
  [`docs/USAGE.md`](docs/USAGE.md#argument-shape) and
  [`docs/ANCHORS.md`](docs/ANCHORS.md).

- Extension lookup honors `core.ignorecase` for `symbols`, `commit`,
  `diff`, `blame`, `log`, and `languages`. Extensionless shebangs strip
  a trailing `.exe` from the interpreter name. See
  [`docs/USAGE.md`](docs/USAGE.md#symbols) and
  [`docs/ANCHORS.md`](docs/ANCHORS.md#language-support).

- `FILE:SYMBOL` on a skip-worktree or assume-unchanged path is refused
  (exit 10) before synthesis. See
  [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#symlinks-submodules-renames-and-content-filters).

- `rgit commit` now reuses Git's generated message during an in-progress
  merge, cherry-pick, or revert when no `-m`/`-F` is given, matching
  `git commit --no-edit`; explicit messages still override it.

- `rgit context` now emits `H` records for detached `HEAD` and `S` records
  for active merge, cherry-pick, revert, rebase, and bisect operations, with
  the existing byte budget and record ordering preserved.

- `rgit symbols` lists declarations from `HEAD` when a tracked worktree file
  is gone. See [`docs/USAGE.md`](docs/USAGE.md#symbols).

- Extensionless shebangs now map versioned Python 3, Node, and Bun
  interpreters (`python3.12`, `node20`, `bun1.2`) plus `deno` to the existing
  grammars. Python 2 remains unmapped. See
  [`docs/ANCHORS.md`](docs/ANCHORS.md#language-support).

- `rgit context` now emits `W` records for degraded `[ts-only]` resolution
  and non-fatal diff warnings, while retaining the matching stderr
  diagnostics. See [`docs/CODES.md`](docs/CODES.md#rgit-context).

- `rgit languages --porcelain` now includes a fourth `CROSS-CHECK` column:
  `wired` for compile-time language-server wiring and `ts-only` for TOML and
  SQL. This reports design-time coverage, not server reachability.

- `rgit doctor` now checks git's resolved version against the floor
  `rgit` relies on (`git commit --trailer`, git 2.32+), not just its
  presence on `PATH`. Informational, like every other doctor check — a
  below-floor git is reported, not refused. See
  [`docs/INSTALL.md`](docs/INSTALL.md#prerequisites).

- `rgit completion fish`, alongside the existing bash and zsh scripts —
  subcommands, per-subcommand flags, and live `FILE:SYMBOL` completion
  through fish's own `complete`-driven model. See
  [`docs/USAGE.md`](docs/USAGE.md#shell-completion).

- Release artifacts now include darwin/amd64 and darwin/arm64, built
  natively on a `macos-latest` runner (`make cross-darwin`) rather than
  cross-compiled — zig, what the linux/windows matrix uses, cannot supply a
  macOS SDK. Covered by the same `SHA256SUMS` and cosign signature as the
  other three artifacts. See
  [`docs/INSTALL.md`](docs/INSTALL.md#cross-builds).

- `scripts/install.sh` now downloads and verifies the darwin/amd64 and
  darwin/arm64 release artifacts on macOS, using `shasum` for checksum
  verification. See [`docs/INSTALL.md`](docs/INSTALL.md#install-script).

- `scripts/install.sh` automatically verifies `SHA256SUMS` with cosign when
  cosign is available, while retaining the SHA256-only fallback when it is
  absent. Dry runs never fetch the signature bundle. See
  [`docs/INSTALL.md`](docs/INSTALL.md#install-script).

- `scripts/install.ps1` adds a checksum-verified Windows/amd64 release
  installer. `-DryRun` previews the plan without network access and requires
  an explicit `VERSION` tag. See
  [`docs/INSTALL.md`](docs/INSTALL.md#install-script).

- `scripts/install.ps1` optionally verifies `SHA256SUMS` with cosign when
  cosign is on `PATH`, using the same Sigstore bundle and release-workflow
  identity as `scripts/install.sh`. Without cosign, the SHA256-only path is
  unchanged. `-DryRun` stays network-free. See
  [`docs/INSTALL.md`](docs/INSTALL.md#install-script).

- `rgit symbols FILE` lists every declared symbol the worktree resolver can
  see; bash/zsh/fish `FILE:SYMBOL` completion uses it so clean files still
  complete. `commit` completion calls `rgit symbols --for-commit` so
  structured-data anchors commit would refuse are never suggested. See
  [`docs/USAGE.md`](docs/USAGE.md#shell-completion).

- `rgit blame FILE:SYMBOL` falls back to the `HEAD` blob when the worktree
  file is gone, matching `rgit log`'s HEAD resolution for deleted paths. See
  [`docs/USAGE.md`](docs/USAGE.md#blame).

- `rgit blame --follow-rename` re-resolves the symbol at each rename boundary
  (same one-parse-per-rename trade-off as `log --follow-rename`) and always
  reads the `HEAD` blob under the flag. See
  [`docs/USAGE.md`](docs/USAGE.md#blame).

- `rgit completion pwsh` emits a PowerShell 7 native completer
  (`Register-ArgumentCompleter -Native`) with the same subcommand, flag, and
  `FILE:SYMBOL` surface as bash/zsh/fish. See
  [`docs/USAGE.md`](docs/USAGE.md#shell-completion) and
  [`docs/INSTALL.md`](docs/INSTALL.md#shell-completion).

- `rgit symbols` has a dedicated command section in
  [`docs/USAGE.md`](docs/USAGE.md#symbols) (usage, `--for-commit`, exit
  behaviour), separate from the shell-completion notes.

- Windows CI now exercises the optional cosign verify path for
  `scripts/install.ps1` with mocked downloads (parity with the Linux
  install-script job). Dry-run plan wording matches the Linux
  `cosign/Sigstore bundle` phrase.

- Extensionless shebang sniffing can peek the `HEAD` blob when the worktree
  file is absent, so deleted hooks/scripts keep grammar routing. See
  [`docs/ANCHORS.md`](docs/ANCHORS.md).

- `rgit log --since=DATE [--until=DATE] [PATH...]` now accepts
  `-n`/`--max-count` and forwards git's own commit-count limit; without it,
  the path-scoped history remains unbounded. See
  [`docs/USAGE.md`](docs/USAGE.md#log-by-date-and-path).

- `rgit log FILE:SYMBOL` now accepts `--since`/`--until` and
  `-n`/`--max-count` without losing symbol scope. The same date bounds apply
  to every segment of `--follow-rename`. See
  [`docs/USAGE.md`](docs/USAGE.md#log).

- Successful `rgit commit --porcelain` output now starts with an
  `H<TAB>SHA` record containing the full commit object id, before any target
  rows. Dry runs remain target-only, while `--allow-empty` still reports the
  created commit. See [`docs/CODES.md`](docs/CODES.md#rgit-commit---porcelain).

### Fixed

- Symbol anchors on paths with unmerged index entries now refuse with exit 10;
  naming the path delegates conflict staging to Git. `rgit diff` reads the
  worktree's conflict-marker content for those paths.

- HTML language-server cross-checks now match class-bearing elements by
  stripping the server's `.class` suffix before comparing its `tag#id` name;
  staged HTML extents remain unchanged. See
  [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#language-server-coverage).

- `rgit log` rejects a lone `--` positional with a clear usage error instead
  of failing later during anchor resolve.

- `rgit diff`/`rgit commit` no longer error with "malformed response header"
  in a repo with submodules whose pointer changed. `git cat-file --batch`
  answers a gitlink path with a third response shape (`<sha> submodule`,
  no content) the batched blob reader didn't recognize; it is now treated
  as `Exists=false`, matching the non-batch `CatFile` path's existing
  behaviour for the same case.

- A path that exists in the tree but whose blob was not fetched (partial
  clone, promisor remote unreachable) is a git failure (exit 128), not an
  absent path. See
  [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#partial-clones-without-a-reachable-promisor-remote).

- Index existence honors `core.ignorecase`, matching worktree and `HEAD`
  lookup. A gitignored path already in the index is recognized under a
  folded name the same way, so it is not exit 7.

## [1.2.0] — 2026-08-05

### Added

- Release artifacts now carry a keyless cosign signature over `SHA256SUMS`
  (`SHA256SUMS.sigstore.json`), verifiable against this repo's own release
  workflow identity. See [`docs/INSTALL.md`](docs/INSTALL.md#verify).

- The LSP extent cross-check now covers **HTML**, via
  `vscode-html-language-server`: an id-bearing element (`div#app`) verifies
  against a live server the same way Go, TypeScript, Python, and five other
  grammars already do. See
  [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#language-server-coverage).

  **Errata:** the original note claimed class-bearing HTML elements degrade to
  `[ts-only]`; they do not — the cross-check strips the server's `.class`
  suffix before comparing `tag#id` names (see Unreleased Fixed).

- `--follow-rename` on `rgit log FILE:SYMBOL`, continuing a symbol's history
  past a rename `git log -L`'s own line-range tracking loses (a rename that
  also reorders the symbol within the file): the anchor is re-resolved with
  tree-sitter at each rename boundary instead of trusting that tracking, one
  parse per rename rather than per commit. See
  [`docs/USAGE.md`](docs/USAGE.md#log-across-renames).

- `-p`/`--patch` on `rgit diff`, appending git's own real patch body after
  the aligned/porcelain report — unmodified, the same "not a second format
  `rgit` invents" convention `log -p` and `blame --porcelain` already use.
  Purely additive: the default output with neither flag is unchanged, and
  the patch covers the identical scope and pathspec filter as the report
  above it. Mutually exclusive with `--porcelain`; closes the
  `diff <(git show HEAD:file) file` workaround. See
  [`docs/USAGE.md`](docs/USAGE.md#output).

- `rgit log --since=DATE [--until=DATE] [PATH...]`, a second, unanchored
  invocation shape selected by the presence of either flag: ordinary git
  history bounded by date and, optionally, one or more paths, with no
  `FILE:SYMBOL` at all. Closes the one `git log --since=... -- <paths>`
  carve-out that otherwise had no `rgit` equivalent. `--porcelain` and
  `-p`/`--patch` work exactly as they do on the `FILE:SYMBOL` form. See
  [`docs/USAGE.md`](docs/USAGE.md#log-by-date-and-path).

- `rgit commit` refuses a `FILE:SYMBOL` anchor into a structured-data file
  (JSON, YAML, TOML), a new exit code 12: a spliced extent is not
  guaranteed to agree with one of these formats' own grammar, and nothing
  downstream would catch the resulting malformed blob before it reached
  `HEAD`. `rgit diff`, `rgit blame`, and `rgit log` are unaffected — none of
  them writes a blob — and committing the same file by path still works.
  See [`docs/CODES.md`](docs/CODES.md#exit-12-is-commits-alone).

- `rgit diff A:f.go B:f.go` — exactly two `rev:path` positionals naming the
  identical path at two revisions — compares that file across revisions,
  attributed by symbol like any other scope. A lone (unpaired) `rev:path`,
  or two naming different paths, still refuses (exit 129) as before. See
  [`docs/USAGE.md`](docs/USAGE.md#argument-shape).

- `rgit diff` batches every changed file's git-backed blob read into one
  `git cat-file --batch` process instead of one `git cat-file` subprocess
  per file per side — a large rename or vendor bump no longer pays linear
  git-exec overhead. Porcelain output is unaffected.

- `scripts/install.sh`: a checksum-verified install path for a machine with
  only git — no Go toolchain, no zig. linux/amd64 and linux/arm64 only;
  language servers stay opt-in, as everywhere else. See
  [`docs/INSTALL.md`](docs/INSTALL.md#install-script).

- `rgit doctor --deep` dials each on-PATH language server for real (the
  identical handshake `rgit diff`/`rgit commit` already perform) and reports
  `(reachable)` or `(degraded — handshake timed out or unanswered)` instead
  of the default's bare "on PATH" answer. Not the default: a cold CI host
  with nothing installed should stay instant. See
  [`docs/USAGE.md`](docs/USAGE.md#doctor).

- `rgit context` gains a `B` record — current branch, upstream, and
  ahead/behind counts — sorting first, ahead of `F` and `C`. Absent on an
  unborn branch. See
  [`docs/CODES.md`](docs/CODES.md#rgit-context).

- `rgit diff --sym FILE:member`, when the container is new to `HEAD`, warns
  that `rgit commit` would stage the whole container rather than just the
  named member — the same case `rgit commit` itself already announces, now
  visible before staging too. Fires only under `--sym`; the unfiltered
  listing already shows every sibling as its own row. See
  [`docs/ANCHORS.md`](docs/ANCHORS.md#qualification).

- Extensionless shebang scripts naming `node`, `nodejs`, `tsx`, `ts-node`,
  or `bun` now route to the TypeScript adapter, including via `env -S` and
  through an `npx`/`bunx` package-runner wrapper (`#!/usr/bin/env npx
  tsx`). No new grammar — these already resolved with a `.ts`/etc.
  extension; only the extensionless case was gapped. See
  [`docs/ANCHORS.md`](docs/ANCHORS.md#language-support).

- `rgit diff` now attributes an untracked file by symbol — `MOD` rows for
  each declared symbol, exactly like a brand-new tracked file — instead of
  collapsing it to a single `(untracked)` row. `--sym` filters it the same
  way. The collapsed `UNTRACKED` row survives only for a binary file or one
  whose language has no grammar. See
  [`docs/CODES.md`](docs/CODES.md#rgit-diff---porcelain).

- `rgit doctor --porcelain` lists environment and language-server checks as
  stable `KIND<TAB>NAME<TAB>STATUS<TAB>DETAIL` records instead of the
  aligned human report, matching `rgit languages --porcelain`'s own
  convention. Grammars stay excluded; `rgit languages --porcelain` already
  covers them. See [`docs/CODES.md`](docs/CODES.md#rgit-doctor---porcelain).

- `rgit diff --sym`, `rgit blame`, and `rgit log` now print the ordinal-anchor
  advisory (`[warning] anchor '...' is positional; ...`) that `rgit commit`
  already prints, for the identical anchor form on any command instead of
  only at commit time. See
  [`docs/USAGE.md`](docs/USAGE.md#ordinal-anchor-warnings).

- `-p` as an alias for `--porcelain` on `rgit blame`, matching git blame's
  own flag exactly. See [`docs/USAGE.md`](docs/USAGE.md#blame).

- `rgit languages --in-repo` narrows the grammar listing to adapters with at
  least one matching tracked file in the current repository, advisory only
  (the binary still contains every compiled-in grammar). Requires a git
  repo, unlike the plain form. See [`docs/USAGE.md`](docs/USAGE.md#languages).

- `RGIT_LSP_DIAL_TIMEOUT` and `RGIT_LSP_QUERY_TIMEOUT` env vars override the
  language-server dial and query timeouts (defaults `150ms`/`2s`) without a
  rebuild, for slow hosts or a cold `gopls` index. Unset, malformed, zero, or
  negative values keep the default. See
  [`docs/INSTALL.md`](docs/INSTALL.md#environment-variables).

### Changed

- `rgit context` now emits `F` (diff) records before `C` (commit) records,
  reversing the original order. On a busy branch the bounded 20-commit
  history could crowd out the unbounded, actionable diff section before the
  16 KiB budget was reached; diff rows now survive truncation first. See
  [`docs/USAGE.md`](docs/USAGE.md#context).

### Fixed

- A symbol anchor into an **uninitialized submodule** (`git submodule
  deinit`'s own shape: the directory survives, emptied of its own `.git`)
  now refuses with exit 10, the same "submodule; name the path instead"
  every initialized submodule already gets — previously it fell through to
  a misleading exit 9 ("no grammar registered") once the empty directory's
  contents turned out unparseable. See
  [`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#symlinks-submodules-renames-and-content-filters).

- Exit 3's "did you mean" suggestion now finds a close typo on a name that
  exists only inside a container (e.g. `Gett` → `A.Get`): distance was
  measured against the container-qualified string, which inflated it past
  the match threshold for exactly the case that needed it most. Exit 4's
  message also now says "qualify with one of: ..." instead of "did you
  mean" for candidates that already resolve, just ambiguously. See
  [`docs/CODES.md`](docs/CODES.md#exit-codes).

## [1.1.0] — 2026-07-29

### Added

- A global `-C <path>` option, given before the command, matching
  `git -C <path>`: the repository is discovered from there and relative
  pathspecs and anchors resolve against it, repeats accumulate, and `-C ""`
  is a no-op. Validated before dispatch, so a missing directory argument
  (129) or one that cannot be entered (128) fails whatever command
  followed. See [`docs/USAGE.md`](docs/USAGE.md#global-flags).

- HTML element and id anchors (`div#app`), via a new tree-sitter-html
  adapter. Deliberately narrow: element **+ id only** — no class selectors,
  no `nth-of-type`, no combinators — and an element with no id gets no
  anchor at all, since indexing bare tag names would collide across nearly
  every real document (this resolver has no per-parent scoping). A
  duplicate id is exit 4 through the existing ambiguity machinery, the
  same as two same-named Go functions. The LSP cross-check is not wired,
  matching TOML and SQL's existing `[ts-only]` verdict. See
  [`docs/ANCHORS.md`](docs/ANCHORS.md).

- `rgit context`, one-call repository orientation for an agent's first
  turn. As shipped in 1.1.0, recent commit subjects came first, followed by
  the same per-file, per-symbol diffstat `rgit diff` itself reports for
  everything committable, as a single fixed-shape `C`/`F`/`X` record stream.
  Later, 1.2.0 added `B` and moved `F` before `C`. Pure read composition over
  `internal/gitx` and `internal/diff` —
  no new resolution or attribution machinery, and no flags beyond `--help`:
  the shape is fixed and capped at 16 KiB, truncated with a trailing `X`
  record rather than growing without bound. See
  [`docs/USAGE.md`](docs/USAGE.md#context).

- `rgit log FILE:SYMBOL`, patch-free history of one symbol: one
  `HASH<TAB>SUBJECT`-shaped record per commit that touched its current
  extent, newest first. Reuses anchor resolution and `git log -L`, which
  re-derives the touched range at each ancestor commit itself — no
  per-commit re-parse. Patches are opt-in (`-p`/`--patch`), never default,
  since plain `git log -L` always prints the full patch body. A file
  renamed since a commit loses its history under the old name. See
  [`docs/USAGE.md`](docs/USAGE.md#log).

- `rgit blame FILE:SYMBOL`, bounding `git blame` to one symbol's own extent
  instead of the whole file. Reuses anchor resolution and nothing else: an
  unresolvable anchor is exit 3 (or 4/9), never a silently widened
  whole-file blame. `--porcelain` passes straight through to git's own
  `git blame --porcelain` format. See
  [`docs/USAGE.md`](docs/USAGE.md#blame).

- `SECURITY.md`, a tag-driven release workflow that publishes cross-built
  binaries with their `SHA256SUMS`, and grouped Dependabot updates for Go
  modules and Actions.

- `make cross` now builds SQL support into every cross target when the build
  host has the tree-sitter CLI, rather than always producing SQL-less
  binaries. Generation runs once via `cmd/rgit-install -generate-only`; the
  per-target cost is only compiling the generated C, ~6–7s each.

- Shell completion now offers flags for `languages`, `doctor` and
  `completion`, which previously fell through to nothing in both bash and
  zsh even though all three were offered as subcommands.

### Changed

- Advisory output uses one prefix everywhere: the non-conventional commit
  message warning now reads `[warning] …` like every other advisory, instead
  of `rgit: warning: …`.
- `--help`/`-h` wins wherever it appears on `context`, `doctor`, and
  `completion`, matching `blame`, `log`, and `languages` — previously those
  three accepted it only as their sole argument, so `rgit context --porcelain
  --help` was a usage error rather than help. `rgit completion <unknown>`
  also prints the command's help, as a missing shell argument already did.
- `rgit-install -generate-only` combined with `-with-servers` installs the
  managed language servers instead of silently skipping them, and an install
  whose manager bin directory cannot be located now warns that PATH
  reachability could not be verified rather than saying nothing.
- `rgit-install -with-servers` installs `gopls@v0.23.0` instead of
  `gopls@latest`, matching the deliberate `tree-sitter-sql` pin: install
  reproducibility no longer drifts under a fixed rgit release. See
  [`docs/INSTALL.md`](docs/INSTALL.md#language-servers).

### Security

- The managed `gopls` socket and its spawn lock now live in a private,
  UID-scoped `0700` directory that is verified — owner, mode, and not a
  symlink — before every dial or spawn, rather than sitting at a predictable
  path in a world-writable temp directory where another user on the host
  could pre-create it and receive file contents via `didOpen`. A directory
  that fails the check degrades to `[ts-only]`. A caller-supplied
  `$RGIT_LSP_SOCKET` is untouched.
- The spawn lock's own staleness check now `Lstat`s the lock path and
  requires a regular file before trusting its mtime, rather than `Stat`ing
  it (following a symlink). A symlink planted at the lock path in the same
  world-writable-by-default runtime directory could otherwise point at an
  old file of another user's choosing, aging the lock artificially and
  convincing an invocation to clear one still legitimately held. A lock
  that fails the check is left in place untouched, same as the lock is
  already treated as best-effort elsewhere.

### Fixed

- Every name in a Go inline multi-name declaration resolves, not just the
  first: `const a, b = 1, 2` indexed only `a`, leaving `b` unresolvable
  where the identical TypeScript shape already worked. Both names share the
  spec's whole extent, since no sub-range names one without the other's
  bytes. See [`docs/ANCHORS.md`](docs/ANCHORS.md).
- `rgit log FILE:SYMBOL` refuses a path containing `:` instead of embedding
  it into `git log`'s own `-L<range>:<path>` argument, which joins the two
  with `:` and has no way to escape one inside `path` -- and, measured
  directly, `git log` refuses the one alternative shape that would avoid
  it (`-L<range>:<path> -- <pathspec>` is a hard error, unlike `blame`'s own
  `-L`, which keeps the range and the path separate).
- Staging a brand new member of a container whose own name is ambiguous no
  longer falls back to an ordinary insertion. Blob synthesis's container-
  widening step used to treat every resolution failure alike, so a member
  of a container name that collides — two duplicate TOML `[[servers]]`
  headers is the measured shape — produced malformed output instead of the
  same exit-4 ambiguity a direct anchor resolve already gives. HTML element
  anchors no longer risk widening a brand new nested element into an
  unrelated, coincidentally same-named element elsewhere in the document;
  a fresh HTML insert now always lands at its own sibling position instead.
- `rgit diff` no longer silently shrinks a file's region set when a name
  `resolve.DeclOrder` emits fails to resolve — a condition that only ever
  signals an internal resolver inconsistency, never a legitimate input.
  It now fails loudly instead of mis-reporting that file's rows with
  nothing to say why.
- `rgit diff` no longer claims a language server verified extents it never
  compared. A file whose only cross-checked resolutions are pseudo-anchors
  — one whose sole anchor is `@imports`, say — reported a completed
  cross-check and suppressed `[ts-only]`, while `rgit commit`'s per-anchor
  form already degraded on the identical input. Both now answer through one
  shared verdict, so the two cannot disagree. See
  [`docs/CODES.md`](docs/CODES.md).
- A stale or incompatible language-server socket no longer pins every later
  invocation to `[ts-only]`: a managed socket that fails the handshake is
  unlinked and the next candidate tried. Spawn-on-demand also unlinks a dead
  daemon's leftover socket instead of failing its own bind forever, and a
  stale spawn lock is reclaimed and retried inside the same invocation.
- `DocumentSymbols` closes each document it opens, so a long-lived `gopls`
  no longer accumulates open documents across an invocation's anchors.
- A nil `*lsp.Session` degrades explicitly instead of dialling and leaking a
  client nobody closes.
- Binary detection samples a bounded prefix instead of reading a whole file:
  classifying an anchor no longer slurps a large worktree file, nor
  materializes an entire HEAD blob for a path that is only being sniffed.
- The exit-9 message names the path and whether shebang sniffing ran. An
  extensionless file produced a dangling "no grammar registered for " that
  hid the fallback entirely.
- `rgit diff --sym` on an anchor whose file has no grammar printed
  `resolve: "NAME": unresolved` — the same label exit 3 uses — instead of
  naming what docs/CODES.md's exit-9 row actually means. It now says
  `unsupported language`.
- `rgit commit --dry-run` warns about an untracked file it cannot read
  rather than silently reporting low line counts.
- `make clean` removes `./rgit-install`, which it built and `.gitignore`
  already listed.
- The unresolved-argument diagnostic says "rules considered" — it listed
  pathspec magic as tried even when a leading colon had ruled it out.
- SQL parser generation no longer deletes the previous `csrc/` before the
  replacement is safely in place; a failed finalize restores it rather than
  leaving neither.
- `rgit-install -with-servers` exits non-zero when a managed server fails,
  instead of reporting `FAILED` and exiting 0, and each install is bounded by
  a timeout rather than running unbounded against a hung registry.
- TypeScript and TSX no longer rebuild their tree-sitter language on every
  parse; every other adapter already cached it once at registration.
- `PeekShebangLine` no longer reports success for an empty file or a genuine
  read error, where any successful open used to be treated as sufficient.

- The install docs named `~/.local/bin/rgit` as the uninstall target, which
  the default install never writes to — it targets `$GOBIN`, else
  `$(go env GOPATH)/bin`. The stripped-size figure was also stale by six
  grammars.
- `rgit doctor` aligns its detail column across both report sections. A
  language-server label longer than the old fixed 24-character field pushed
  its own path out of line, and `[ok]` / `MISSING` being different widths
  shifted the name column by status. Both are padded now.
- `rgit blame --` and `rgit log --` no longer panic. A bare `--` is consumed
  whole by argument classification's own rule 1 ("everything after `--` is
  a pathspec, always") and yields nothing to classify; both commands now
  report the same "requires a `FILE:SYMBOL` anchor" refusal, exit 129, that
  a missing positional already gets.
- `rgit blame` and `rgit log` reject an unrecognized `-`-prefixed flag
  (`rgit blame --nope`) before positional classification instead of
  silently treating it as the `FILE:SYMBOL` anchor. The usage-error wording
  for an unrecognized argument is now the same shape across `blame`, `log`,
  `languages`, and `doctor` — `rgit: <command>: unrecognized argument
  %q` — where each previously used its own phrasing.
- `rgit context`'s output stream can no longer exceed its documented 16 KiB
  cap. The trailing `X\tTRUNCATED\t<n>` record was appended unconditionally
  after the budget-bounded loop, so its own bytes could push the total past
  budget; the budget check now reserves room for that record up front.
- Shell completion's symbol lookup after `FILE:` no longer fires for
  `rgit context`, `languages`, `doctor`, or `completion` — none of which
  takes a `FILE:SYMBOL` target — and is limited to `diff`, `commit`,
  `blame`, and `log`, the commands that actually accept one.

## [1.0.0] — 2026-07-28

First public release.

`rgit` is `git add <pathspec> && git commit` at symbol granularity. Naming
`auth.go:ValidateToken` commits that one function — doc comment, attributes,
body — and leaves every other edit in the file uncommitted. Two commands,
`diff` and `commit`; everything else stays plain `git`.

What ships:

- **Symbol anchors** — `FILE:NAME` addresses a declaration or a container
  member, with `@header`, `@imports`, and `@toplevel` reaching the regions no
  symbol owns ([`docs/ANCHORS.md`](docs/ANCHORS.md)).
- **Bare positionals** — pathspecs, revisions, and anchors mix freely in one
  invocation under a six-rule precedence table, with no escape syntax
  ([`docs/USAGE.md`](docs/USAGE.md#argument-shape)).
- **Ten grammars unconditionally** — Go, TypeScript, TSX/JavaScript, Python,
  Markdown, Shell, YAML, CSS, JSON, and TOML — plus SQL behind the `rgit_sql`
  build tag ([`docs/INSTALL.md`](docs/INSTALL.md#sql-support)).
- **Language-server cross-check** for 9 of those 11 grammars, with tree-sitter
  always producing the extent that gets staged. A missing or cold server
  degrades to `[ts-only]` rather than blocking
  ([`docs/LIMITATIONS.md`](docs/LIMITATIONS.md#language-server-coverage)).
- **A machine contract** — stable exit codes and `--porcelain` records, with
  `rgit completion bash|zsh` as an in-repo consumer of the latter
  ([`docs/CODES.md`](docs/CODES.md)).
- **Git semantics throughout** — git's exit codes, pathspecs, hooks, filters,
  trailers, and signing, because git does all of it. Divergence is a bug
  ([`docs/USAGE.md`](docs/USAGE.md#behaviour-inherited-from-git)).

Known limitations are catalogued in
[`docs/LIMITATIONS.md`](docs/LIMITATIONS.md); designs accepted but not built,
and the measurements that closed a question, live in canon pattern
`patterns-todo-00002`.
