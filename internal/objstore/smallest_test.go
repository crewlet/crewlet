package objstore_test

import (
	"cmp"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore"
)

// A WINDOW HOLDS THE SMALLEST KEYS THAT IT WAS GIVEN, in whatever order and however often each, every one with what came
// first with it; it says how far it goes, and that there is more exactly where it was given more.
func TestSmallestKeepsTheSmallest(t *testing.T) {
	t.Parallel()
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 1))
		n := 1 + r.IntN(8)
		kept := objstore.NewSmallest[int, int](n, cmp.Compare[int])
		first := map[int]int{}
		for i := range r.IntN(40) {
			k := r.IntN(30)
			if _, again := first[k]; !again {
				first[k] = i
			}
			most := slices.Sorted(maps.Keys(first))
			if kept.Add(k, i) != (len(most) <= n || k <= most[n-1]) {
				t.Fatalf("seed %d: Add(%d) over %v, of which it keeps %d, says the wrong thing about more", seed, k, most, n)
			}
		}
		all := slices.Sorted(maps.Keys(first))
		want := map[int]int{}
		for _, k := range all[:min(n, len(all))] {
			want[k] = first[k]
		}
		if got := kept.Held(); !maps.Equal(got, want) {
			t.Fatalf("seed %d: it keeps %v of %v, want %v", seed, got, all, want)
		}
		through, more := kept.Through()
		if more != (len(all) > n) || len(all) > 0 && through != all[min(n, len(all))-1] {
			t.Fatalf("seed %d: it goes through %d with more %t, of %v and %d", seed, through, more, all, n)
		}
	}
}
