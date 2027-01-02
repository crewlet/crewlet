// Package prefixgate holds [github.com/crewlet/crewlet/internal/api/httpjson]'s
// list of the module's package names to the tree. Test-only.
//
// httpjson.Sentence leaves a leading "name: " lowercase where the name is a Go
// package's, which only holds while its list names the packages this module
// has. The list is read from its source rather than exported for a test, and
// compared both ways: a package added without it would be capitalised as
// "Newpkg: ...", and a stale entry would keep a prose word lowercase.
//
// The list is held to byte order and one name a line too: nearly every branch
// that adds a package adds a name, and two names added at one place conflict.
//
// A package of its own, apart from httpjson's tests, so that a new package's
// missing entry is said by `make test-gates`, in a run's first minutes.
package prefixgate
