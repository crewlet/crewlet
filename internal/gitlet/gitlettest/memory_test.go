package gitlettest_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
)

// A SUITE NODE SIZES ITSELF BY THE MEMORY IT DECLARES, NEVER THE MACHINE'S:
// read off a small machine, a node's reserve takes all its memory, its cache
// gives background work nothing and every expunge is refused, so the suite
// failed on any machine short of about 8 GB and passed on CI (#2492). The
// pool must hold the declared figure and say it was declared, and that figure
// must leave the cache a background budget.
func TestASuiteNodeSizesItselfByItsDeclaredMemory(t *testing.T) {
	f := gitlettest.SoloNode(t, gitlettest.SoloOptions{})
	g := f.GitletNode(0)
	if got := gitlettest.PoolMemory(g); got.Bytes != gitlettest.NodeMemory || got.From != "gitproc.Options.Memory" {
		t.Fatalf("a suite node's pool sized its lanes by %d bytes from %q; want the declared %d",
			got.Bytes, got.From, gitlettest.NodeMemory)
	}
	if budget, ok := g.BackgroundBudget(); !ok || budget <= 0 {
		t.Fatalf("a suite node's cache gives its background work %d (%v); want a budget past zero", budget, ok)
	}
}
