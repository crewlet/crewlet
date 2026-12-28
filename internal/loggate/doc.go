// Package loggate holds the tree to internal/logging's rules. Test-only.
//
// A line at a collected level carries no company's content, and names its
// client and its request one way; no attribute takes the name of a key the
// record writes itself; no logger outside a test is built to discard
// what it is given; and no package-level logger is bound to the default the
// process booted with, before its configuration is read.
package loggate
