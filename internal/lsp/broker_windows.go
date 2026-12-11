//go:build windows

package lsp

import "context"

// dialBroker never reaches a broker on Windows: Go cannot hand a bound unix
// listener to a child process there, so every stdio dial is one-shot.
func dialBroker(context.Context, serverSpec, string) (*Client, bool) { return nil, false }
