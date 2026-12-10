package resolve

import (
	"strings"
	"testing"
)

// A generic impl's members keep type parameters in the qualified name,
// "Stack<T>::push", but callers write "Stack::push" as Rust paths do.
func TestResolve_RustGenericImplWithoutTypeParams(t *testing.T) {
	t.Parallel()

	const src = `pub struct Stack<T> { items: Vec<T> }

impl<T> Stack<T> {
    pub fn push(&mut self, item: T) { self.items.push(item); }
}
`
	lang, ok := ForExtension(".rs")
	if !ok {
		t.Fatal("ForExtension(.rs) missing")
	}
	for _, tt := range []struct{ anchor, want string }{
		{"Stack::push", "pub fn push"},
		{"Stack<T>::push", "pub fn push"},
	} {
		res, err := Resolve(lang, []byte(src), tt.anchor)
		if err != nil {
			t.Errorf("Resolve(%q) = %v; want it to resolve", tt.anchor, err)
			continue
		}
		if got := string(srcAt([]byte(src), res.Extent)); !strings.Contains(got, tt.want) {
			t.Errorf("Resolve(%q) extent = %q; want it to cover %q", tt.anchor, got, tt.want)
		}
	}
}
