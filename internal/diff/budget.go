package diff

import "sync"

// parseSourceBudget is how many bytes of source the report workers parse at
// once. A parse holds many times its source in tree nodes, so a worker count
// alone lets a run of multi-megabyte files multiply by maxConcurrentFileReports;
// ordinary source files never reach it.
const parseSourceBudget = 16 << 20

// sourceBudget bounds the source bytes in flight across workers.
type sourceBudget struct {
	mu          sync.Mutex
	freed       *sync.Cond
	limit, used int64
}

func newSourceBudget(limit int64) *sourceBudget {
	b := &sourceBudget{limit: limit}
	b.freed = sync.NewCond(&b.mu)
	return b
}

// acquire waits until weight fits beside the sources in flight and returns
// the weight to release. A source larger than the whole budget is charged the
// whole budget, so it runs alone instead of never.
func (b *sourceBudget) acquire(weight int64) int64 {
	weight = min(weight, b.limit)
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.used+weight > b.limit {
		b.freed.Wait()
	}
	b.used += weight
	return weight
}

func (b *sourceBudget) release(weight int64) {
	b.mu.Lock()
	b.used -= weight
	b.mu.Unlock()
	b.freed.Broadcast()
}

var reportBudget = newSourceBudget(parseSourceBudget)
