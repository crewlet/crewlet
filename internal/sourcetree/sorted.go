package sourcetree

import (
	"fmt"
	"slices"
)

// Misplaced says which entries of a list are out of byte order or named twice,
// and where each belongs: what a gate over a list that many branches add to
// answers with, so that an addition has one place and two of them rarely meet.
//
// THE FEWEST ENTRIES THAT, MOVED, LEAVE THE LIST IN ORDER, not the first pair
// found out of order: one entry put too early would otherwise be reported as
// every entry below it.
func Misplaced(entries []string) []string {
	// run[i] is the longest ordered run that ends at entry i, and from[i] the
	// entry before it there.
	run, from, last := make([]int, len(entries)), make([]int, len(entries)), -1
	for i, entry := range entries {
		run[i], from[i] = 1, -1
		for j := range i {
			if entries[j] < entry && run[j] >= run[i] {
				run[i], from[i] = run[j]+1, j
			}
		}
		if last < 0 || run[i] > run[last] {
			last = i
		}
	}
	placed, named := make([]bool, len(entries)), map[string]bool{}
	for ; last >= 0; last = from[last] {
		placed[last], named[entries[last]] = true, true
	}

	sorted := slices.Sorted(slices.Values(entries))
	var found []string
	for i, entry := range entries {
		if placed[i] {
			continue
		}
		switch at, _ := slices.BinarySearch(sorted, entry); {
		case named[entry]:
			found = append(found, fmt.Sprintf("%q is named twice", entry))
		case at == 0:
			found = append(found, fmt.Sprintf("%q is out of order: it belongs first", entry))
		default:
			found = append(found, fmt.Sprintf("%q is out of order: it belongs after %q", entry, sorted[at-1]))
		}
		named[entry] = true
	}
	return found
}
