package memsync

import "slices"

// The tables a seat's memory is made of, and how each one travels.
//
// ONE REGISTRY: replication reads the tables rather than hooking each of the
// writers (the episodist, reflect_and_persist, the onboarding claim), every
// one of which would have to remember the hook. A new memory table is
// one entry here; TestEveryAgentKeyedTableTravels fails for one without it.

// watermark is the column every table's incremental export pages over, per
// seat, table and range ([Syncer.PublishOwn], [Syncer.PublishBacklog]), past
// the last row the stream acknowledged.
//
// NEVER REUSED (a rowid is, once its newest row is deleted, and a reuse at or
// below a passed mark is never published) AND UNIQUE ABOVE 0 within a table
// (0, the default, no read returns; the mark moves per row, so a cut between
// two rows of one value skips the second): stamped by trigger from an
// only-increasing counter (node migrations 0041 and 0070). Held by
// TestNoAppendOnlyTableReusesItsWatermark,
// TestRowsWrittenTogetherCarryDistinctWatermarks and
// TestEveryCarriedColumnOfAMutableTableStampsItsUpdate.
const watermark = "change_seq"

// table describes how one memory table is selected, keyed and carried.
type table struct {
	// name is the table.
	name string

	// seatCol names the seat: a handle, or the derived agent id. Both are
	// stable across nodes.
	seatCol string

	// byAgentID says seatCol holds the derived UUIDv5, not the handle. It is a
	// pure function of (org name, handle), so a row written on one node is
	// addressable from another.
	byAgentID bool

	// key is the NATURAL key: the columns identifying the row the same way on
	// every node, which the replication subject is built from and an import
	// conflicts on. Never a synthetic id: an AUTOINCREMENT `id` starts at 1 on
	// every node, so two nodes' unrelated rows would collide.
	key []string

	// columns is everything carried; the synthetic id, where one exists, is
	// deliberately absent (see key).
	columns []string

	// blobs names the byte columns, so a JSON round trip restores them as
	// bytes. Only embeddings are; got wrong, a vector is stored as its base64
	// text and recall silently breaks for that row.
	blobs []string

	// mutable says an update of a row IS its content: an onboarding marker
	// flipping. Node migration 0070 stamps every update of a carried column,
	// so the watermark carries it as it carries an insert, and an import
	// replaces a stored row ([table.onConflict]). An append-only row's
	// in-place change (a retrieval counter) is bookkeeping no stamp follows,
	// but for its vector ([table.fillsVector]).
	mutable bool

	// fillsVector says the holder FILLS this append-only table's vector (its
	// `embedding` and `embedding_model`) after the insert, for rows written
	// without one or under a model the company has since left; the vector is
	// of content stored on the row, so the holder can make it again.
	//
	// Both halves of carrying that in-place change are deliberate: setting
	// the vector stamps a fresh change sequence, so the watermark carries it
	// like an insert (learning.Diary.FillEmbeddings); and a carry over a row
	// already here takes the carried vector when the stored one is of no
	// model or another ([table.onConflict]), since with DO NOTHING a peer
	// holding the vectorless row would keep it and hand it on as holder.
	fillsVector bool
}

// retiredTables are the memory tables this build no longer carries, which a
// seat's changelog may still hold rows of: nothing republishes or replaces
// them, so a hydration that finds the seat's rows of one purges them, once,
// for every node ([Syncer.settleNotCarried]). A table a NEWER build carries is
// not here: no hydration of this build reads it, and its rows stay, since that
// build still reads them.
var retiredTables = []string{
	// Moved to the executor log, where a conversation's sessions are kept
	// beside the turns that ran them (ADR-0073).
	"conversation_sessions",
	// Written only by learning passes this build no longer runs: a seat's
	// own person-scoped notes replace the profiles, and a seat reads tool
	// skills from the knowledge base.
	"counterparty_profiles",
	"synthesized_skills",
	"synthesized_skill_versions",
}

// tables is every table a seat's memory lives in, in the order a hydration
// replays them ([Syncer.Hydrate]) and each range of a publish carries them.
var tables = []table{
	{
		name:      "agent_diary",
		seatCol:   "agent_id",
		byAgentID: true,
		key:       []string{"id"},
		columns: []string{
			"id", "agent_id", "kind", "content", "ttl_until", "source",
			"turn_id", "metadata", "retrieval_count", "last_retrieved_at",
			"embedding", "embedding_model", "created_at", "provenance", "engine_build",
			"told_stream", "told_through", "told_keyed_to", "person_handle",
			"person_external_id", "person_platform", "person_name",
		},
		blobs:       []string{"embedding"},
		fillsVector: true,
	},
	{
		name:    "episodes",
		seatCol: "agent_handle",
		key:     []string{"id"},
		columns: []string{
			"id", "agent_handle", "agent_role", "work_item", "turn_id",
			"started_at", "ended_at", "plan_summary", "task_summary", "ask",
			"tool_sequence", "review_outcome", "duration_ms",
			"embedding", "embedding_model", "work_key", "conversation_key",
			"ask_provenance",
		},
		blobs:       []string{"embedding"},
		fillsVector: true,
	},
	{
		name:      "agent_onboarding_markers",
		seatCol:   "agent_id",
		byAgentID: true,
		key:       []string{"agent_id"},
		columns: []string{
			"agent_id", "chain_hash", "agent_handle", "role", "summary",
			"created_at", "updated_at", "in_progress_until",
		},
		mutable: true,
	},
}

// isBlob reports whether a column carries bytes.
func (t table) isBlob(column string) bool {
	return slices.Contains(t.blobs, column)
}

// isKey reports whether a column is part of the natural key.
func (t table) isKey(column string) bool {
	return slices.Contains(t.key, column)
}
