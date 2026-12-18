# AGENTS.md

Internals for changing this repo. Usage: [HUMANS.md](HUMANS.md). Process: [CONTRIBUTING.md](CONTRIBUTING.md).

## The one invariant

**`rgit commit <targets>` is `git commit --only` at symbol granularity.** Targets are required; none only with `--amend`, `--allow-empty`, `--fixup`, `--squash` or `--reuse-message`. Match git wherever git has an opinion. Divergence needs an explicit PR argument. One divergence: a directory target also stages untracked files beneath it, as `git add DIR` does (the root target `.`/`:/` stays tracked-only and warns), since `--only` refusing them silently dropped new trees from commits.

Inherited behaviour: [docs/USAGE.md § Behaviour inherited from git](docs/USAGE.md#behaviour-inherited-from-git).

## File map

| Path | Holds |
| --- | --- |
| [README.md](README.md) | Orientation and doc index |
| [HUMANS.md](HUMANS.md) | Run and use |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Commits, tests, deps, docs policy |
| [CHANGELOG.md](CHANGELOG.md) | Release notes |
| [SECURITY.md](SECURITY.md) | Vulnerability reporting, hooks/LSP trust |
| [docs/USAGE.md](docs/USAGE.md) | Commands, flags, grammar |
| [docs/ANCHORS.md](docs/ANCHORS.md) | Anchor syntax, extents, special paths |
| [docs/CODES.md](docs/CODES.md) | Exit codes, `--porcelain` formats |
| [docs/INSTALL.md](docs/INSTALL.md) | Build, installer, env vars, verify |
| [docs/LIMITATIONS.md](docs/LIMITATIONS.md) | Non-goals |

`docs/` ships with the tool. Unbuilt work lives in canon pattern `patterns-todo-00002`; this repo has no `TODO.md`.

## Delegation boundary

`rgit` shells out to `git` for everything git already does. It owns symbol-level git plus delivery:

1. **Anchor resolution** — `FILE:NAME` → byte extent.
2. **Blob synthesis** — blob as if only named symbols changed.
3. **Argument precedence** — pathspec vs revision vs anchor.
4. **Delivery (`land`)** — the fleet's single ship command. It runs the repo's gate itself on the HEAD it is about to land, then pushes by the branch rules; callers never chain gate and push by hand. `--no-gate` exists only for a caller that already gated the exact commit.

SQL parser generation is not in `rgit`. `make sql-parser` runs `cmd/rgit-install -generate-only`; that is the only `tree-sitter generate` in the repo. Plain `go build` / `go test` never set `-tags rgit_sql`.

Hooks, filters, pathspecs, trailers, amend — git's. No `go-git`. One deliberate divergence: a hook rejecting the commit rolls staging back to its pre-commit state, index entries only, no worktree file written (docs/USAGE.md § Behaviour inherited from git).

## Synthesis invariants

Breaking one is silent. Mechanism: `internal/synth` (splice order, EOF newline) and `internal/resolve` (extent scope).

| Invariant | Why |
| --- | --- |
| `hash-object` **must** carry `--path` | Without `--path`, filters are bypassed |
| EOF newline inherited, never normalized | Git tracks a missing EOF newline |
| Multiple extents apply in **reverse byte-offset order** | Earlier replacements invalidate later offsets |
| Resolve every target before staging any | Failure must leave index untouched |
| Resolver indexes bare **and** qualified names | Bare absence → "did you mean" not "qualify it" |
| `@imports` spans N nodes | Go: one `import_declaration`; TS/Python: one `import_statement` per import |
| `commit` refuses `FILE:SYMBOL` on JSON/JSONC/JSON5/YAML/TOML | Spliced extent may disagree with grammar |

## Resolution model

Tree-sitter resolves; LSP **verifies** declaration-only extent (doc comment stripped). No daemon or cold index → `[ts-only]` on stderr; never block on a cold server.

## State

Persistent caches live under `$XDG_CACHE_HOME` (default `~/.cache`). Repository state is git's alone. Everything rgit writes:

| Path | Holds |
| --- | --- |
| `land/`, `land-branch/` under the cache | Gate logs, pruned past 14 days on each write |
| `rgit/find/` under the cache | Content-keyed declarations, pruned after 14 days untouched on write |
| `rgit/github-settings.json` (and its `.lock`) under the cache | Branch rules and merge methods, 24 h; an expired entry still answers when the lookup fails. The lock serializes writers across processes; a writer that waits 10 s proceeds unlocked |
| `rgit-commit.lock` in the git directory | The OS lock serializing every real `commit` |
| `rgit-land.lock` in the common git directory | One `land` per repo at a time; a second waits |
| `rgit-only-*` in system temp | `commit --only`'s private index; a killed run's is swept after an hour by the next one |
| `rgit-index-*` beside the index | Short-lived copy while staging, plus git's own `index.lock` |
| `rgit-<uid>` in `$XDG_RUNTIME_DIR` (or system temp) | One socket per kept-alive server, gopls included (`rgit-broker-*`), each with its spawn lock and pidfile; `0700`, owner-verified before dial (`internal/lsp/dial.go`) |

## Self-hosting

`rgit` commits its own changes, so a fix under `internal/synth` or `internal/resolve` is inert until `make install` replaces the binary: a fixed defect that still reproduces means comparing `rgit --version` with HEAD. Keep one install at the default prefix; a second copy earlier on `PATH` shadows it.

## Gate budget

`.gate.toml` runs `go build -race ./...` first, then lint, `go test -race -short ./...`, and govulncheck (`GOFLAGS=-race`) in parallel once build finishes (each declares `needs = ["build"]`, which a subset run such as `gate run xcheck` pulls in). Concurrent gates that each compile the cgo grammars cost about 115 CPU-s apiece; `needs` keeps that to one compile. Gitleaks, actionlint, shellcheck and the install-script check overlap the build. A SQL-tag lane (`rgit_sql`) over the packages holding tagged files runs beside test; CI runs it in the full job. CI's full test run and `make xcheck` are `e2e = true` gates (`gate --e2e`): they need every language server and add about 25 s.

The race detector covers the unit lane locally (CI's full race run needs gopls, rust-analyzer and tree-sitter-cli, which `-short` skips). Plain lint or vuln beside a `-race` test compiles the grammars a second time.
