// Package storegate holds the tree to the store's rules on who may reach a
// database file. Test-only.
//
//   - ONE WRITER of the replicated estate, a state log's applier (ADR-0002),
//     and the short list of who may hold a handle on it at all.
//   - NO STATEMENT ACROSS TWO FILES, and none that attaches a second one
//     (ADR-0004).
//   - ONE DOOR TO THE DRIVER, internal/store's own, tests included.
//   - THE RELEASE TARGETS ARE THE DRIVER'S, in every list that names them
//     (ADR-0007).
//
// Which tables an estate holds comes from the schema itself, applied once a
// binary (storetest.Tables), so a migration's new table is covered the day it
// lands. What a table MEANS, and so which estate it belongs in, stays with the
// schema: internal/store's own tests ask that.
package storegate
