package emaildomain

// The table inventories the domain's Tables(), the replay cases and the applier read.

// ReproducibleTables is every table a replay from zero must rebuild byte for byte: the
// emails, what is used up of their limits, the addresses nobody writes to first, the node
// gate's table and the reanchor's audit.
var ReproducibleTables = []string{
	"email_messages", "email_counts", "email_blocked", "email_evictions", "email_log_generations",
}

// MachineryTables are the log's own: the ledger, which travels in a donated snapshot, and
// the deferred records with their scope index, this node's own.
var MachineryTables = []string{"email_ops", "email_log_deferred", "email_log_deferred_scope"}
