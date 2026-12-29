// Package statelogtest is the contract suite every statelog domain must pass.
//
// One suite, every domain: Worklet, the compacted usage domain, anything a
// later build registers. A domain the suite has not certified does not exist
// as far as the framework is concerned, and a divergence between two domains
// becomes a failing test here rather than a production-only surprise on the one
// node that happens to run the other.
//
// The cases are named for the invariant they defend, and the names are the
// documentation: the table that must carry a class, the stream whose settings
// must agree with its replay protocol, the apply that must produce the same
// rows twice, the envelope that must not fail on a version this build cannot
// read, the version a record is stamped at — the lowest that reads what it
// carries, because an older build decides by it, and for a record that
// installs a gate exactly what its own changed apply needs, because an older
// build HALTS at a gate it cannot read rather than retaining it — the key a
// record may hold that no row names, which an older build would apply the record
// without — the record
// no build that read a version number may take for one of its own, because it
// would apply it by rules its writer no longer keeps — the record
// that must name the node that wrote it and the generation it was decided in,
// the evictions a domain that claims identity must be able to list — because
// the trim counts nodes per log, and a log whose evictions nothing reads
// counts an evicted node for ever — the node gate that is the domain's own
// eviction and nothing else, because a write flagged one is excused the fences
// and the reserve every other write is held to — the anchors a trimmed record
// removes below the trim floor and the zero fence a write to one of their
// subjects then has to pass, because a log whose anchors nothing removes grows
// a row for every subject it ever wrote (ADR-0080) — the read index's barrier,
// which must change no row, because a linearizable read is released on it
// before its transaction commits — the broker's instant for a record, which
// must write the same bytes whether the record was applied as it arrived, in
// either of two zones, or held back and applied later, because the broker
// reports it in the node's own zone at nanoseconds and the deferred table keeps
// a microsecond in UTC — and the domain that gates
// seat admission, which must replay strictly, because a compacted domain's gap
// is a coverage number that would otherwise withhold every seat claim on a
// node. Whether a domain's copy is JUDGED is not a declaration and has no case
// here: every domain's is (ADR-0079).
//
// # Bringing up a new domain: if a case fails, suspect the case
//
// Not politeness — the base rate, and the sibling suites in this tree record
// what it cost them. A suite's fixtures, constants, helpers and doctrine are
// written by the same mind as its cases, so they fail together, and the first
// thing a new domain finds is usually an assumption the suite made about the
// only domain that existed when it was written.
//
// Two shapes to be especially suspicious of here:
//
//   - A case that assumes ARBITRATION. A compacted domain publishes no
//     per-subject expectation at all — its idempotency is its own row guard —
//     so a case requiring an anchor, an operation ledger or a version guard is
//     encoding the strict domain's shape as a universal rule.
//   - A case that assumes CONTIGUITY. A compacted stream removes interior
//     sequences by design, so "the applier saw every sequence" is true of one
//     protocol and false of the other, and the framework's own loop already
//     branches on exactly that.
//
// Before concluding a domain is at fault, establish that the framework's own
// contracts require what the case demands — [statelog]'s package doc is where
// they are stated, and a property documented at its definition as a permitted
// difference is a permitted difference rather than a failure.
//
// # A control case, expected to come back clean
//
// [Run] ends with a control: a domain that satisfies every contract, run
// through the same cases. A suite that reports a problem in everything it
// touches is a suite nobody reads, and the control is what says the cases can
// come back clean at all.
//
// # The gates, for the domains that have them
//
// [RunGates] is a second family, called beside [Run] by every domain whose
// applier installs a deletion marker and an eviction window: it holds the
// publisher-side reader, [statelog.Gates], to the one rule that interface
// states, and the domain's node-gate answer to its own purge and eviction. It
// has no control domain of its own, so it bends the candidate's own reader and
// domain each way either could break its rule and requires every bend to be
// reported.
//
// [RunEvictionGates] is that family for a domain whose ONLY apply-nowhere gate
// is the eviction window — no deletion marker on any object — and it holds the
// window half of the same rule on the same terms, plus the node-gate answer to
// every other gate the domain installs. Two entry points rather than one with
// a hook a domain may leave nil, because a hook a domain may omit is one a
// domain that has a marker can forget with nothing failing. This package's own
// tests run it over a control whose one gate is the window, which is what says
// its cases can come back clean.
package statelogtest

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// Candidate is a domain under test, with the two things a suite needs that a
// domain cannot supply on its own: its schema, and a valid record.
type Candidate struct {
	// Domain is the declaration under test.
	Domain statelog.Domain

	// Applier is its state machine.
	Applier statelog.Applier

	// Migrate creates this domain's own tables in a fresh replicated
	// estate. The framework's three are already there.
	Migrate func(ctx context.Context, db store.ReplicatedHandle) error

	// Encode builds a valid record for an object of this domain, stating it
	// needs the fields named. One this build does not read must still encode:
	// it is what a later build publishes and this one must retain. The record
	// carries no versioned field but its kind's own, and nil leaves what it
	// states to the domain's encoder, which [Stamping] reads back.
	Encode func(kind, id, opID string, needs []string) ([]byte, error)

	// Carrying builds a valid record carrying the named field and no versioned
	// field it can do without, what it needs left to the encoder. Required
	// whenever the domain's table is not empty: it proves each field's path is where
	// the encoder writes it, since a path that misses stamps nothing and
	// fails nowhere else.
	Carrying func(field statelog.VersionedField) ([]byte, error)

	// Record is the zero value of the domain's record, envelope and all, and
	// Payload that of the one a record of (kind, op) carries under "mutation":
	// nil where it carries none, an error where the domain has no such record.
	// Together they are every key its records may hold, which [Keys] holds to
	// the domain's table. A nil Payload says the record holds everything itself.
	Record  any
	Payload func(kind, op string) (any, error)

	// Kinds are the subject kinds the suite may publish; the first is used
	// wherever one is needed.
	Kinds []string

	// Rows builds the domain's own read seam over an estate, on the log spec
	// names — the one its production publisher decides through.
	Rows func(db store.ReplicatedReader, spec statelog.StreamSpec) (statelog.Rows, error)

	// Write performs at least one write through the domain's own
	// production write path, not a fixture, over the publisher the suite
	// hands it. The publisher decides from db and the Applier applies each
	// record to db as it is appended, so a multi-step path decides each
	// step from the rows the earlier ones made. It is how [Stamped] reaches
	// the one builder that can forget the framework's stamp.
	Write func(ctx context.Context, pub *statelog.Publisher, db store.ReplicatedReader) error

	// EncodeGate builds the record that evicts nodeID from this domain's log
	// — or, with readmit, takes it back — as the domain's own writer
	// publishes it. Required of a domain that claims identity, whose log the
	// trim counts nodes on; see [Evictions].
	EncodeGate func(nodeID string, readmit bool) ([]byte, error)

	// EncodeTrimmed is the production encoder of the trim's trimmed record
	// (ADR-0080), never a fixture. Required exactly when the log arbitrates
	// a kind and so writes anchors ([statelog.WritesAnchors]); nil
	// otherwise. See [TrimmedAnchorsGoAndAZeroWriteIsFenced].
	EncodeTrimmed func(statelog.Envelope) ([]byte, error)

	// EncodeBarrier is the production barrier encoder the engine hands
	// [statelog.NewReadIndex], for a log that serves linearizable reads;
	// NoBarrier says the log has no read index, so no barrier. Exactly one is stated, as
	// the engine's register states it, so a candidate naming neither is
	// refused rather than passed unasked. See [ABarrierWritesNoRow].
	EncodeBarrier func(statelog.Envelope) ([]byte, error)
	NoBarrier     bool

	// Lost is what becomes of each kind of record where one it builds on is missing, which a decided loss
	// leaves behind: an answer for every record the domain has, by hand, so that a new one asks for its own.
	Lost []Lost

	// History is records of this domain in an order in which its writers may have made them, the later ones
	// about what the earlier ones made. Required of an Applier that is a [statelog.Builder]. See [LostRows].
	History func() ([][]byte, error)
}

// spec is the domain's own stream, which every case runs the candidate on.
func (c Candidate) spec() statelog.StreamSpec {
	return c.Domain.Stream()
}

// Factory builds a fresh candidate for one case.
type Factory func(t *testing.T) Candidate

// Run certifies a domain against every contract the framework relies on.
func Run(t *testing.T, new Factory) {
	t.Helper()
	t.Run("declaration", func(t *testing.T) { runDeclaration(t, new) })
	t.Run("tables", func(t *testing.T) { runTables(t, new) })
	t.Run("envelope", func(t *testing.T) { runEnvelope(t, new) })
	t.Run("apply", func(t *testing.T) { runApply(t, new) })
	t.Run("versions", func(t *testing.T) { runVersions(t, new) })
	t.Run("keys", func(t *testing.T) { runKeys(t, new) })
	t.Run("stamp", func(t *testing.T) { runStamp(t, new) })
	t.Run("numbered builds", func(t *testing.T) { runNumbered(t, new) })
	t.Run("evictions", func(t *testing.T) { runEvictions(t, new) })
	t.Run("node gates", func(t *testing.T) { runNodeGates(t, new) })
	t.Run("trimmed anchors", func(t *testing.T) { runTrimmed(t, new) })
	t.Run("barrier", func(t *testing.T) { runBarrier(t, new) })
	t.Run("broker instant", func(t *testing.T) { runInstant(t, new) })
	t.Run("lost rows", func(t *testing.T) { runLostRows(t, new) })
}

// openEstate brings up a replicated estate with the framework's tables and
// the candidate's own, answering the handle the runtime would hand the
// candidate's applier and readers.
func openEstate(t *testing.T, c Candidate) store.ReplicatedHandle {
	t.Helper()
	_, db := openNodeEstate(t, c)
	return db
}

// openNodeEstate is [openEstate] answering the node's own store too, for a case
// that runs the framework's applier, which keeps a verdict about its log in
// the node's file.
func openNodeEstate(t *testing.T, c Candidate) (*store.DB, store.ReplicatedHandle) {
	t.Helper()
	node, db := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"), store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	if c.Migrate != nil {
		if err := c.Migrate(t.Context(), db); err != nil {
			t.Fatalf("create %s's tables: %v", c.Domain.Name(), err)
		}
	}
	return node, db
}

// tableContents is what determinism and idempotency are asserted over: the
// exact contents of every table the domain declares, in a stable order. Not a
// row count: an applier that reads a clock, a map order or the node's id
// writes the right number of rows with the wrong values, and per-node
// ciphertext is invisible to a count. Rows are rendered as text and sorted,
// so the comparison needs no per-domain key or column knowledge.
func tableContents(t *testing.T, db store.ReplicatedHandle, tables map[string]statelog.TableClass) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		for name := range tables {
			rendered, err := renderTable(t.Context(), tx, name)
			if err != nil {
				return fmt.Errorf("read %s: %w", name, err)
			}
			out[name] = rendered
		}
		return nil
	}); err != nil {
		t.Fatalf("read the domain's rows: %v", err)
	}
	return out
}

// renderTable is one table as a stable string: every column of every row, in
// an order the rows themselves decide.
func renderTable(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	// Sorted by the whole rendered row below, not by a primary key this
	// suite does not know: the engine returns rows in any order.
	rows, err := tx.QueryContext(ctx, `SELECT * FROM `+name)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return "", err
	}
	var rendered []string
	for rows.Next() {
		cells := make([]any, len(cols))
		into := make([]any, len(cols))
		for i := range cells {
			into[i] = &cells[i]
		}
		if err := rows.Scan(into...); err != nil {
			return "", err
		}
		var line strings.Builder
		for i, cell := range cells {
			if i > 0 {
				line.WriteByte(0x1f)
			}
			// []byte and string quote alike, so one value under two
			// column types compares equal (%v renders bytes as
			// numbers), and NULL stays distinct from "".
			switch v := cell.(type) {
			case nil:
				line.WriteString("NULL")
			case []byte:
				line.WriteString(strconv.Quote(string(v)))
			case string:
				line.WriteString(strconv.Quote(v))
			default:
				fmt.Fprintf(&line, "%v", v)
			}
		}
		rendered = append(rendered, line.String())
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	slices.Sort(rendered)
	return strings.Join(rendered, "\n"), nil
}

// runTables certifies that the domain's declared tables accept the framework's
// own statements.
//
// A domain declares three table names and the framework writes their columns,
// and nothing in Go connects the two: a misspelled column serves every read
// and fails only when a record this build cannot decode arrives, stalling
// the log.
func runTables(t *testing.T, new Factory) {
	t.Helper()
	c := new(t)
	db := openEstate(t, c)
	if err := statelog.CheckTables(t.Context(), db, c.Domain, c.spec()); err != nil {
		t.Fatal(err)
	}
}
