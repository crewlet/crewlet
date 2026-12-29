package emaildomain

import (
	"bytes"
	"cmp"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// many is a month's emails of a company at its default budgets, 1,200 a day. A plan does not
// change with more rows: the planner does not know how many there are.
const many = 40_000

// EVERY STATEMENT OVER THE EMAILS SEEKS ITS INDEX, AND EVERY INDEX SERVES ONE. A decision
// holds the one place there is to decide in, for every email of the company, and the
// applier holds the node's one writer: a read that walks all emails is a second for each
// of them, and fails nowhere. So over 40,000 emails each statement seeks the index it
// names, none reads the table from its heap, and only a list by size that is about one
// thread, address or agent sorts what it found. The places held are counted from their index
// alone. Each finds what it is asked for, too: an index with a condition that its statement
// does not repeat finds nothing.
//
// Mutation: leave the condition out of at, order picked rows by `at DESC, id`, drop an
// index or `who` from that of the places held, read one state after another however many a
// list names, or read the table in a statement that is not registered here.
func TestEveryStatementOverTheEmailsSeeksItsIndex(t *testing.T) {
	t.Parallel()
	node, db := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	keys, err := NewKeys(planKey(1), planKey(2))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	seedEmails(t, db)

	covered := []string{"email_messages", "email_counts", "email_blocked", "email_evictions"}
	used, statements := map[string]bool{}, []string{}
	for _, s := range emailStatements(t) {
		statements = append(statements, s.sql)
		t.Run(s.name, func(t *testing.T) {
			steps := storetest.Plan(t, db, s.sql, s.args)
			shown := strings.Join(steps, "\n")
			for _, index := range storetest.IndexesIn(steps) {
				used[index] = true
			}
			if line, rewritten := storetest.Decorrelated(steps); rewritten {
				t.Errorf("a subquery is run as a join over all emails at %q:\n%s", line, shown)
			}
			for _, table := range covered {
				if storetest.ScansHeap(steps, table) && !s.whole {
					t.Errorf("it reads %s with no index:\n%s", table, shown)
				}
			}
			if s.index != "" && !storetest.Seeks(steps, s.index) && !storetest.Walks(steps, s.index) {
				t.Errorf("it doesn't use %s:\n%s", s.index, shown)
			}
			if s.seeks && !storetest.Seeks(steps, s.index) {
				t.Errorf("it walks %s from its beginning:\n%s", s.index, shown)
			}
			if s.alone && !strings.Contains(shown, "COVERING INDEX "+s.index) {
				t.Errorf("it reads an email for each entry of %s:\n%s", s.index, shown)
			}
			if storetest.Sorts(steps) != s.sorts {
				t.Errorf("it sorts what it read: %v, want %v:\n%s", !s.sorts, s.sorts, shown)
			}
		})
	}

	// EVERY READER IN THE SOURCE IS ONE OF THEM. A statement that is put together of parts
	// is held by its parts.
	for _, literal := range storetest.StatementLiterals(t, "internal/emaildomain", covered...) {
		if !slices.ContainsFunc(statements, func(s string) bool { return strings.Contains(s, literal.Text) }) {
			t.Errorf("%s reads an email table in a statement that is not planned here:\n%s", literal.File, literal.Text)
		}
	}
	for _, index := range storetest.IndexesOn(t, db, covered) {
		if !used[index] {
			t.Errorf("no statement uses %s, which every apply writes", index)
		}
	}

	// AND THEY FIND WHAT IS THERE. Every email of the seed has a key in every column.
	if err := db.Reader().Read(t.Context(), func(tx *sql.Tx) error { return planFinds(t, tx, keys) }); err != nil {
		t.Fatalf("read the emails: %v", err)
	}
}

// planFinds asks for one email in each way there is.
func planFinds(t *testing.T, tx *sql.Tx, keys *Keys) error {
	v := newView(t.Context(), tx, keys)
	finds := func(what string, read func() (int, error), want int) {
		t.Helper()
		if n, err := read(); err != nil || n != want {
			t.Errorf("%s: %d emails, %v; want %d", what, n, err, want)
		}
	}
	picked := func(p book.Pick) func() (int, error) {
		return func() (int, error) { rows, err := v.Rows(p); return len(rows), err }
	}
	named := func(f email.Filter, most int) func() (int, error) {
		return func() (int, error) { rows, err := v.named(f, most); return len(rows), err }
	}
	for _, c := range book.Columns {
		key, want := fmt.Sprintf("%s-%d", c, 7), 1
		switch c {
		case book.ColumnID:
			key = fmt.Sprintf(planID, 7)
		case book.ColumnThread:
			key = fmt.Sprintf(planThread, 7)
		case book.ColumnAnswers:
			key = fmt.Sprintf(planAnswers, 7)
		case book.ColumnAgent:
			want = 50 // of a tenth of all, and everything else is one email's
		}
		finds("by "+string(c), picked(book.Pick{Column: c, Key: key, Most: 50}), want)
	}
	finds("of an agent, some states", picked(book.Pick{Column: book.ColumnAgent, Key: "agent-7", Since: planTime(many / 2),
		States: []email.State{email.StateHanded}, Whos: []email.Who{email.WhoOutsider}}), 0)
	finds("the largest of all", named(email.Filter{Largest: true}, 500), 500)
	finds("the newest of all", named(email.Filter{}, 500), 500)
	finds("the newest of two states", named(email.Filter{States: []email.State{email.StateAnswered, email.StateHanded}}, 500), 500)
	finds("an agent's largest", named(email.Filter{Agent: "agent-7", Largest: true}, 500), 500)
	finds("what is due", func() (int, error) {
		rows, err := v.Due(book.Span{States: []email.State{email.StateAnswered}, Until: planTime(many), Most: 64})
		return len(rows), err
	}, 64)
	finds("the places held", func() (n int, err error) {
		held, err := v.Held()
		for _, p := range held {
			n += p.Count
		}
		return n, err
	}, many/100)
	// MOST STATES ARE READ BY TIME, so no more emails are read than are shown.
	most := newView(t.Context(), tx, keys)
	finds("the newest of most states", func() (int, error) {
		_, err := most.named(email.Filter{States: email.States[1:]}, 500)
		return len(most.read), err
	}, 500)
	// WHAT A DECISION ASKS TWICE IS READ ONCE: here there is nothing left to read it from.
	v.tx = nil
	finds("a question asked before", picked(book.Pick{Column: book.ColumnAgent, Key: "agent-7", Most: 50}), 50)
	return nil
}

// planStatement is a statement over the emails' tables and what holds of its plan.
type planStatement struct {
	name, sql string
	args      []any
	// index is the one it uses, and seeks says that it begins in the middle of it.
	index string
	seeks bool
	// alone is one that the index has all of, so that it reads none of the emails themselves.
	alone bool
	// sorts is one that orders what it found by something else than its index does.
	sorts bool
	// whole is one that reads a table of a few rows whole.
	whole bool
}

// emailStatements are all of them.
func emailStatements(t *testing.T) []planStatement {
	t.Helper()
	const key = "sqlite_autoindex_"
	rest := make([]any, 18)
	out := []planStatement{
		{name: "what is due", sql: selectRows + dueRows, args: make([]any, 5), index: "email_messages_due_idx", seeks: true},
		// ASKED FOR MOST EMAILS THAT COME, and it goes over every place that is held.
		{name: "the places held", sql: heldRows, index: "email_messages_held_idx", alone: true},
		{name: "a count", sql: countRows, args: make([]any, 2), index: key + "email_counts_1", seeks: true},
		{name: "nobody writes to it", sql: blockedRow, args: make([]any, 1), index: key + "email_blocked_1", seeks: true},
		{name: "one email", sql: selectRows + at(book.ColumnID), args: make([]any, 1), index: key + "email_messages_1", seeks: true},
		{name: "all, the newest first", sql: selectRows + newestOfAll + restOfFilter + newestFirst, args: rest,
			index: "email_messages_at_idx", seeks: true},
		{name: "a state, the newest first", sql: selectRows + newestInState + restOfFilter + newestFirst, args: append(rest, nil),
			index: "email_messages_state_idx", seeks: true},
		{name: "all, the largest first", sql: selectRows + largestOfAll + restOfFilter + largestFirst, args: rest,
			index: "email_messages_size_idx"},
		{name: "the largest file", sql: largestFile, index: "email_messages_size_idx"},
		{name: "the last from outside", sql: wayInRow, index: "email_messages_at_idx", seeks: true},
		// ONE ROW IS ENOUGH for it, so it needs no index.
		{name: "whether there is any", sql: anything, whole: true},
		{name: "whether a copy has a table for it", sql: theTable, args: make([]any, 1), whole: true},
		{name: "a step", sql: moveRow, args: make([]any, len(new(Step).moving())+1), index: key + "email_messages_1", seeks: true},
		{name: "a deletion", sql: dropRow, args: make([]any, 1), index: key + "email_messages_1", seeks: true},
		{name: "what is over", sql: overOfAll, args: make([]any, 2), index: "email_messages_at_idx", seeks: true},
		{name: "what is over in a state", sql: overInState, args: make([]any, 3), index: "email_messages_state_idx", seeks: true},
		{name: "the notices that are over", sql: overNotices, args: make([]any, 2), index: "email_messages_notice_idx", seeks: true},
		// ONCE FOR AN AGENT THAT HAS GONE, a day after it has.
		{name: "the agents that have emails", sql: agentsOfRows, index: "email_messages_agent_idx"},
		{name: "the numbers of agents", sql: countedOf, whole: true},
		{name: "the room taken", sql: spaceTaken, args: make([]any, 2), index: key + "email_counts_1", seeks: true},
		{name: "a node's eviction", sql: evictionRow, args: make([]any, 1), index: key + "email_evictions_1", seeks: true},
		{name: "the evictions", sql: evictionRows, whole: true},
	}
	for _, c := range book.Columns {
		index := key + "email_messages_1"
		if named, ok := indexes[c]; ok {
			index = named.index
		}
		// One id has one row, so an order of them costs nothing.
		sorted := c == book.ColumnID
		out = append(out,
			planStatement{name: "rows by " + string(c), sql: selectRows + at(c) + pickedRows, args: make([]any, 9), index: index,
				seeks: true, sorts: sorted},
			planStatement{name: "a list by " + string(c), sql: selectRows + at(c) + restOfFilter + newestFirst,
				args: append(rest, nil), index: index, seeks: true, sorts: sorted},
			planStatement{name: "the largest by " + string(c), sql: selectRows + at(c) + restOfFilter + largestFirst,
				args: append(rest, nil), index: index, seeks: true, sorts: true})
	}
	among, err := ObjectReferences.ObjectsAmong(2)
	if err != nil {
		t.Fatalf("the collector's question: %v", err)
	}
	page, err := ObjectReferences.ReferencesAfter(100)
	if err != nil {
		t.Fatalf("the audit's page: %v", err)
	}
	return append(out,
		planStatement{name: "the collector's question", sql: among, args: []any{"k1", "k2"}, index: "email_messages_object_idx", seeks: true},
		planStatement{name: "the audit's page", sql: page, args: []any{""}, index: "email_messages_object_idx", seeks: true})
}

func planKey(of byte) string { return secrets.EncodeKey(bytes.Repeat([]byte{of}, 32)) }

// The ids of the seed's i-th email, of its thread and of the one it answers.
const (
	planID      = "00000000-0000-7000-8000-%012d"
	planThread  = "00000000-0000-7000-8001-%012d"
	planAnswers = "00000000-0000-7000-8002-%012d"
)

// planTime is when it came: one a minute.
func planTime(i int) time.Time { return store.DecodeTime(int64(i+1) * time.Minute.Microseconds()) }

// seedEmails writes [many] emails, each found by a key of its own in each column, and each
// agent with a tenth of them.
func seedEmails(t *testing.T, db store.ReplicatedHandle) {
	t.Helper()
	columns := new(Row).columns()
	value := map[string]string{
		"id": `printf('` + planID + `', i)`, "state": `CASE WHEN i % 10 = 0 THEN 'handed' ELSE 'answered' END`,
		"agent_key": `'agent-' || (i % 10)`, "agent": `'agent-' || (i % 10)`, "kind": `'mail'`, "who": `'person'`,
		"at": `(i + 1) * 60000000`, "due_at": `(i + 1) * 60000000`, "answer_by": `CASE WHEN i % 100 = 0 THEN 1 ELSE 0 END`,
		"size": `i % 5000 + 1`, "object": `printf('object-%06d', i)`,
		"thread": `printf('` + planThread + `', i)`, "answers": `printf('` + planAnswers + `', i)`, "ref": `'ref-' || i`,
		"same_key": `'same-' || i`, "word_key": `'word-' || i`, "message_key": `'message-' || i`, "return_key": `'return-' || i`,
		"address_key": `'address-' || i`, "writer_key": `'writer-' || i`, "domain_key": `'domain-' || i`,
	}
	integers := []string{"asked_at", "silent", "tries", "rewrites", "counted_at", "sent_at", "handed_at", "told", "claims",
		"copies", "leaving", "out", "new", "spf", "object_size", "stray"}
	values := make([]string, len(columns))
	for i, c := range columns {
		fallback := `''`
		if slices.Contains(integers, c.name) {
			fallback = `0`
		}
		values[i] = cmp.Or(value[c.name], fallback)
	}
	if err := db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i + 1 < ?)
			INSERT INTO email_messages (`+names(columns, itself)+`) SELECT `+strings.Join(values, ", ")+` FROM n`, many)
		return err
	}); err != nil {
		t.Fatalf("write %d emails: %v", many, err)
	}
}
