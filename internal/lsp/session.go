package lsp

import (
	"context"
	"sync"
)

// Session caches one Client per language for the life of a single rgit
// invocation, so the cost of dialling is flat in the number of anchors
// rather than linear. It matters for the stdio servers: vtsls and pyright
// have no daemon, so every dial is a subprocess spawn and handshake.
//
// A language that degrades is remembered as degraded rather than redialled
// -- a server absent for the first anchor has not appeared by the second.
//
// Dial is safe for concurrent use: mu guards only the maps, and each language
// dials under its own lock, so two goroutines asking for one not-yet-cached
// language share a single dial (internal/diff.parallelFileReports calls Dial
// from many goroutines) while different languages dial in parallel. A *Client
// needs no lock here: its jsonrpc2 Conn is safe for concurrent Call/Notify.
type Session struct {
	mu       sync.Mutex
	clients  map[string]*Client
	degraded map[string]bool
	langMu   map[string]*sync.Mutex
	dial     func(ctx context.Context, lang, repoRoot string) (*Client, bool)
}

func NewSession() *Session {
	return &Session{clients: map[string]*Client{}, degraded: map[string]bool{}, langMu: map[string]*sync.Mutex{}, dial: Dial}
}

// Dial returns a cached client for lang, dialling one on first use. It
// mirrors the package-level Dial's contract: degraded=true with a nil
// client means no live server, which callers treat as normal.
//
// A nil *Session always degrades without dialling anything. This is not
// merely nil-safety: internal/diff/run.go sets sess to nil for exactly one
// reason -- a revision-to-revision diff has no worktree for a language
// server to view, so it skips the cross-check entirely -- and every
// production caller already guards on that nil before calling Dial at all.
// Falling through to the package-level Dial here instead would hand back a
// live client (a subprocess, for the stdio servers) that this call's own
// nil receiver proves nobody holds a Session to Close, leaking it for the
// life of the daemon or process.
func (s *Session) Dial(ctx context.Context, lang, repoRoot string) (*Client, bool) {
	if s == nil {
		return nil, true
	}
	s.mu.Lock()
	lm := s.langMu[lang]
	if lm == nil {
		lm = &sync.Mutex{}
		s.langMu[lang] = lm
	}
	s.mu.Unlock()

	lm.Lock()
	defer lm.Unlock()

	s.mu.Lock()
	deg, c := s.degraded[lang], s.clients[lang]
	s.mu.Unlock()
	if deg {
		return nil, true
	}
	if c != nil {
		return c, false
	}

	client, failed := s.dial(ctx, lang, repoRoot)
	s.mu.Lock()
	defer s.mu.Unlock()
	if failed {
		s.degraded[lang] = true
		return nil, true
	}
	s.clients[lang] = client
	return client, false
}

// Close shuts every cached client down. Callers own the session for one
// invocation and must call this. A one-shot stdio server is killed on close;
// a brokered one stays up for the next invocation.
//
// Not itself guarded by mu: every production caller closes a session only
// after every goroutine that might call Dial on it has already finished
// (internal/diff.parallelFileReports' own sync.WaitGroup, run.go), so Close
// never actually races a live Dial in practice -- but see it as a plain
// sequential call, not something safe to invoke concurrently with Dial.
func (s *Session) Close() {
	if s == nil {
		return
	}
	for lang, c := range s.clients {
		_ = c.Close()
		delete(s.clients, lang)
	}
}
