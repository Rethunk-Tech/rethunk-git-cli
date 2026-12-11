package diff

import "testing"

// A second source waits until the first is released, and one larger than the
// budget is charged the whole budget, so it runs alone rather than never.
func TestSourceBudget_WaitsForRelease(t *testing.T) {
	t.Parallel()
	b := newSourceBudget(10)
	first := b.acquire(6)
	got := make(chan int64)
	go func() { got <- b.acquire(100) }()
	b.release(first)
	if w := <-got; w != 10 {
		t.Fatalf("oversize weight = %d; want the whole budget, 10", w)
	}
	if b.used != 10 {
		t.Fatalf("used = %d; want 10 held by the oversize source", b.used)
	}
}
