// Package devtoolsgate holds the module's Go text to ADR-0165: no Go file but
// the artifact render's DevTools client names a DevTools method. Test-only.
//
// It reads every comment and every string and rune literal of the module's Go
// files, tests and generated files included and testdata aside; each run of
// string literals one expression joins by + read together, from the syntax
// tree, so that a parenthesised operand continues a run and a call's arguments
// never join the one around the call; and every value again with JSON's \u
// escapes decoded, since a name reaches a browser as JSON; and the string
// literals, not the comments, of every package of another module the module's
// builds and tests link (go list -deps -test), since a third-party DevTools
// client names its methods in strings.
//
// It fails on any command or event either pinned Chromium's own protocol
// describes (chromiumtest.Protocol): the names come from each pin, so the test
// spells none, and the floor's arm finds the names the newest has dropped. So
// it is the one gate over the source tree that starts a browser, and `make
// test-gates` fetches the pins for it.
//
// It is a tripwire on Go text, not a proof: a name built at run time — by
// Sprintf, Join, a constant joined to a literal, or a byte or rune slice —
// passes it, and so does every file that is not Go.
package devtoolsgate
