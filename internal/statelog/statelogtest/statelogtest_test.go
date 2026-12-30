package statelogtest_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
	"github.com/crewlet/crewlet/internal/store"
)

// THE CONTROL, expected to come back clean: it says the cases can pass at all
// (package doc, "A control case, expected to come back clean").
func TestTheControlDomainPasses(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return control()
	})
}

// A COMPACTED CONTROL: the two protocols are the two shapes the suite must
// certify, and a case assuming arbitration, an operation ledger or contiguity
// passes one and fails the other for the wrong reason.
func TestTheCompactedControlPasses(t *testing.T) {
	t.Parallel()
	statelogtest.Run(t, func(t *testing.T) statelogtest.Candidate {
		return compacted()
	})
}

// compacted is the control under the compacted protocol: no arbitration, so no
// anchor and no trimmed record — and, like the engine's usage log, no read
// index, so no barrier.
func compacted() statelogtest.Candidate {
	c := control()
	c.Domain = compactedControl{}
	c.Rows = rowsOver(c.Domain)
	c.EncodeTrimmed = nil
	c.EncodeBarrier, c.NoBarrier = nil, true
	return c
}

// rowsOver is the framework's own read seam over one control domain, which is
// what a real domain's constructor returns too.
func rowsOver(d statelog.Domain) func(store.ReplicatedReader, statelog.StreamSpec) (statelog.Rows, error) {
	return func(db store.ReplicatedReader, spec statelog.StreamSpec) (statelog.Rows, error) {
		return statelog.NewRows(db, d, spec, nil)
	}
}

// controlWrite is the control domain's write path: one widget, through the
// publisher, stamped with what stampOf makes of the stamp it is handed — the
// identity for a domain that does its job, anything else for one that lies.
func controlWrite(stampOf func(statelog.Stamp) statelog.Stamp) func(context.Context,
	*statelog.Publisher, store.ReplicatedReader) error {

	return func(ctx context.Context, pub *statelog.Publisher, _ store.ReplicatedReader) error {
		const opID = "control-write"
		subject := statelog.Subject{Kind: "widget", ID: "w-1"}
		scope := statelog.ScopeSet{Paths: []string{"widget/w-1"}}
		_, err := pub.Publish(ctx, statelog.Request{
			Subject: subject, Scope: scope, OpID: opID,
			Pattern: statelog.PatternArbitrated,
			Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
				stamp = stampOf(stamp)
				payload, err := json.Marshal(statelog.Envelope{
					Kind: "widget", Subject: subject, OpID: opID,
					Gen: stamp.Gen, Writer: stamp.Writer, Scope: scope,
				})
				return statelog.Decision{Payload: payload}, err
			},
		})
		return err
	}
}

func control() statelogtest.Candidate {
	return statelogtest.Candidate{
		Domain:        controlDomain{},
		Applier:       controlApplier{},
		Record:        controlRecord{},
		Kinds:         []string{"widget"},
		Lost:          statelogtest.NothingLost("widget"),
		Rows:          rowsOver(controlDomain{}),
		Write:         controlWrite(func(s statelog.Stamp) statelog.Stamp { return s }),
		EncodeGate:    encodeControlGate,
		EncodeTrimmed: encodeControlTrimmed,
		EncodeBarrier: encodeControlBarrier,
		Migrate: func(ctx context.Context, db store.ReplicatedHandle) error {
			return db.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, controlDDL)
				return err
			})
		},
		Encode: func(kind, id, opID string, needs []string) ([]byte, error) {
			return encodeControl(controlRecord{Envelope: controlEnvelope(kind, id, opID, needs)},
				stampByContent)
		},
		Carrying: func(field statelog.VersionedField) ([]byte, error) {
			if field.Name != "widget.Colour" {
				return nil, fmt.Errorf("the control has no field %s", field.Name)
			}
			return encodeControl(controlRecord{
				Envelope: controlEnvelope("widget", "carrying", "suite-carrying", nil),
				Colour:   "violet",
			}, stampByContent)
		},
	}
}

// controlFields is the control's versioned-field table: ONE field, so the
// stamping cases ([statelogtest.Stamping]) have
// something to hold it to.
var controlFields = statelog.RecordFields{
	{Name: "widget.Colour", Path: []string{"colour"}},
}

// controlRecord is the control's wire shape: the framework's envelope plus
// the one field a later build added.
type controlRecord struct {
	statelog.Envelope
	Colour string `json:"colour,omitempty"`
}

func controlEnvelope(kind, id, opID string, needs []string) statelog.Envelope {
	return statelog.Envelope{
		Needs:   needs,
		Kind:    kind,
		Subject: statelog.Subject{Kind: kind, ID: id},
		OpID:    opID,
		Gen:     1,
		Scope:   statelog.ScopeSet{Paths: []string{kind + "/" + id}},
		Writer:  "control",
	}
}

// stamper decides what a record states it needs — the one thing the
// meta-tests below vary.
type stamper func(rec controlRecord) ([]string, error)

// stampBy is the rule every domain follows, under one field table: what the
// record carries, beside what it already states.
func stampBy(fields statelog.RecordFields) stamper {
	return func(rec controlRecord) ([]string, error) {
		body, err := json.Marshal(rec)
		if err != nil {
			return nil, err
		}
		return fields.Stamp(rec.Op, body, rec.Needs, false)
	}
}

// stampByContent is [stampBy] the control's own table.
var stampByContent = stampBy(controlFields)

func encodeControl(rec controlRecord, stamp stamper) ([]byte, error) {
	needs, err := stamp(rec)
	if err != nil {
		return nil, err
	}
	rec.Needs = needs
	return json.Marshal(rec)
}

const controlDDL = `
CREATE TABLE control_widgets (
    id      TEXT    NOT NULL PRIMARY KEY,
    version INTEGER NOT NULL
);
CREATE TABLE control_ops (
    op_id      TEXT    NOT NULL PRIMARY KEY,
    subject    TEXT    NOT NULL,
    position   INTEGER NOT NULL,
    applied_at INTEGER NOT NULL,
    stored_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX control_ops_swept_idx ON control_ops (applied_at);
CREATE TABLE control_log_deferred (
    position     INTEGER NOT NULL PRIMARY KEY,
    subject      TEXT    NOT NULL,
    subject_kind TEXT    NOT NULL,
    subject_id   TEXT    NOT NULL,
    payload      BLOB    NOT NULL,
    stored_at    INTEGER NOT NULL
);
CREATE INDEX control_log_deferred_subject_idx
    ON control_log_deferred (subject_id, subject_kind);
CREATE TABLE control_deferred_scope (
    position INTEGER NOT NULL,
    path     TEXT    NOT NULL,
    PRIMARY KEY (position, path)
);
CREATE INDEX control_deferred_scope_path_idx ON control_deferred_scope (path);
CREATE TABLE control_evictions (
    node_id             TEXT    NOT NULL PRIMARY KEY,
    at                  INTEGER NOT NULL,
    by                  TEXT    NOT NULL DEFAULT '',
    from_position       INTEGER NOT NULL,
    readmitted_position INTEGER
);
`

// controlGateKind is the control domain's eviction record, and controlGate its
// shape: the envelope every build reads, plus the node and the direction.
const controlGateKind = "eviction"

type controlGate struct {
	statelog.Envelope
	Node    string
	Readmit bool
	By      string               `json:"by"`
	Stands  *statelog.PeerStands `json:"stands,omitempty"`
}

// encodeControlGate is the control domain's own eviction record.
func encodeControlGate(node string, readmit bool) ([]byte, error) {
	op := "gate-evict-" + node
	if readmit {
		op = "gate-readmit-" + node
	}
	return json.Marshal(controlGate{
		Envelope: statelog.Envelope{
			Kind:    controlGateKind,
			Subject: statelog.Subject{Kind: controlGateKind, ID: node},
			OpID:    op, Gen: 1, Writer: "control",
			Scope: statelog.ScopeSet{Paths: []string{controlGateKind}},
		},
		Node: node, Readmit: readmit, By: "control",
	})
}

// encodeControlTrimmed is the control's encoder of the trim's trimmed record:
// its wire shape is the framework's envelope, so the record is the envelope.
func encodeControlTrimmed(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.TrimmedKind {
		return nil, fmt.Errorf("control: a %q envelope is not a trimmed record", env.Kind)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("control: a trimmed record carries no op id")
	}
	return json.Marshal(env)
}

// encodeControlBarrier is the control's encoder of its read index's barrier:
// the framework's envelope, as the trimmed record is.
func encodeControlBarrier(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.BarrierKind {
		return nil, fmt.Errorf("control: a %q envelope is not a barrier", env.Kind)
	}
	return json.Marshal(env)
}

type controlBase struct{}

func (controlBase) Name() string { return "control" }

// controlStream is the control's own stream, not a production domain's topics
// constant: a fake taking one would certify the framework under a name a real
// domain owns.
const (
	controlStream = "CREWLET_CONTROL_LOG"
	controlPrefix = "crewlet.control.log"
)

func (controlBase) Stream() statelog.StreamSpec {
	return statelog.StreamSpec{
		Name:            controlStream,
		Subjects:        []string{controlPrefix + ".>"},
		SubjectPrefix:   controlPrefix,
		ArbitratedKinds: []string{"widget"},
		MaxBytes:        16 << 20,
		MaxRecordBytes:  64 << 10,
		Duplicates:      2 * time.Minute,
		Replay:          statelog.ReplayStrict,
	}
}

func (controlBase) RecordFields() statelog.RecordFields { return controlFields.Clone() }

func (controlBase) Envelope(payload []byte) (statelog.Envelope, error) {
	var env statelog.Envelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return statelog.Envelope{}, err
	}
	return env, nil
}

func (controlBase) InstallsGate(statelog.Envelope) bool { return false }
func (controlBase) NodeGate(statelog.Envelope) bool     { return false }

func (controlBase) Tables() map[string]statelog.TableClass {
	return map[string]statelog.TableClass{
		"control_widgets":        statelog.Replicated,
		"control_ops":            statelog.Divergent,
		"control_log_deferred":   statelog.Local,
		"control_deferred_scope": statelog.Local,
	}
}

func (controlBase) DeferredTable() string    { return "control_log_deferred" }
func (controlBase) ScopeIndex() string       { return "control_deferred_scope" }
func (controlBase) OpsTable() string         { return "control_ops" }
func (controlBase) GatesSeatAdmission() bool { return true }
func (controlBase) ClaimsIdentity() bool     { return true }
func (controlBase) FeedGroup() string        { return "" }

// controlDomain is the identity-claiming control: the base, plus the eviction
// record and table every domain the trim counts nodes on has to have.
type controlDomain struct{ controlBase }

func (controlDomain) InstallsGate(env statelog.Envelope) bool {
	return env.Kind == controlGateKind
}

func (controlDomain) NodeGate(env statelog.Envelope) bool {
	return env.Kind == controlGateKind
}

func (controlDomain) Tables() map[string]statelog.TableClass {
	tables := controlBase{}.Tables()
	tables["control_evictions"] = statelog.Replicated
	return tables
}

// EvictionSubject and Evicts read the control's node gates off its
// log, as every identity-claiming domain must be able to.
func (controlDomain) EvictionSubject(node string) statelog.Subject {
	return statelog.Subject{Kind: controlGateKind, ID: node}
}

func (controlDomain) Evicts(payload []byte) (statelog.NodeGate, error) {
	var gate controlGate
	if err := json.Unmarshal(payload, &gate); err != nil {
		return statelog.NodeGate{}, err
	}
	return statelog.NodeGate{By: "control", Evicts: !gate.Readmit, Stands: gate.Stands}, nil
}

// Generations and SetEvictions are the half a reanchor asks for.
func (controlDomain) Generations() statelog.GenerationEncoder { return controlGeneration{} }

func (controlDomain) SetEvictions(ctx context.Context, tx *sql.Tx, _ string, evicted []statelog.EvictionRow) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM control_evictions`)
	for _, e := range evicted {
		if err == nil {
			_, err = tx.ExecContext(ctx, `
				INSERT INTO control_evictions (node_id, at, by, from_position, readmitted_position)
				VALUES (?, ?, ?, ?, ?)`, e.NodeID, store.EncodeTime(e.At), e.By, int64(e.From),
				sql.NullInt64{Int64: int64(e.Readmitted), Valid: e.Back})
		}
	}
	return err
}

// controlGeneration is the control's generation record: the envelope and what was decided.
type controlGeneration struct {
	statelog.Envelope
	Decided statelog.Decided
}

const controlGenerationKind = "generation"

func (controlGeneration) GenerationSubject(gen uint32) (statelog.Subject, bool) {
	return statelog.Subject{Kind: controlGenerationKind, ID: strconv.FormatUint(uint64(gen), 10)}, true
}

func (g controlGeneration) GenerationRecord(f statelog.GenerationFacts) (statelog.GenerationRecord, bool, error) {
	subject, _ := g.GenerationSubject(f.Generation)
	body, err := json.Marshal(controlGeneration{Decided: statelog.Decided{Gates: f.Gates},
		Envelope: statelog.Envelope{Kind: subject.Kind, Subject: subject, OpID: f.OpID(), Gen: f.Generation,
			Writer: f.Writer}})
	return statelog.GenerationRecord{Subject: subject, OpID: f.OpID(), Payload: body}, true, err
}

func (controlGeneration) GenerationDecided(payload []byte) (statelog.Decided, error) {
	var g controlGeneration
	err := json.Unmarshal(payload, &g)
	return g.Decided, err
}

// Evictions answers from this log's own rows, as a real domain does.
func (controlDomain) Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	var out []statelog.EvictionRow
	err := db.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT node_id, at, by, from_position, readmitted_position
			FROM control_evictions ORDER BY node_id`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				e          statelog.EvictionRow
				at, from   int64
				readmitted sql.NullInt64
			)
			if err := rows.Scan(&e.NodeID, &at, &e.By, &from, &readmitted); err != nil {
				return err
			}
			e.At, e.From = store.DecodeTime(at), uint64(from)
			e.Readmitted = uint64(readmitted.Int64)
			e.Back = readmitted.Valid && readmitted.Int64 > from
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// compactedControl is the same domain under the other replay protocol: no
// arbitration, no operation ledger, and a gap that is a coverage number rather
// than a fault.
type compactedControl struct{ controlBase }

func (c compactedControl) Stream() statelog.StreamSpec {
	s := c.controlBase.Stream()
	s.Replay = statelog.ReplayCompacted
	s.MaxPerSubject = 1
	s.MaxAge = time.Hour
	s.ArbitratedKinds = nil
	return s
}

func (compactedControl) OpsTable() string         { return "" }
func (compactedControl) GatesSeatAdmission() bool { return false }
func (compactedControl) ClaimsIdentity() bool     { return false }

func (compactedControl) Tables() map[string]statelog.TableClass {
	return map[string]statelog.TableClass{
		"control_widgets":        statelog.Divergent,
		"control_log_deferred":   statelog.Local,
		"control_deferred_scope": statelog.Local,
	}
}

// controlApplier writes one row per record, guarded by the version so a
// redelivery is a no-op.
type controlApplier struct{}

func (controlApplier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, _ statelog.ApplyOptions) (int, error) {
	switch rec.Kind {
	case controlGateKind:
		return applyControlGate(ctx, tx, rec, false)
	case controlGenerationKind:
		decided, err := controlGeneration{}.GenerationDecided(rec.Payload)
		if err != nil || decided.Gates.Since > 0 {
			return 0, err
		}
		for _, e := range decided.Gates.Evicted {
			if _, err = tx.ExecContext(ctx, `
				INSERT INTO control_evictions (node_id, at, by, from_position) VALUES (?, ?, ?, ?)
				ON CONFLICT (node_id) DO NOTHING`, e.Node, store.EncodeTime(e.At), e.By,
				rec.Position.Packed()); err != nil {
				return 0, err
			}
		}
		return len(decided.Gates.Evicted), nil
	case statelog.TrimmedKind:
		// THE FRAMEWORK REMOVES THE ANCHORS; the control writes nothing.
		return 0, nil
	case statelog.BarrierKind:
		// A BARRIER WRITES NO ROW: its reads are served before it commits.
		return 0, nil
	}
	return applyWidget(ctx, tx, rec)
}

// applyWidget is the control's one row per record.
func applyWidget(ctx context.Context, tx *sql.Tx, rec statelog.Record) (int, error) {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO control_widgets (id, version) VALUES (?, ?)
		ON CONFLICT (id) DO UPDATE SET version = excluded.version
		WHERE excluded.version > control_widgets.version`,
		rec.Subject.ID, rec.Position.Packed())
	if err != nil {
		return 0, fmt.Errorf("control: apply %s: %w", rec.Subject, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// carryingLiar is the control's applier that bends the evictions a generation record left.
type carryingLiar struct {
	controlApplier
	bend func(ctx context.Context, tx *sql.Tx, node string) error
}

func (l carryingLiar) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, opts statelog.ApplyOptions) (int, error) {
	n, err := l.controlApplier.Apply(ctx, tx, rec, opts)
	if err != nil || rec.Kind != controlGenerationKind {
		return n, err
	}
	decided, err := controlGeneration{}.GenerationDecided(rec.Payload)
	for _, e := range decided.Gates.Evicted {
		if err == nil {
			err = l.bend(ctx, tx, e.Node)
		}
	}
	return n, err
}

// Gated drops a record whose writer is evicted at its position: it applies nowhere.
func (controlApplier) Gated(ctx context.Context, tx *sql.Tx, rec statelog.Record) (statelog.Reason, bool, error) {
	held, err := windowHolds(ctx, tx, rec.Writer, rec.Position)
	if err != nil || !held {
		return "", false, err
	}
	return statelog.ReasonEvicted, true, nil
}

func (controlApplier) Committed(context.Context) {}

// applyControlGate records an eviction or its readmission, as an inverse
// commit — or, when deleting, the way a domain that got it wrong would.
func applyControlGate(ctx context.Context, tx *sql.Tx, rec statelog.Record,
	deleting bool) (int, error) {

	var gate controlGate
	if err := json.Unmarshal(rec.Payload, &gate); err != nil {
		return 0, fmt.Errorf("control: decode the gate at %s: %w", rec.Position, err)
	}
	at := rec.Position.Packed()
	var res sql.Result
	var err error
	switch {
	case gate.Readmit && deleting:
		res, err = tx.ExecContext(ctx,
			`DELETE FROM control_evictions WHERE node_id = ?`, gate.Node)
	case gate.Readmit:
		res, err = tx.ExecContext(ctx, `
			INSERT INTO control_evictions (node_id, at, from_position, readmitted_position)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (node_id) DO UPDATE SET readmitted_position = excluded.readmitted_position
			WHERE from_position < excluded.readmitted_position`,
			gate.Node, store.EncodeTime(rec.StoredAt), at-1, at)
	default:
		res, err = tx.ExecContext(ctx, `
			INSERT INTO control_evictions
				(node_id, at, by, from_position, readmitted_position)
			VALUES (?, ?, ?, ?, NULL)
			ON CONFLICT (node_id) DO UPDATE SET
				at = excluded.at, by = excluded.by,
				from_position = excluded.from_position, readmitted_position = NULL
			WHERE excluded.from_position > control_evictions.from_position`,
			gate.Node, store.EncodeTime(rec.StoredAt), "control", at)
	}
	if err != nil {
		return 0, fmt.Errorf("control: apply the gate at %s: %w", rec.Position, err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// A DOMAIN THAT LIES ABOUT ITSELF IS CAUGHT, which says the cases can fail as
// well as pass. Each arm is a defect that ships silently: an unclassed table is
// a snapshot carrying what it should scrub, a mismatched protocol a loop that
// stalls or a hole it steps over, an arbitrated kind with no ledger a write
// that cannot answer for itself.
func TestTheSuiteCatchesADomainThatMisdeclaresItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		domain statelog.Domain
		names  string
	}{
		"a stream whose protocol its own settings refuse": {
			domain: brokenStream{controlDomain{}}, names: "per subject",
		},
		"an arbitrated kind with no operation ledger": {
			domain: ledgerless{controlDomain{}}, names: "operation ledger",
		},
		"an identity claim over no replicated table": {
			domain: nothingReplicated{controlDomain{}}, names: "empty set",
		},
		"an operation ledger scrubbed out of every snapshot": {
			domain: scrubbedLedger{controlDomain{}}, names: "must be divergent",
		},
		"a compacted domain that gates seat admission": {
			domain: gatingCompacted{compactedControl{}},
			names:  "gates seat admission and replays compacted",
		},
		"a domain with no operation ledger that gates seat admission": {
			domain: ledgerlessGate{controlDomain{}},
			names:  "keeps no operation ledger and gates seat admission",
		},
		"a versioned-field table its callers can write to": {
			domain: tabledItself{controlDomain{}}, names: "hands out its own versioned-field table",
		},
		"a versioned-field table whose paths its callers can write to": {
			domain: tabledPaths{controlDomain{}}, names: "hands out its own versioned-field table",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := control()
			c.Domain = tc.domain
			errs := statelogtest.Declaration(c)
			if len(errs) == 0 {
				t.Fatalf("the suite passed a domain that declares %s", name)
			}
			var found bool
			for _, err := range errs {
				if strings.Contains(err.Error(), tc.names) {
					found = true
				}
			}
			if !found {
				t.Errorf("the suite objected, but to something else: %v", errs)
			}
		})
	}

	// AND A CANDIDATE THAT PUBLISHES NOTHING, which the suite cannot certify:
	// with no Kinds the apply-path cases (the envelope contract, the op-id
	// round trip, the gated reprocess) exercise nothing. Those cases fail
	// rather than skip, and this pins it: every other candidate here declares
	// a kind, so a guard reverted to a skip would leave every case green.
	t.Run("a candidate that declares no kinds", func(t *testing.T) {
		t.Parallel()
		c := control()
		c.Kinds = nil
		errs := statelogtest.Declaration(c)
		if len(errs) == 0 {
			t.Fatal("the suite passed a candidate that publishes no kind, so its " +
				"arbitrated kind is an anchor nothing ever writes")
		}
		var found bool
		for _, err := range errs {
			if strings.Contains(err.Error(), "publishes no record of that kind") {
				found = true
			}
		}
		if !found {
			t.Errorf("the suite objected, but to something else: %v", errs)
		}
	})

	// AND A WRITE PATH THAT DROPS THE STAMP IT IS HANDED: ignored outright,
	// some other node's writer, or a generation not the snapshot's. Its
	// verdict comes back from a write, so it needs a store.
	for name, lie := range map[string]func(statelog.Stamp) statelog.Stamp{
		"a write path that stamps nothing": func(statelog.Stamp) statelog.Stamp {
			return statelog.Stamp{}
		},
		"a write path that names another node": func(s statelog.Stamp) statelog.Stamp {
			s.Writer = "somebody-else"
			return s
		},
		"a write path that stamps another generation": func(s statelog.Stamp) statelog.Stamp {
			s.Gen = 1
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := statelogtest.Stamped(t, func(*testing.T) statelogtest.Candidate {
				c := control()
				c.Write = controlWrite(lie)
				return c
			})
			if err == nil {
				t.Fatalf("the suite passed %s — every applier's eviction gate "+
					"reads that stamp", name)
			}
		})
	}
	// AND ONE THAT SUPPLIES NO WRITE PATH AT ALL, which certifies nothing.
	t.Run("a candidate with no write path", func(t *testing.T) {
		t.Parallel()
		err := statelogtest.Stamped(t, func(*testing.T) statelogtest.Candidate {
			c := control()
			c.Write = nil
			return c
		})
		if err == nil {
			t.Fatal("the suite passed a candidate whose write path it never ran")
		}
	})

	// AND A DOMAIN THAT CANNOT SAY WHO IS EVICTED ON ITS OWN LOG: the trim
	// reads that answer, so a wrong one counts an evicted node on the log for
	// ever. Every verdict comes back from applied records.
	for name, mutate := range map[string]func(*statelogtest.Candidate){
		"an identity-claiming domain that lists no evictions": func(c *statelogtest.Candidate) {
			c.Domain = unlisted{}
		},
		"a domain whose list reads some other log's rows": func(c *statelogtest.Candidate) {
			c.Domain = blindLister{}
		},
		"an applier that deletes a readmitted node's row": func(c *statelogtest.Candidate) {
			c.Applier = deletingApplier{}
		},
		"a domain that claims no identity and lists evictions": func(c *statelogtest.Candidate) {
			c.Domain = listingCompacted{}
		},
		"an identity-claiming candidate with no eviction record": func(c *statelogtest.Candidate) {
			c.EncodeGate = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := statelogtest.Evictions(t, func(*testing.T) statelogtest.Candidate {
				c := control()
				mutate(&c)
				return c
			})
			if err == nil {
				t.Fatalf("the suite passed %s — the trim reads exactly this to stop "+
					"counting an evicted node", name)
			}
		})
	}

	// AND AN APPLIER THAT READS A GENERATION RECORD'S EVICTIONS OTHERWISE than the log's
	// readers do: it would drop what they accept, or count a node they don't.
	for name, bend := range map[string]func(ctx context.Context, tx *sql.Tx, node string) error{
		"drops what a generation record carries": func(ctx context.Context, tx *sql.Tx, node string) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM control_evictions WHERE node_id = ? AND by = 'ops-1'`, node)
			return err
		},
		"carries an eviction over a readmission on the log": func(ctx context.Context, tx *sql.Tx, node string) error {
			_, err := tx.ExecContext(ctx, `
				UPDATE control_evictions SET readmitted_position = NULL WHERE node_id = ?`, node)
			return err
		},
	} {
		t.Run("an applier that "+name, func(t *testing.T) {
			t.Parallel()
			if err := statelogtest.CarriedEvictions(t, func(*testing.T) statelogtest.Candidate {
				c := control()
				c.Applier = carryingLiar{bend: bend}
				return c
			}); err == nil {
				t.Fatalf("the suite passed an applier that %s", name)
			}
		})
	}

	// AND AN APPLIER THAT IS NOT IDEMPOTENT AT A POSITION, judged by the
	// apply case because it needs a store.
	t.Run("an applier that is not idempotent at a position", func(t *testing.T) {
		t.Parallel()
		err := statelogtest.Idempotency(t, func(*testing.T) statelogtest.Candidate {
			c := control()
			c.Applier = countingApplier{}
			return c
		})
		if err == nil {
			t.Fatal("the suite passed an applier that counts its deliveries into a row")
		}
	})
}

// A RECORD A NUMBERED BUILD WOULD READ IS REFUSED, whichever encoder writes it:
// each arm puts a version back on one encoder's record alone, so a case that
// stopped asking one of them goes red here.
func TestTheSuiteRefusesARecordANumberedBuildWouldRead(t *testing.T) {
	t.Parallel()
	numbered := func(body []byte, err error) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		var object map[string]json.RawMessage
		if err := json.Unmarshal(body, &object); err != nil {
			return nil, err
		}
		object["v"] = json.RawMessage("1")
		return json.Marshal(object)
	}
	if err := statelogtest.StopsANumberedBuild(control()); err != nil {
		t.Fatalf("the suite refused records that carry no version: %v", err)
	}
	for name, mutate := range map[string]func(*statelogtest.Candidate){
		"an ordinary record": func(c *statelogtest.Candidate) {
			encode := c.Encode
			c.Encode = func(kind, id, opID string, needs []string) ([]byte, error) {
				return numbered(encode(kind, id, opID, needs))
			}
		},
		"a record carrying a versioned field": func(c *statelogtest.Candidate) {
			carrying := c.Carrying
			c.Carrying = func(field statelog.VersionedField) ([]byte, error) {
				return numbered(carrying(field))
			}
		},
		"an eviction": func(c *statelogtest.Candidate) {
			c.EncodeGate = func(node string, readmit bool) ([]byte, error) {
				body, err := encodeControlGate(node, readmit)
				if readmit {
					return body, err
				}
				return numbered(body, err)
			}
		},
		"a readmission": func(c *statelogtest.Candidate) {
			c.EncodeGate = func(node string, readmit bool) ([]byte, error) {
				body, err := encodeControlGate(node, readmit)
				if !readmit {
					return body, err
				}
				return numbered(body, err)
			}
		},
		"a trimmed record": func(c *statelogtest.Candidate) {
			c.EncodeTrimmed = func(env statelog.Envelope) ([]byte, error) {
				return numbered(encodeControlTrimmed(env))
			}
		},
		"a barrier": func(c *statelogtest.Candidate) {
			c.EncodeBarrier = func(env statelog.Envelope) ([]byte, error) {
				return numbered(encodeControlBarrier(env))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := control()
			mutate(&c)
			if err := statelogtest.StopsANumberedBuild(c); err == nil {
				t.Fatalf("the suite passed %s that a build reading a version number "+
					"would apply", name)
			}
		})
	}
}

// A KIND A ROW INTRODUCES IS NAMED ON EVERY RECORD OF IT, held both ways: an
// ordinary record of the kind carries only the kind's own row, so it names that
// (demanding it name nothing would demand that builds with no applier for the
// kind apply it), and one that names nothing is the fault the row exists to
// prevent.
func TestTheSuiteHoldsAKindARowIntroducedToThatRowsName(t *testing.T) {
	t.Parallel()
	fields := append(statelog.RecordFields{}, controlFields...)
	fields = append(fields, statelog.VersionedField{
		Name: "Kind=gadget", Path: []string{"Kind"}, Equals: "gadget",
	})
	withGadgets := func(stamp stamper) statelogtest.Candidate {
		c := control()
		c.Kinds = []string{"widget", "gadget"}
		c.Domain = tabled{fields: fields}
		c.Rows = rowsOver(c.Domain)
		c.Encode = func(kind, id, opID string, needs []string) ([]byte, error) {
			return encodeControl(controlRecord{Envelope: controlEnvelope(kind, id, opID, needs)}, stamp)
		}
		c.Carrying = func(field statelog.VersionedField) ([]byte, error) {
			rec := controlRecord{Envelope: controlEnvelope("widget", "carrying", "suite-carrying", nil)}
			switch field.Name {
			case "widget.Colour":
				rec.Colour = "violet"
			case "Kind=gadget":
				rec.Envelope = controlEnvelope("gadget", "carrying", "suite-carrying", nil)
			default:
				return nil, fmt.Errorf("the control has no field %s", field.Name)
			}
			return encodeControl(rec, stamp)
		}
		return c
	}

	if errs := statelogtest.Stamping(withGadgets(stampBy(fields))); len(errs) != 0 {
		t.Errorf("a domain naming a gadget's row on its record was "+
			"refused: %v", errs)
	}
	errs := statelogtest.Stamping(withGadgets(func(controlRecord) ([]string, error) { return nil, nil }))
	var found bool
	for _, err := range errs {
		if strings.Contains(err.Error(), `states it needs [] and carries ["Kind=gadget"]`) {
			found = true
		}
	}
	if !found {
		t.Errorf("a gadget naming nothing passed the base-record case: %v", errs)
	}
}

// A GATE NAMES EXACTLY WHAT ITS OWN CHANGED APPLY NEEDS: nothing until a field
// the table marks [statelog.VersionedField.Gate], and no other field ever.
// Refusing every gate that names a field would fail a domain's first change to
// an eviction's apply, which the field table provides for (an older build HALTS
// at a gate it cannot read rather than applying it the old way). Each arm is one
// way the write path can state a gate; the verdict comes back from the bytes it
// published.
func TestTheSuiteHoldsAGateToItsOwnChangedApplysFields(t *testing.T) {
	t.Parallel()
	const grace, colour = "eviction.Grace", "widget.Colour"
	for name, tc := range map[string]struct {
		gate   changedGate
		refuse string // empty when the suite must accept
	}{
		"a gate carrying nothing new, naming nothing": {},
		"a gate carrying its changed apply's field, naming it": {
			gate: changedGate{needs: []string{grace}, Grace: "drain"},
		},
		"a gate carrying its changed apply's field and an ordinary one beside it": {
			gate:   changedGate{needs: []string{grace, colour}, Grace: "drain", Colour: "violet"},
			refuse: "no part of its own changed apply",
		},
		"a gate carrying its changed apply's field, naming nothing": {
			gate: changedGate{Grace: "drain"}, refuse: `needs [] and carries ["eviction.Grace"]`,
		},
		"a gate carrying nothing new, naming its changed apply's field": {
			gate: changedGate{needs: []string{grace}}, refuse: `needs ["eviction.Grace"] and carries []`,
		},
		"a gate carrying an ordinary versioned field and no changed apply": {
			gate: changedGate{needs: []string{colour}, Colour: "violet"}, refuse: "no part of its own changed apply",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := statelogtest.Stamped(t, func(*testing.T) statelogtest.Candidate {
				c := control()
				c.Domain = tabled{fields: gateFields}
				c.Rows = rowsOver(c.Domain)
				c.Write = gateWrite(tc.gate)
				return c
			})
			switch {
			case tc.refuse == "" && err != nil:
				t.Fatalf("the suite refused %s: %v", name, err)
			case tc.refuse != "" && err == nil:
				t.Fatalf("the suite passed %s", name)
			case tc.refuse != "" && !strings.Contains(err.Error(), tc.refuse):
				t.Errorf("the suite refused %s, but for something else: %v", name, err)
			}
		})
	}
}

// gateFields is the control's table once its eviction's apply has changed: the
// widget's colour, as ever, and a field only a gate carries, marked as the
// change to what the gate's apply does.
var gateFields = statelog.RecordFields{
	controlFields[0],
	{Name: "eviction.Grace", Path: []string{"grace"}, Gate: true},
}

// tabled is the control at a build reading another field table.
type tabled struct {
	controlDomain
	fields statelog.RecordFields
}

func (d tabled) RecordFields() statelog.RecordFields { return d.fields.Clone() }

// changedGate is an eviction as the write path publishes it, stating it needs
// needs whatever it carries — the arms above choose both.
type changedGate struct {
	controlGate
	needs  []string
	Grace  string `json:"grace,omitempty"`
	Colour string `json:"colour,omitempty"`
}

// gateWrite is a write path that publishes one eviction, as a node gate.
func gateWrite(gate changedGate) func(context.Context, *statelog.Publisher, store.ReplicatedReader) error {
	return func(ctx context.Context, pub *statelog.Publisher, _ store.ReplicatedReader) error {
		const node = "evicted-node"
		opID := "gate-evict-" + node
		subject := statelog.Subject{Kind: controlGateKind, ID: node}
		scope := statelog.ScopeSet{Paths: []string{controlGateKind}}
		_, err := pub.Publish(ctx, statelog.Request{
			Subject: subject, Scope: scope, OpID: opID,
			Pattern: statelog.PatternArbitrated, NodeGate: true,
			Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
				gate.controlGate = controlGate{
					Envelope: statelog.Envelope{
						Needs: gate.needs, Kind: controlGateKind, Subject: subject, OpID: opID,
						Gen: stamp.Gen, Writer: stamp.Writer, Scope: scope,
					},
					Node: node,
				}
				payload, err := json.Marshal(gate)
				return statelog.Decision{Payload: payload}, err
			},
		})
		return err
	}
}

// A DOMAIN THAT STATES THE WRONG FIELDS IS CAUGHT, both ways: a writer naming
// everything its BUILD reads holds every record back from every older node, and
// one naming nothing lets an older node apply a field away.
func TestTheSuiteCatchesADomainThatStatesTheWrongFields(t *testing.T) {
	t.Parallel()
	everything := func(controlRecord) ([]string, error) { return controlFields.Names(), nil }
	nothing := func(controlRecord) ([]string, error) { return nil, nil }
	carrying := func(stamp stamper) func(statelog.VersionedField) ([]byte, error) {
		return func(statelog.VersionedField) ([]byte, error) {
			return encodeControl(controlRecord{
				Envelope: controlEnvelope("widget", "carrying", "suite-carrying", nil),
				Colour:   "violet",
			}, stamp)
		}
	}
	for name, tc := range map[string]struct {
		mutate func(*statelogtest.Candidate)
		names  string
	}{
		"a writer that names everything its build reads on every record": {
			mutate: func(c *statelogtest.Candidate) {
				c.Encode = func(kind, id, opID string, needs []string) ([]byte, error) {
					return encodeControl(controlRecord{Envelope: controlEnvelope(kind, id, opID, needs)}, everything)
				}
			},
			names: `needs ["widget.Colour"] and carries []`,
		},
		"a writer that names nothing on every record": {
			mutate: func(c *statelogtest.Candidate) { c.Carrying = carrying(nothing) },
			names:  "would decode it, drop the field",
		},
		"a writer that names a field beside the one its record carries": {
			mutate: func(c *statelogtest.Candidate) {
				c.Carrying = carrying(func(controlRecord) ([]string, error) {
					return []string{"widget.Colour", "widget.Size"}, nil
				})
			},
			names: "retains it anyway",
		},
		"a field table whose path misses where the field is written": {
			mutate: func(c *statelogtest.Candidate) {
				// THE ENCODER READS THE SAME TABLE the candidate
				// declares, as every domain's does, so a path typo is
				// a field nothing ever names.
				misspelt := statelog.RecordFields{
					{Name: "widget.Colour", Path: []string{"color"}},
				}
				c.Domain = tabled{fields: misspelt}
				c.Carrying = carrying(stampBy(misspelt))
			},
			names: "would decode it, drop the field",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := control()
			tc.mutate(&c)
			errs := statelogtest.Stamping(c)
			if len(errs) == 0 {
				t.Fatalf("the suite passed %s", name)
			}
			var found bool
			for _, err := range errs {
				if strings.Contains(err.Error(), tc.names) {
					found = true
				}
			}
			if !found {
				t.Errorf("the suite objected, but to something else: %v", errs)
			}
		})
	}

	crowd := make(statelog.RecordFields, coord.MaxReadFieldsBytes/coord.MaxReadFieldBytes)
	for i := range crowd {
		crowd[i] = statelog.VersionedField{Name: fmt.Sprintf("F%0*d", coord.MaxReadFieldBytes-1, i), Path: []string{"f"}}
	}
	for name, tc := range map[string]struct {
		fields   statelog.RecordFields
		carrying bool
		names    string
	}{
		"a field table listing a name twice": {
			fields:   statelog.RecordFields{controlFields[0], controlFields[0]},
			carrying: true, names: "is listed twice",
		},
		"a field table past what a node's record of its reads holds": {
			fields: crowd, carrying: true, names: "raise coord.MaxReadFieldsBytes",
		},
		"a field name past what a node's record of its reads holds": {
			fields: statelog.RecordFields{{
				Name: strings.Repeat("n", coord.MaxReadFieldBytes+1), Path: []string{"colour"},
			}},
			carrying: true, names: "is not at most",
		},
		"a field table with no record carrying its field": {
			fields: controlFields, names: "no record carrying one",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := control()
			c.Domain = tabled{fields: tc.fields}
			if !tc.carrying {
				c.Carrying = nil
			}
			var found bool
			for _, err := range statelogtest.Declaration(c) {
				if strings.Contains(err.Error(), tc.names) {
					found = true
				}
			}
			if !found {
				t.Errorf("the declaration passed %s", name)
			}
		})
	}
}

// tabledItself hands out the very table its encoder stamps by.
type tabledItself struct{ controlDomain }

func (tabledItself) RecordFields() statelog.RecordFields { return controlFields }

// tabledPaths copies its field table and not the paths in it.
type tabledPaths struct{ controlDomain }

func (tabledPaths) RecordFields() statelog.RecordFields { return slices.Clone(controlFields) }

type brokenStream struct{ controlDomain }

func (b brokenStream) Stream() statelog.StreamSpec {
	s := b.controlDomain.Stream()
	s.MaxPerSubject = 1 // a strict log that keeps one message per subject
	return s
}

type ledgerless struct{ controlDomain }

func (ledgerless) OpsTable() string { return "" }

// scrubbedLedger classes its operation ledger as this node's own, so every
// snapshot scrubs it and an adopter's first attempts come back `unknown`.
type scrubbedLedger struct{ controlDomain }

func (scrubbedLedger) Tables() map[string]statelog.TableClass {
	tables := controlDomain{}.Tables()
	tables["control_ops"] = statelog.Local
	return tables
}

// gatingCompacted is the compacted control claiming that a seat depends on
// it — with an operation ledger, so the only rule it breaks is that one: a
// compacted domain's gap is a coverage number, and admission waiting on it
// withholds every seat claim on a node over one.
type gatingCompacted struct{ compactedControl }

func (gatingCompacted) GatesSeatAdmission() bool { return true }
func (gatingCompacted) OpsTable() string         { return "control_ops" }

func (gatingCompacted) Tables() map[string]statelog.TableClass {
	tables := compactedControl{}.Tables()
	tables["control_ops"] = statelog.Divergent
	return tables
}

// ledgerlessGate is the strict control with no operation ledger and nothing
// arbitrated, still claiming that a seat depends on it — the pairing the
// ledger rule refuses, with every other rule satisfied.
type ledgerlessGate struct{ controlDomain }

func (ledgerlessGate) OpsTable() string { return "" }

func (ledgerlessGate) Stream() statelog.StreamSpec {
	s := controlDomain{}.Stream()
	s.ArbitratedKinds = nil
	return s
}

func (ledgerlessGate) Tables() map[string]statelog.TableClass {
	tables := controlDomain{}.Tables()
	delete(tables, "control_ops")
	return tables
}

type nothingReplicated struct{ controlDomain }

func (nothingReplicated) Tables() map[string]statelog.TableClass {
	return map[string]statelog.TableClass{"control_widgets": statelog.Local}
}

// countingApplier is the liar: the right ROW for every delivery and the wrong
// VALUE, incrementing a column each time. That is the shape a real
// non-idempotent applier takes (a redelivery that increments, a clock read, a
// node id stamped): two nodes hold the same rows and disagree about what is in
// them, which a row count misses and only a content comparison catches.
type countingApplier struct{ controlApplier }

func (countingApplier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, _ statelog.ApplyOptions) (int, error) {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO control_widgets (id, version) VALUES (?, 1)
		ON CONFLICT (id) DO UPDATE SET version = version + 1`,
		rec.Subject.ID)
	return 1, err
}

// unlisted claims identity and has no answer for who is evicted on its log.
type unlisted struct{ controlBase }

// blindLister answers from rows other than its own log's, and so finds
// nothing.
type blindLister struct{ controlDomain }

func (blindLister) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return nil, nil
}

// deletingApplier removes a readmitted node's row instead of marking it back,
// which loses the eviction's history on every replay.
type deletingApplier struct{ controlApplier }

func (d deletingApplier) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record,
	opts statelog.ApplyOptions) (int, error) {

	if rec.Kind == controlGateKind {
		return applyControlGate(ctx, tx, rec, true)
	}
	return d.controlApplier.Apply(ctx, tx, rec, opts)
}

// listingCompacted claims no identity and answers for evictions anyway.
type listingCompacted struct{ compactedControl }

func (listingCompacted) Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return controlDomain{}.Evictions(ctx, db)
}

// A DOMAIN THAT MISNAMES ITS NODE GATE IS CAUGHT. The publisher holds a write
// flagged a node gate to this answer, and the flag excuses the
// passed-generation fence, a peer's truncated rows and the gate reserve, so
// each arm ships silently until it matters: an eviction the publisher refuses
// on the log it should unpin, a node gate a lagging build defers instead of
// stopping on, or a log counting no node naming a record that may pass every
// fence.
func TestTheSuiteCatchesADomainThatMisnamesItsNodeGate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mutate func(*statelogtest.Candidate)
		names  string
	}{
		"an identity-claiming domain whose eviction is no node gate": {
			mutate: func(c *statelogtest.Candidate) { c.Domain = evictionNotANodeGate{} },
			names:  "does not call its eviction of a node a node gate",
		},
		"a node gate that installs no apply gate": {
			mutate: func(c *statelogtest.Candidate) { c.Domain = nodeGateWithoutGate{} },
			names:  "installs no apply gate",
		},
		"a domain that claims no identity and names a node gate": {
			mutate: func(c *statelogtest.Candidate) {
				c.Domain = compactedNodeGate{}
				c.Rows = rowsOver(c.Domain)
			},
			names: "claims no identity",
		},
		"an identity-claiming candidate with no eviction record": {
			mutate: func(c *statelogtest.Candidate) { c.EncodeGate = nil },
			names:  "supplies no eviction record",
		},
		"an identity-claiming domain that reads no node gate off its log": {
			mutate: func(c *statelogtest.Candidate) { c.Domain = unprobed{controlBase{}} },
			names:  "cannot read its node gates off its log",
		},
		"a domain that reads its eviction without where that has its node": {
			mutate: func(c *statelogtest.Candidate) { c.Domain = placeDropped{} },
			names:  "once that place holds a key a later build added",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := control()
			tc.mutate(&c)
			err := statelogtest.NodeGates(c)
			if err == nil {
				t.Fatalf("the suite passed %s", name)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Errorf("the suite objected, but to something else: %v", err)
			}
		})
	}
}

// unprobed claims identity, gates its evictions, and cannot read them off its
// log — the base with the control's gate answers and none of its probe.
type unprobed struct{ controlBase }

func (unprobed) InstallsGate(env statelog.Envelope) bool { return env.Kind == controlGateKind }
func (unprobed) NodeGate(env statelog.Envelope) bool     { return env.Kind == controlGateKind }

// evictionNotANodeGate answers no to its own eviction, so the publisher would
// refuse the gesture that unpins its log.
type evictionNotANodeGate struct{ controlDomain }

func (evictionNotANodeGate) NodeGate(statelog.Envelope) bool { return false }

// placeDropped reads its eviction without where it has its node, so whoever goes by the record goes past that node
// whatever its row says.
type placeDropped struct{ controlDomain }

func (d placeDropped) Evicts(payload []byte) (statelog.NodeGate, error) {
	gate, err := d.controlDomain.Evicts(payload)
	gate.Stands = nil
	return gate, err
}

// nodeGateWithoutGate names its eviction a node gate and says it installs no
// apply gate, so a build that cannot decode it would defer it.
type nodeGateWithoutGate struct{ controlDomain }

func (nodeGateWithoutGate) InstallsGate(statelog.Envelope) bool { return false }

// compactedNodeGate counts no node and calls every record a node gate — an
// apply gate as well, so what is caught is the identity half alone.
type compactedNodeGate struct{ compactedControl }

func (compactedNodeGate) InstallsGate(statelog.Envelope) bool { return true }
func (compactedNodeGate) NodeGate(statelog.Envelope) bool     { return true }

// A DOMAIN WHOSE TRIMMED RECORD THE FRAMEWORK CANNOT USE IS CAUGHT — and each
// arm is a way one ships silently: no record, and the anchors grow with every
// subject ever written; one the framework does not recognise, and it removes
// nothing; one an older build defers, a gate, or arbitrated, and every node
// pays for it on every tick; an applier that writes a row for it, or has no
// case for it, and the first trim changes or stops every node's copy.
func TestTheSuiteCatchesADomainWhoseTrimmedRecordTheFrameworkCannotUse(t *testing.T) {
	t.Parallel()
	encoding := func(mutate func(*statelog.Envelope)) func(statelog.Envelope) ([]byte, error) {
		return func(env statelog.Envelope) ([]byte, error) {
			mutate(&env)
			return json.Marshal(env)
		}
	}
	for name, tc := range map[string]struct {
		candidate func() statelogtest.Candidate
		names     string
	}{
		"a log that writes anchors and supplies no trimmed record": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.EncodeTrimmed = nil
				return c
			},
			names: "supplies no trimmed record",
		},
		"a log that writes no anchor and supplies one": {
			candidate: func() statelogtest.Candidate {
				c := compacted()
				c.EncodeTrimmed = encodeControlTrimmed
				return c
			},
			names: "writes no anchor",
		},
		"an encoder that writes another kind": {
			candidate: withTrimmed(encoding(func(e *statelog.Envelope) {
				e.Kind, e.Subject.Kind = "widget", "widget"
			})),
			names: "would not recognise it",
		},
		"an encoder that drops the floor": {
			candidate: withTrimmed(encoding(func(e *statelog.Envelope) { e.Subject.ID = "" })),
			names:     "would not recognise it",
		},
		"an encoder that stamps an operation": {
			candidate: withTrimmed(encoding(func(e *statelog.Envelope) { e.OpID = "op-1" })),
			names:     "carries operation",
		},
		"an encoder that names a field an older build does not read": {
			candidate: withTrimmed(encoding(func(e *statelog.Envelope) { e.Needs = []string{"widget.Colour"} })),
			names:     "an older build would defer it",
		},
		"an encoder that drops the writer": {
			candidate: withTrimmed(encoding(func(e *statelog.Envelope) { e.Writer = "" })),
			names:     "eviction gate reads the writer",
		},
		"an encoder that scopes it to an object": {
			candidate: withTrimmed(encoding(func(e *statelog.Envelope) {
				e.Scope = statelog.ScopeSet{Paths: []string{"widget/w-1"}}
			})),
			names: "not the framework's",
		},
		"a domain that calls it a gate": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.Domain = trimmedGate{controlDomain{}}
				c.Rows = rowsOver(c.Domain)
				return c
			},
			names: "declares its trimmed record a gate",
		},
		"a log that arbitrates it": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.Domain = trimmedArbitrated{controlDomain{}}
				c.Rows = rowsOver(c.Domain)
				return c
			},
			names: "arbitrates the trimmed kind",
		},
		"an applier that writes a row for it": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.Applier = widgetsForAll{}
				return c
			},
			names: "wrote rows of its own",
		},
		"an applier with no case for it": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.Applier = noTrimmedCase{}
				return c
			},
			names: "did not apply the trimmed record",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := statelogtest.TrimmedAnchorsGoAndAZeroWriteIsFenced(t,
				func(*testing.T) statelogtest.Candidate { return tc.candidate() })
			if err == nil {
				t.Fatalf("the suite passed %s", name)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Errorf("the suite objected, but to something else: %v", err)
			}
		})
	}
}

// withTrimmed is the control with its trimmed-record encoder replaced.
func withTrimmed(encode func(statelog.Envelope) ([]byte, error)) func() statelogtest.Candidate {
	return func() statelogtest.Candidate {
		c := control()
		c.EncodeTrimmed = encode
		return c
	}
}

// trimmedGate calls its trimmed record an apply gate.
type trimmedGate struct{ controlDomain }

func (trimmedGate) InstallsGate(env statelog.Envelope) bool {
	return env.Kind == statelog.TrimmedKind || controlDomain{}.InstallsGate(env)
}

// trimmedArbitrated arbitrates the trimmed kind on its log.
type trimmedArbitrated struct{ controlDomain }

func (d trimmedArbitrated) Stream() statelog.StreamSpec {
	s := d.controlDomain.Stream()
	s.ArbitratedKinds = append(slices.Clone(s.ArbitratedKinds), statelog.TrimmedKind)
	return s
}

// widgetsForAll writes the control's row for every record it has no other case
// for — the trimmed record included.
type widgetsForAll struct{ controlApplier }

func (widgetsForAll) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, _ statelog.ApplyOptions) (int, error) {
	if rec.Kind == controlGateKind {
		return applyControlGate(ctx, tx, rec, false)
	}
	return applyWidget(ctx, tx, rec)
}

// THE SUITE CATCHES A BARRIER THAT WRITES A ROW or needs a field, and a
// candidate that never says whether its log has one.
func TestTheSuiteCatchesABarrierThatWritesARow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		candidate func() statelogtest.Candidate
		names     string
	}{
		"a candidate that states neither a barrier nor none": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.EncodeBarrier = nil
				return c
			},
			names: "does not say its log has no barrier",
		},
		"a candidate that states both": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.NoBarrier = true
				return c
			},
			names: "state one",
		},
		"an applier that writes a row for it": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.Applier = widgetsForAll{}
				return c
			},
			names: "changed rows for a barrier",
		},
		"an applier with no case for it": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.Applier = noBarrierCase{}
				return c
			},
			names: "did not apply its barrier",
		},
		// A FIELD THE CONTROL READS, so its own applier passes the barrier and
		// only an older node's would not.
		"an encoder whose barrier needs a field": {
			candidate: func() statelogtest.Candidate {
				c := control()
				c.EncodeBarrier = func(env statelog.Envelope) ([]byte, error) {
					env.Needs = []string{controlFields[0].Name}
					return encodeControlBarrier(env)
				}
				return c
			},
			names: "a barrier needs no field",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := statelogtest.ABarrierWritesNoRow(t,
				func(*testing.T) statelogtest.Candidate { return tc.candidate() })
			if err == nil {
				t.Fatalf("the suite passed %s", name)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Errorf("the suite objected, but to something else: %v", err)
			}
		})
	}
}

// noBarrierCase faults on a barrier, as a domain's exhaustive switch does on a
// kind it has no case for.
type noBarrierCase struct{ controlApplier }

func (noBarrierCase) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, opts statelog.ApplyOptions) (int, error) {
	if rec.Kind == statelog.BarrierKind {
		return 0, fmt.Errorf("control: no case for a %q record", rec.Kind)
	}
	return controlApplier{}.Apply(ctx, tx, rec, opts)
}

// noTrimmedCase faults on the trimmed record, as a domain's exhaustive switch
// does on a kind it has no case for.
type noTrimmedCase struct{ controlApplier }

func (noTrimmedCase) Apply(ctx context.Context, tx *sql.Tx, rec statelog.Record, opts statelog.ApplyOptions) (int, error) {
	if rec.Kind == statelog.TrimmedKind {
		return 0, fmt.Errorf("control: no case for a %q record", rec.Kind)
	}
	return controlApplier{}.Apply(ctx, tx, rec, opts)
}
