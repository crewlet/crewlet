// Package treegate marks a package that is a gate over the source tree: its
// tests judge what this repository's files say, and nothing imports it.
//
//	func TestMain(m *testing.M) { os.Exit(treegate.Run(m)) }
//
// The import is the declaration, as [github.com/crewlet/crewlet/internal/solo]'s
// is, and `internal/solo/partition` reads both: a gate is in `make
// test-gates` and in neither half of the suite. internal/solo's roster test
// finds the gates by what they import and are imported by, and fails for one
// that does not declare itself and for a declaration by anything else.
//
// # Why apart from the suite
//
// WITHOUT THE RACE DETECTOR. A gate parses and types the module, work the
// detector makes five to ten times slower and has nothing to say about: what
// it judges is text. On GitHub's runners, with everything compiled, the seven
// largest took 126 to 144 seconds under it and 23 without (2026-12-24).
//
// BESIDE THE BUILD. A gate that types the module needs every package's export
// data, which a shard of the suite has for its own packages alone: fixedwait
// spent 140 of 208 seconds compiling the rest. CI's `build + vet` has just
// compiled all of it, without the detector, so the gates run there.
//
// A gate that reads files side by side has goroutines of its own, and a race
// among them could make it say "clean" by chance. So main runs the gates under
// the detector too (`make test-gates GATES_RACE=-race`), in a job no check
// waits for.
package treegate

import "testing"

// Run runs the suite. It adds nothing to the run: the import is the point, and
// a call from TestMain is a declaration nobody tidies away.
func Run(m *testing.M) int {
	return m.Run()
}
