// Package wordsgate holds the module to saying a set in a sentence as
// [github.com/crewlet/crewlet/internal/words] does, and the sentences a person
// reads to carrying no em dash. Test-only.
//
// It walks every package of the module with its types and refuses any format
// call whose verb prints a slice, an array or a map, and any such operand of a
// print that takes no format (fmt's Sprint, Print, Fprint and Append families
// and the log package's Print, Fatal and Panic ones, which print every operand
// as %v does; the callee names them, since a function taking only ...any is as
// often a logger's key-value pairs). It refuses a list joined by hand into a
// sentence too: a strings.Join whose separator is a conjunction, one written
// beside one ("a, b" + " or " + "c"), one that joins all but the last member,
// and a closed set joined by commas after "one of", "(want" or "offers",
// whether the strings.Join sits beside the sentence or inside a function of
// the module that returns it. A value whose type says how it prints, through a
// String, Error or Format method, is that type's own business, and a byte
// slice under %s, %q or %x is text. It runs go list for the export data the
// type checker reads, with this test binary's toolchain, -race and -tags,
// because the shape of an operand is a property of its type and not of its
// spelling: `artifacts.Kinds` and `AuthorKinds()` look like any other
// identifier and call.
//
// Not judged: test files and test-support packages (a name ending in "test"),
// an interface operand, %T and %p, a format that is not a constant, operands
// forwarded whole, and a list joined by commas alone, since nothing in its
// shape says a reader takes it for a sentence rather than a column of names.
// A walk that judged under 150 packages or 8,000 calls, or read under 300
// joins, fails, because a walk reading nothing passes.
//
// It also holds every string literal of the trees a person reads the
// sentences of (personFacing in emdash_test.go) to carry no em dash, outside a
// log line, a panic, a struct tag and an em dash standing alone as a table
// cell. The trees grow as the rest of the engine's sentences are rewritten.
// The dashboard's own gate is app/copy.test.ts.
//
// # Names
//
// What people write or press has the word docs/reference/words.md gives it:
// names_test.go hands every setting, flag, command, question and question's
// parameter to internal/words/wordstest, which has the page's words and the
// names that are excepted. A name is read by its type where it is declared, and
// followed through the helpers and the tables that carry it there. A flag
// stands for the function that declares it, so commands that share a set of
// flags share its entry. A parameter stands for each question that takes it.
// Routes, tools and arguments are read by the tests of the packages that build
// them.
package wordsgate
