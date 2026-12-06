# HUMANS.md

Run and use `rgit`. Internals: [AGENTS.md](AGENTS.md).

## Quick start

```bash
cd /some/git/repo
rgit diff                                        # what can I commit?
rgit commit -m "fix(auth): reject expired" auth.go:ValidateToken
rgit land --repos .                              # gate, then push or open a land PR
rgit -C /some/other/repo diff                    # ...without standing in it
```

```bash
brew install rethunk-tech/tap/rgit
```

Windows:

```powershell
scoop bucket add mortar https://github.com/Rethunk-Tech/scoop-bucket
scoop install mortar/rgit
```

Build, env vars, verify, uninstall: [docs/INSTALL.md](docs/INSTALL.md).

```bash
source <(rgit completion bash)
```

```zsh
source <(rgit completion zsh)    # after compinit
```

```fish
rgit completion fish | source
```

```powershell
rgit completion pwsh | Invoke-Expression
```

Every `v*` release also ships `rgit-completions-man.tar.gz` (listed in `SHA256SUMS`):

```sh
curl -fsSLO https://github.com/Rethunk-Tech/rethunk-git-cli/releases/latest/download/rgit-completions-man.tar.gz
mkdir -p /tmp/rgit-assets
tar -xzf rgit-completions-man.tar.gz -C /tmp/rgit-assets
install -Dm644 /tmp/rgit-assets/rgit.bash ~/.local/share/bash-completion/completions/rgit
install -Dm644 /tmp/rgit-assets/_rgit     ~/.local/share/zsh/site-functions/_rgit
install -Dm644 /tmp/rgit-assets/rgit.fish ~/.config/fish/completions/rgit.fish
install -Dm644 /tmp/rgit-assets/rgit.1    ~/.local/share/man/man1/rgit.1
# pwsh: Add-Content -Path $PROFILE -Value '. /tmp/rgit-assets/rgit.ps1'
```

## What it does

`rgit commit` stages **one symbol at a time** instead of one file. Name `auth.go:ValidateToken` to commit that function — doc comment, attributes, body — leaving other edits in the file uncommitted.

`rgit diff` shows committable anchors that `rgit commit` accepts. `rgit show FILE:SYMBOL` prints one symbol's own bytes, at the worktree or at a revision (`--source`). `rgit find QUERY [DIR...]` locates matching symbols and prints their code without needing the file. `rgit blame FILE:SYMBOL` (worktree, or one revision with `--source`) and `rgit log FILE:SYMBOL` (`HEAD`, or one revision with `--source`) bound those commands to a symbol's extent ([docs/USAGE.md](docs/USAGE.md)). `rgit context` streams branch, warnings, diff rows, and recent commits in one call ([docs/CODES.md](docs/CODES.md#output-records)). `rgit land --repos DIR...` gates, then pushes each repo's ahead commits, or opens a PR when GitHub branch rules require it.

Everything else stays plain `git`. Full command reference: [docs/USAGE.md](docs/USAGE.md); anchors: [docs/ANCHORS.md](docs/ANCHORS.md).

## Inherited git behaviour

`rgit commit` with named targets is `git commit --only` at symbol granularity — already-staged work stays out. `-i`/`--include` takes it along. Targets are required; none only with `--amend`, `--allow-empty`, `--fixup`, `--squash` or `--reuse-message`. See [docs/USAGE.md § Behaviour inherited from git](docs/USAGE.md#behaviour-inherited-from-git).

## Anchor limits

Anchors need a parsed syntax tree — refused on binaries, symlinks, submodules, and unsupported languages ([docs/LIMITATIONS.md](docs/LIMITATIONS.md#unsupported-languages)). `rgit commit` also refuses `FILE:SYMBOL` on JSON, JSONC, JSON5, YAML, or TOML (other commands still resolve); name the path instead. Details: [docs/ANCHORS.md § Paths that anchors cannot address](docs/ANCHORS.md#paths-that-anchors-cannot-address).

## Degraded mode

With no language server, `rgit` resolves with tree-sitter alone and prints `[ts-only]` on stderr — safe, skips macro/build-tag cross-checks. Never blocks on a cold server.
