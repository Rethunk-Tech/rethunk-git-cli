//go:build rgit_xcheck

// Command xcheck measures the LSP cross-check against a real corpus: it
// drives the same three public seams `rgit diff` uses -- resolve.Open plus
// File.DeclExtents for the declaration list, resolve.Resolve per anchor,
// lsp.Session.Dial plus Client.DocumentSymbols for the server's outline,
// and resolve.MatchAndCompare for the verdict -- and logs every
// disagreement instead of collapsing them into one exit code. It answers
// the question a fixture cannot: across real source, how often does the
// comparison fire, and when it fires, which side is wrong.
//
// Behind the rgit_xcheck tag so it never enters the shipped binary. It is
// committed rather than rebuilt per measurement because two defects in
// throwaway versions of it each produced confident, wrong numbers, and
// neither was visible in the output:
//
//   - Corpus paths must be absolute. A list of relative paths measures
//     nothing at all wherever the harness is run from a different
//     directory, and reports success with an empty table.
//   - A stdio language server is one-shot. Caching one session per
//     language measures only the first file of each; gopls alone survives
//     it, being a socket daemon, which makes Go look correct while every
//     other grammar silently reports a single file.
//
// Pseudo-anchors are skipped, matching CrossCheckExtents.
//
// -strict fails when an installed server answers nothing; a server that is not
// installed is skipped. Where a
// server is not already installed, put it in a scratch prefix and on PATH for
// the run alone rather than in a PATH directory, which would silently swap
// the tool the rest of the session uses:
//
//	npm install --prefix /var/tmp/rgit-lsp-scratch pyright
//	PATH="/var/tmp/rgit-lsp-scratch/node_modules/.bin:$PATH" \
//	  go run -tags rgit_xcheck ./cmd/xcheck -root <workspace> <files...>
//
// Python was the grammar this went unrun against longest, and running it is
// what turned pyright's binding-line convention from an assumption into
// lang_python.go's own trimDeclOnlyEnd.
package main

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v3/internal/lsp"
	"github.com/Rethunk-Tech/rethunk-git-cli/v3/internal/resolve"
)

func main() {
	dump := flag.Bool("dump", false, "print every server symbol per file")
	timeout := flag.Duration("timeout", 25*time.Second, "per-file budget")
	rootFlag := flag.String("root", ".", "workspace root handed to the server")
	strict := flag.Bool("strict", false, "exit non-zero on any disagreement, or when an installed server answered nothing")
	flag.Parse()

	// Dial's defaults are sized for an interactive diff; a cold server on a
	// fresh runner needs the whole per-file budget to initialise.
	for _, k := range []string{"RGIT_LSP_DIAL_TIMEOUT", "RGIT_LSP_QUERY_TIMEOUT"} {
		if os.Getenv(k) == "" {
			os.Setenv(k, timeout.String())
		}
	}

	root, _ := filepath.Abs(*rootFlag)
	sessions := map[string]*lsp.Session{}
	defer func() {
		for _, s := range sessions {
			s.Close()
		}
	}()

	failed := 0
	type counts struct{ files, compared, agree, disagree, notNamed int }
	stats := map[string]*counts{}

	for _, path := range flag.Args() {
		abs, err := filepath.Abs(path)
		if err != nil {
			failed++
			continue
		}
		src, err := os.ReadFile(abs)
		if err != nil {
			failed++
			continue
		}
		lang, ok := resolve.ForPathFolding(abs, src, false)
		if !ok {
			failed++
			continue
		}
		name := lang.Name()
		if stats[name] == nil {
			stats[name] = &counts{}
		}
		st := stats[name]

		f, err := resolve.Open(lang, src)
		if err != nil {
			failed++
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), *timeout)
		sess, client := dialRetry(ctx, name, root)
		if client == nil {
			cancel()
			sess.Close()
			f.Close()
			failed++
			continue
		}
		symbols, err := client.DocumentSymbols(ctx, abs, name, src)
		cancel()
		if err != nil {
			sess.Close()
			f.Close()
			failed++
			continue
		}
		st.files++
		if *dump {
			fmt.Printf("== %s (%s)\n", abs, name)
			for _, s := range symbols {
				fmt.Printf("   server: %-45q container=%-20q L%d..L%d\n", s.Name, s.Container, s.StartLine+1, s.EndLine+1)
			}
		}
		for _, d := range f.DeclExtents() {
			res, rerr := f.Resolve(d.Anchor)
			if rerr != nil || res == nil || res.Pseudo {
				continue
			}
			found, cerr := resolve.MatchAndCompare(src, res, symbols)
			switch {
			case !found:
				st.notNamed++
				if *dump {
					fmt.Printf("   NOTNAMED %q\n", d.Anchor)
				}
			case cerr != nil:
				st.compared++
				st.disagree++
				fmt.Printf("DISAGREE\t%s\t%s\t%s\t%v\n", name, abs, d.Anchor, cerr)
			default:
				st.compared++
				st.agree++
			}
		}
		f.Close()
		sess.Close()
	}

	fmt.Fprintf(os.Stderr, "files with no server answer: %d\n", failed)
	langs := slices.Sorted(maps.Keys(stats))
	fmt.Println("\nlang\tfiles\tcompared\tagree\tdisagree\tnotNamed")
	bins := map[string]string{}
	for _, si := range lsp.Servers() {
		for _, l := range si.Languages {
			bins[l] = si.Bin
		}
	}
	disagreed, measured, mute := 0, 0, 0
	for _, l := range langs {
		s := stats[l]
		disagreed += s.disagree
		if _, err := exec.LookPath(bins[l]); err == nil && s.files == 0 {
			mute++
			fmt.Fprintf(os.Stderr, "installed server for %s answered nothing\n", l)
		}
		measured += s.files
		fmt.Printf("%s\t%d\t%d\t%d\t%d\t%d\n", l, s.files, s.compared, s.agree, s.disagree, s.notNamed)
	}

	// notNamed is deliberately not a failure: a server legitimately declines
	// to name some anchors (at-rules, nested rules) and always has. Only a
	// real range disagreement, or a server that never answered at all, means
	// the run measured something other than what it set out to.
	if *strict && (disagreed > 0 || measured == 0 || mute > 0) {
		fmt.Fprintf(os.Stderr, "strict: %d disagreements, %d files measured, %d installed servers silent\n", disagreed, measured, mute)
		os.Exit(1)
	}
}

// dialRetry keeps dialling until ctx ends: a socket server (gopls) is spawned
// by its first Dial and only answers a later one, and Dial caches a degraded
// language per session, so every attempt needs a fresh session.
func dialRetry(ctx context.Context, lang, root string) (*lsp.Session, *lsp.Client) {
	for {
		sess := lsp.NewSession()
		if client, _ := sess.Dial(ctx, lang, root); client != nil {
			return sess, client
		}
		sess.Close()
		select {
		case <-ctx.Done():
			return lsp.NewSession(), nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}
