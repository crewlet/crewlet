package executordomain

import "slices"

// THE TABLE INVENTORIES, which three readers derive from without seeing each
// other: the domain's Tables() map (the framework's scrub list, identity claim
// and local sweep), the replay cases, and the applier, their only writer.

// ReproducibleTables is every table a record's payload must rebuild: what a
// replay from zero into an empty database ends up with, byte for byte, on every
// node.
var ReproducibleTables = []string{
	// The sessions; the tombstones that keep an ended or removed turn from
	// being captured again; the removals that keep a record decided before a
	// seat's removal from recreating its turns.
	"executor_sessions", "executor_session_tombs", "executor_seat_removals",

	// The other conversations an ended turn served, each reading its row.
	"executor_session_serves",
	// The ended turns whose row a later end took, as a waiting run is told
	// them, and the conversations that no longer read one they served.
	"executor_ended_turns", "executor_ended_serves",

	// The media objects a turn's row names, which go with its object.
	"executor_session_media",
	// The newest summary a turn's end named, which goes with its row.
	"executor_session_summaries",
	// The sealed box a turn left, which goes with its row's session.
	"executor_box_archives",
	// A conversation's newest plan reset, which goes with its last row.
	"executor_plan_resets",
	// A seat's pending follow-ups, which go when done and with the seat.
	"executor_followups",

	// A seat's harness files, the turn that wrote each entry, what each
	// such turn had read, what each of a set's newest takes left out, when each
	// file it lost went, and each text no run has merged yet.
	"executor_harness_files", "executor_harness_entries", "executor_harness_turns",
	"executor_harness_left_out", "executor_harness_removals", "executor_harness_unmerged",
	"executor_harness_saved", "executor_harness_deletes",

	// The node gate's table and the reanchor's audit row.
	"executor_evictions", "executor_log_generations",
}

// MachineryTables are the log's own: the operation ledger, which TRAVELS in a
// donated snapshot (Divergent), and the deferred records and their scope
// index, this node's own verdict about bytes it could not decode (Local).
var MachineryTables = []string{
	"executor_ops", "executor_log_deferred", "executor_log_deferred_scope",
}

// Reproducible reports whether a table is one a record must rebuild.
func Reproducible(table string) bool { return slices.Contains(ReproducibleTables, table) }
