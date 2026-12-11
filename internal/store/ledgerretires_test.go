package store

import (
	"path/filepath"
	"slices"
	"testing"
)

// THE CONVERSATION LEDGER'S TABLE LEAVES A NODE FILE THAT HELD IT, its entries
// and its indexes with it (node migration 0060). The executor log already tells
// a conversation's next turn how earlier turns ended, so a leftover table would
// be a second history to take as authoritative.
//
// The file is built as a node left before 0060: 0060 recorded as unapplied and
// the table put back with an entry and an index; reopening runs it.
//
// Mutation: empty 0060, or have it delete the table's rows and keep the table,
// and the table or its index is still in the file.
func TestTheConversationLedgerLeavesANodeFileThatHeldIt(t *testing.T) {
	t.Parallel()
	const version = "0060_the_conversation_ledger_retires.sql"
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := OpenNode(t.Context(), path, Options{})
	if err != nil {
		t.Fatalf("OpenNode: %v", err)
	}
	for _, statement := range []string{
		`DELETE FROM schema_migrations WHERE version = '` + version + `'`,
		`CREATE TABLE conversation_sessions (
			id               INTEGER PRIMARY KEY AUTOINCREMENT,
			agent_handle     TEXT    NOT NULL,
			conversation_key TEXT    NOT NULL,
			entry            TEXT    NOT NULL,
			created_at       INTEGER NOT NULL
		)`,
		`CREATE INDEX conversation_sessions_lookup_idx
			ON conversation_sessions (agent_handle, conversation_key, created_at DESC)`,
		`INSERT INTO conversation_sessions (agent_handle, conversation_key, entry, created_at)
			VALUES ('ceo', 'slack:C1', '{}', 1)`,
	} {
		if _, err := db.SQL().ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("put the ledger back: %v\n%s", err, statement)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	again, err := OpenNode(t.Context(), path, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = again.Close() }()
	var left int
	if err := again.SQL().QueryRowContext(t.Context(),
		`SELECT count(*) FROM sqlite_master WHERE name IN
			('conversation_sessions', 'conversation_sessions_lookup_idx')`).Scan(&left); err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	if left != 0 {
		t.Errorf("%d of the ledger's table and its index are still in a node file 0060 ran on", left)
	}
	applied, err := again.AppliedMigrations(t.Context())
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	if !slices.Contains(applied, version) {
		t.Errorf("the reopened file records %v, without %s", applied, version)
	}
}

// THE TABLE OF THE SIGNED WRITES A NODE TOOK LEAVES A NODE FILE THAT HELD IT,
// its rows and its index with it (node migration 0074). A signed write names
// the boot it is for, so no id is read back after a restart, and a leftover
// table would be ids nothing forgets.
//
// The file is built as a node left at 0073: 0074 recorded as unapplied and
// the table put back with its index and a row; reopening runs it.
//
// Mutation: empty 0074, and the table and its index are still in the file.
func TestTheTakenWritesTableLeavesANodeFileThatHeldIt(t *testing.T) {
	t.Parallel()
	const version = "0074_a_signed_writes_id_is_kept_in_memory_alone.sql"
	path := filepath.Join(t.TempDir(), "node.db")
	db, err := OpenNode(t.Context(), path, Options{})
	if err != nil {
		t.Fatalf("OpenNode: %v", err)
	}
	for _, statement := range []string{
		`DELETE FROM schema_migrations WHERE version = '` + version + `'`,
		`CREATE TABLE IF NOT EXISTS signed_request_taken (
			channel TEXT    NOT NULL,
			id      TEXT    NOT NULL,
			until   INTEGER NOT NULL,
			PRIMARY KEY (channel, id)
		)`,
		`CREATE INDEX IF NOT EXISTS signed_request_taken_until ON signed_request_taken (channel, until)`,
		`INSERT OR IGNORE INTO signed_request_taken (channel, id, until) VALUES ('estate', 'id-1', 1)`,
	} {
		if _, err := db.SQL().ExecContext(t.Context(), statement); err != nil {
			t.Fatalf("put the table back: %v\n%s", err, statement)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	again, err := OpenNode(t.Context(), path, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = again.Close() }()
	var left int
	if err := again.SQL().QueryRowContext(t.Context(),
		`SELECT count(*) FROM sqlite_master WHERE name IN
			('signed_request_taken', 'signed_request_taken_until')`).Scan(&left); err != nil {
		t.Fatalf("read the schema: %v", err)
	}
	if left != 0 {
		t.Errorf("%d of the table and its index are still in a node file 0074 ran on", left)
	}
	applied, err := again.AppliedMigrations(t.Context())
	if err != nil {
		t.Fatalf("AppliedMigrations: %v", err)
	}
	if !slices.Contains(applied, version) {
		t.Errorf("the reopened file records %v, without %s", applied, version)
	}
}
