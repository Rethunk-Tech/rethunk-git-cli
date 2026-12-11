package lsp

import (
	"bufio"
	"os"
	"testing"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/lsptest"
)

func TestMain(m *testing.M) {
	if logPath := os.Getenv(fakeLSPEnv); logPath != "" {
		fakeLSP(logPath)
		return
	}
	os.Exit(lsptest.RunWithoutManagedDaemon(m))
}

// fakeLSPEnv turns a re-execution of this test binary into a stdio language
// server that logs to the named file, the way brokerEnv turns it into a
// broker. No server is compiled, and none of the machine's own is touched.
const fakeLSPEnv = "RGIT_TEST_FAKE_LSP"

// fakeLSP names its one symbol after the text of the open document, so a
// caller sees exactly which text the server answered for. The text "crash"
// kills it mid-query and "hang" leaves the query unanswered.
func fakeLSP(logPath string) {
	note := func(line string) {
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // test log path from the test's own env
		if err != nil {
			os.Exit(3)
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
	reply := func(id, result any) {
		_ = lsptest.WriteFrame(os.Stdout, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	note("start")
	in := bufio.NewReader(os.Stdin)
	open := map[string]string{}
	for {
		msg, ok, err := lsptest.ReadFrame(in)
		if err != nil || !ok {
			return
		}
		method, _ := msg["method"].(string)
		params, _ := msg["params"].(map[string]any)
		doc, _ := params["textDocument"].(map[string]any)
		uri, _ := doc["uri"].(string)
		id, isCall := msg["id"]
		switch method {
		case "textDocument/didOpen":
			if _, dup := open[uri]; dup {
				note("double-open")
			}
			open[uri], _ = doc["text"].(string)
		case "textDocument/didClose":
			delete(open, uri)
		case "textDocument/documentSymbol":
			switch open[uri] {
			case "crash":
				os.Exit(1)
			case "hang":
				continue
			}
			rng := map[string]any{
				"start": map[string]any{"line": 0, "character": 0},
				"end":   map[string]any{"line": 0, "character": 1},
			}
			reply(id, []any{map[string]any{"name": open[uri], "kind": 12, "range": rng, "selectionRange": rng}})
		case "initialize":
			reply(id, map[string]any{"capabilities": map[string]any{}})
		default:
			if isCall {
				reply(id, nil)
			}
		}
	}
}
