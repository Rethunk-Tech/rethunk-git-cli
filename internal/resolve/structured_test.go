package resolve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rethunk-Tech/rethunk-git-cli/v4/internal/gittest"
)

// TestIsStructuredData pins the guard `rgit commit FILE:SYMBOL` applies before
// staging: the grammars whose spliced extent may disagree with their own
// parser answer true, and every language a symbol anchor is safe in answers
// false. A false negative here is silent -- the malformed blob lands in HEAD
// looking like a normal commit.
func TestIsStructuredData(t *testing.T) {
	t.Parallel()

	tests := []struct {
		ext  string
		want bool
	}{
		{".json", true},
		{".jsonc", true},
		{".json5", true},
		{".yaml", true},
		{".yml", true},
		{".toml", true},
		{".go", false},
		{".ts", false},
		{".py", false},
		{".md", false},
		{".rs", false},
	}
	for _, tt := range tests {
		t.Run(tt.ext, func(t *testing.T) {
			t.Parallel()
			lang, ok := ForExtension(tt.ext)
			if !ok {
				t.Fatalf("ForExtension(%q) is not registered", tt.ext)
			}
			if got := IsStructuredData(lang); got != tt.want {
				t.Errorf("IsStructuredData(%s) = %v; want %v", tt.ext, got, tt.want)
			}
		})
	}
}

// TestGatedTag_UnknownExtension reports no gate for a language that has no
// build tag at all, so the caller prints "unsupported" rather than sending the
// user off to rebuild with a tag that does not exist.
func TestGatedTag_UnknownExtension(t *testing.T) {
	t.Parallel()

	if tag, ok := GatedTag(".rb"); ok {
		t.Errorf("GatedTag(\".rb\") = (%q, true); want ok=false", tag)
	}
}

func TestResolve_ParenthesisedKeyBeatsReceiverRewrite(t *testing.T) {
	t.Parallel()
	lang, ok := ForExtension(".json")
	if !ok {
		t.Fatal(".json is not registered")
	}
	src := []byte("{\n  \"(a)\": 1,\n  \"a\": 2\n}\n")
	res, err := Resolve(lang, src, "(a)")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(src[res.Extent.Start:res.Extent.End]); !strings.Contains(got, `"(a)"`) {
		t.Errorf("(a) extent = %q; want the \"(a)\" key", got)
	}
}

// A nested key "(a)" found through the bare-name index beats the receiver
// rewrite, beside a sibling "a".
func TestResolve_NestedParenthesisedKeyBeatsReceiverRewrite(t *testing.T) {
	t.Parallel()
	lang, ok := ForExtension(".json")
	if !ok {
		t.Fatal(".json is not registered")
	}
	src := []byte("{\n  \"o\": {\n    \"(a)\": 1,\n    \"a\": 2\n  }\n}\n")
	res, err := Resolve(lang, src, "(a)")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(src[res.Extent.Start:res.Extent.End]); !strings.Contains(got, `"(a)"`) {
		t.Errorf("(a) extent = %q; want the \"(a)\" key", got)
	}
}

func TestResolve_DeepJSONScaling(t *testing.T) {
	nested := func(depth int) string {
		return strings.Repeat(`{"a":`, depth) + `0` + strings.Repeat("}", depth)
	}
	dir, _ := gittest.RepoWithFile(t.Context(), t, "deep.json", nested(12000), "add deep json")
	src, err := os.ReadFile(filepath.Join(dir, "deep.json"))
	if err != nil {
		t.Fatal(err)
	}
	lang, ok := ForExtension(".json")
	if !ok {
		t.Fatal(".json is not registered")
	}
	measure := func(src []byte, depth int) time.Duration {
		t.Helper()
		start := time.Now()
		file, err := Open(lang, src)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if got := len(file.DeclOrder()); got != depth {
			t.Fatalf("got %d declarations, want %d", got, depth)
		}
		return time.Since(start)
	}
	small := measure([]byte(nested(1500)), 1500)
	large := measure(src, 12000)
	if limit := max(30*small, 4*time.Second); large > limit {
		t.Fatalf("nested JSON scales too slowly: 1500 levels %s, 12000 levels %s (limit %s)", small, large, limit)
	}
}

// assertLinearDepth times DeclOrder at depth and depth/8. A ratio, not a
// wall-clock bound, so a race-instrumented or loaded run slows both sides:
// linear work grows about 8x, the quadratic append it guards grows 64x.
func assertLinearDepth(t *testing.T, ext string, depth int, src func(int) string) {
	t.Helper()
	lang, ok := ForExtension(ext)
	if !ok {
		t.Fatalf("%s is not registered", ext)
	}
	measure := func(n int) time.Duration {
		start := time.Now()
		order, err := DeclOrder(lang, []byte(src(n)))
		if err != nil {
			t.Fatal(err)
		}
		if len(order) != n {
			t.Fatalf("got %d declarations, want %d", len(order), n)
		}
		return time.Since(start)
	}
	// One pause on a shared CI runner can stretch either side, so only a miss on every try is a failure.
	for try := 1; ; try++ {
		small := measure(depth / 8)
		large := measure(depth)
		limit := max(24*small, time.Second)
		if large <= limit {
			return
		}
		if try == 3 {
			t.Fatalf("nested %s scales too slowly: %d levels %s, %d levels %s (limit %s)", ext, depth/8, small, depth, large, limit)
		}
	}
}

func TestResolve_DeepCSSLinear(t *testing.T) {
	assertLinearDepth(t, ".css", 20000, func(n int) string { return strings.Repeat("a{", n) + strings.Repeat("}", n) })
}

func TestResolve_DeepRustModLinear(t *testing.T) {
	assertLinearDepth(t, ".rs", 10000, func(n int) string { return strings.Repeat("mod a {\n", n) + strings.Repeat("}\n", n) })
}

func TestOpenContext_CancelledReturnsCtxErr(t *testing.T) {
	lang, ok := ForExtension(".json")
	if !ok {
		t.Fatal(".json is not registered")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	file, err := OpenContext(ctx, lang, []byte(`{"a":{"b":1}}`))
	if !errors.Is(err, context.Canceled) {
		file.Close()
		t.Fatalf("got err %v, want context.Canceled", err)
	}
}
