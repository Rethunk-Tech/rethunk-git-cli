# Vendored go-tree-sitter

Upstream: <https://github.com/tree-sitter/go-tree-sitter> v0.25.0, wired in by the `replace` in the root `go.mod`.

## Local patches

- `allocator.go`, `SetAllocator`: when all four arguments are nil it passes NULLs to `ts_set_allocator` and returns, so tree-sitter calls libc directly. Upstream installs its Go trampolines even then, which makes every allocation and free a C-to-Go-to-C round trip. Not yet offered upstream.
