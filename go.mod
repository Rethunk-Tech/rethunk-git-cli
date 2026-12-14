module github.com/Rethunk-Tech/rethunk-git-cli/v4

go 1.27.5

require (
	github.com/aymanbagabas/go-udiff v0.4.2
	github.com/georgeharker/tree-sitter-zsh v0.64.3
	github.com/go-quicktest/qt v1.102.0
	github.com/pelletier/go-toml/v2 v2.4.3
	github.com/spf13/pflag v1.1.0
	github.com/tree-sitter-grammars/tree-sitter-markdown v0.5.1
	github.com/tree-sitter-grammars/tree-sitter-toml v0.7.0
	github.com/tree-sitter-grammars/tree-sitter-yaml v0.7.2
	github.com/tree-sitter/go-tree-sitter v0.25.0
	github.com/tree-sitter/tree-sitter-bash v0.25.1
	github.com/tree-sitter/tree-sitter-css v0.25.0
	github.com/tree-sitter/tree-sitter-go v0.25.0
	github.com/tree-sitter/tree-sitter-html v0.23.2
	github.com/tree-sitter/tree-sitter-json v0.24.8
	github.com/tree-sitter/tree-sitter-python v0.25.0
	github.com/tree-sitter/tree-sitter-rust v0.24.2
	github.com/tree-sitter/tree-sitter-typescript v0.23.2
	go.lsp.dev/jsonrpc2 v1.0.1
	go.lsp.dev/protocol v1.0.1
	go.lsp.dev/uri v1.0.1
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.49.0
)

require (
	github.com/go-json-experiment/json v1.27.2 // indirect
	github.com/google/go-cmp v0.7.0 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/mattn/go-pointer v0.0.1 // indirect
	github.com/rogpeppe/go-internal v1.16.0 // indirect
	github.com/tree-sitter/tree-sitter-zsh v0.0.0-00010101000000-000000000000 // indirect
)

// v0.63.5's binding test imports this path. No module publishes it.
replace github.com/tree-sitter/tree-sitter-zsh => ./internal/resolve/third_party/tree-sitter-zsh

replace github.com/tree-sitter/go-tree-sitter => ./internal/resolve/third_party/go-tree-sitter

// v0.5.1 plus upstream v0.5.4's scanner serialize cap; v0.5.4 has no Go-usable module.
replace github.com/tree-sitter-grammars/tree-sitter-markdown => ./internal/resolve/third_party/tree-sitter-markdown
