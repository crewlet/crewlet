package iamdomain_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE SWEEP DELETES BY POSITION RANGE, NEVER BY A CLOCK: identity-claimed rows
// stay byte-identical across nodes only if every node deletes the same rows
// (sweep.go's header).
//
// The one per-node clock the applier could reach is the BATCH instant:
// [applyContext] carries the broker's instant and not ApplyOptions.Now, so this
// is structural. The case varies the batch instant, asserts it changes nothing,
// then asserts the POSITION decided.
func TestTheSweepDeletesByPositionRangeNeverByAClock(t *testing.T) {
	t.Parallel()

	// TWO NODES, TWO BATCH CLOCKS, ONE RECORD. The skew is a year, past every
	// horizon this domain keeps, so a sweep that read the batch instant would
	// delete a different set on each.
	early := brokerAt.Add(-365 * 24 * time.Hour)
	late := brokerAt.Add(365 * 24 * time.Hour)

	first := sweepRig(t, early)
	second := sweepRig(t, late)
	if got, want := first.trail(), second.trail(); !equalRows(got, want) {
		t.Fatalf("the two nodes started from different rows: %v vs %v", got, want)
	}

	// The record's own horizon: everything below position 3, which is the
	// first two trail rows and not the third.
	record := sweepRecord(t, iamdomain.Sweep{
		V: iamdomain.DocumentVersion, Bucket: iamdomain.BucketOf(sweptPerson),
		Changes: 3,
	})
	first.apply(record, early)
	second.apply(record, late)

	got, want := first.trail(), second.trail()
	if !equalRows(got, want) {
		t.Fatalf("two nodes a year apart on their batch clocks deleted "+
			"different rows:\n node with the early clock kept %v\n node with "+
			"the late clock kept %v\n— the sweep is reading a per-node clock, "+
			"so 'N byte-identical copies' is a claim about how synchronised "+
			"they are", got, want)
	}
	if len(got) != 1 {
		t.Errorf("the sweep kept %d rows, want the one at or above the "+
			"horizon: %v", len(got), got)
	}
}

// A ZERO HORIZON DELETES NOTHING ("no rows old enough yet"), never everything.
// The arithmetic already says so; this guards the opposite reading, easy to
// write by accident, which would empty a new company's trail on its first tick.
func TestAZeroHorizonSweepsNothing(t *testing.T) {
	t.Parallel()
	rig := sweepRig(t, brokerAt)
	before := rig.trail()
	rig.apply(sweepRecord(t, iamdomain.Sweep{
		V: iamdomain.DocumentVersion, Bucket: iamdomain.BucketOf(sweptPerson),
	}), brokerAt)
	if after := rig.trail(); !equalRows(before, after) {
		t.Errorf("a sweep with no horizon deleted rows: %v became %v — a zero "+
			"position is below every row's version, and reading it as "+
			"'everything' empties a new company's trail on its first tick",
			before, after)
	}
}

// AND A SWEEP NEVER EXCEEDS ONE TRANSACTION'S ROW BUDGET, though a bucket
// unswept for a month holds a month's rows: uncapped, one apply would hold this
// store's only writer with every other domain waiting. The cap is cheap because
// the bucket converges: what is left is swept next tick.
func TestTheSweepNeverExceedsOneTransactionsBudget(t *testing.T) {
	t.Parallel()
	rig := sweepRig(t, brokerAt)

	// More trail rows than one transaction may delete, in one bucket.
	const over = iamdomain.MaxSweepRows + 25
	rig.fillTrail(over)

	rows := rig.apply(sweepRecord(t, iamdomain.Sweep{
		V: iamdomain.DocumentVersion, Bucket: iamdomain.BucketOf(sweptPerson),
		Changes: 1 << 40,
	}), brokerAt)
	if rows > iamdomain.MaxSweepRows {
		t.Errorf("one sweep record deleted %d rows and the budget is %d — this "+
			"transaction holds the store's only writer, and every other "+
			"domain's apply is waiting behind it", rows, iamdomain.MaxSweepRows)
	}
	if rows == 0 {
		t.Fatal("the sweep deleted nothing, so the cap is not what bounded it")
	}
	// AND WHAT IS LEFT IS SWEPT NEXT TICK, so the cap bounds one transaction,
	// not the retention.
	remaining := len(rig.trail())
	if remaining == 0 {
		t.Fatal("one record swept everything, so the cap did not apply and " +
			"this case is asserting nothing")
	}
	for range 3 {
		rig.apply(sweepRecord(t, iamdomain.Sweep{
			V: iamdomain.DocumentVersion, Bucket: iamdomain.BucketOf(sweptPerson),
			Changes: 1 << 40,
		}), brokerAt)
	}
	if after := len(rig.trail()); after >= remaining {
		t.Errorf("three more sweeps left %d rows of %d — a bucket past the cap "+
			"must converge, or its retention never takes effect at all",
			after, remaining)
	}
}

// AND THE BUDGET IS THE RECORD'S, NOT EACH STATEMENT'S: just over half a budget
// behind each of three predicates in one bucket (the change trail, the session
// trail, the ended sessions), which a per-statement LIMIT would delete in full,
// one and a half budgets in a transaction sized for one.
func TestOneSweepRecordSharesItsBudgetAcrossEveryTable(t *testing.T) {
	t.Parallel()
	rig := sweepRig(t, brokerAt)
	bucket := iamdomain.BucketOf(sweptPerson)
	const each = iamdomain.MaxSweepRows/2 + 10
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		for i := range each {
			for _, class := range []iamdomain.HistoryClass{
				iamdomain.ClassChange, iamdomain.ClassSession,
			} {
				if _, err := tx.ExecContext(t.Context(), `
					INSERT INTO iam_history
						(id, class, object_kind, object_id, person_id, op,
						 created_at, broker_at, bucket, version, document)
					VALUES (?, ?, 'person', ?, ?, 'status', 1, 1, ?, ?, x'')`,
					fmt.Sprintf("%s-%d", class, i), string(class), sweptPerson,
					sweptPerson, int64(bucket), i+1); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(t.Context(), `
				INSERT INTO iam_sessions
					(lineage, person_id, ended_at, ended_reason, bucket,
					 created_at, version, document)
				VALUES (?, ?, 1, 'logout', ?, 1, ?, x'')`,
				fmt.Sprintf("lineage-%d", i), sweptPerson, int64(bucket),
				i+1); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("fill the bucket: %v", err)
	}

	rows := rig.apply(sweepRecord(t, iamdomain.Sweep{
		V: iamdomain.DocumentVersion, Bucket: bucket,
		Changes: 1 << 40, Sessions: 1 << 40, Expired: brokerAt, Closed: brokerAt,
	}), brokerAt)
	if rows > iamdomain.MaxSweepRows {
		t.Fatalf("one sweep record deleted %d rows across its statements and the "+
			"budget is %d — a LIMIT per statement is a budget per statement, "+
			"and this transaction holds the store's only writer", rows,
			iamdomain.MaxSweepRows)
	}
	if rows < iamdomain.MaxSweepRows {
		t.Errorf("one sweep record deleted %d rows with %d due — it stopped "+
			"short of the budget, so a backlog converges slower than it has to",
			rows, 3*each)
	}
}

// A SWEEP NAMING A BUCKET THIS ESTATE DOES NOT HAVE IS REFUSED, rather than
// silently deleting nothing for ever: a retention that reports itself running
// and collects nothing.
func TestASweepPastTheBucketCountIsRefused(t *testing.T) {
	t.Parallel()
	rig := sweepRig(t, brokerAt)
	record := sweepRecord(t, iamdomain.Sweep{
		V: iamdomain.DocumentVersion, Bucket: iamdomain.Buckets + 1, Changes: 1 << 40,
	})
	err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := rig.applier.Apply(t.Context(), tx, record,
			statelog.ApplyOptions{Now: brokerAt, StoredAt: brokerAt})
		return err
	})
	if err == nil {
		t.Error("a sweep naming a bucket outside the estate applied — it would " +
			"delete nothing, for ever, while reporting itself as retention " +
			"that runs")
	}
}

// EACH COLUMN IS COLLECTED AGAINST ITS OWN CARRIED INSTANT: a session's end,
// an invitation's redemption and a credential's revocation, which the broker
// stamped, against Closed; a session's absolute deadline, an invitation's
// expiry and a credential's, which the fleet's time stamped, against Expired.
// Every row here stopped at one instant, and a record carrying the two bounds
// on either side of it collects one half.
//
// Mutation: collect any of the six against the other instant, and this is red.
func TestEachColumnIsCollectedAgainstItsOwnCarriedInstant(t *testing.T) {
	t.Parallel()
	stopped := brokerAt.Add(-iamdomain.SessionRowGrace)
	bucket := iamdomain.BucketOf(sweptPerson)
	for _, c := range []struct {
		name                     string
		expired, closed          time.Time
		keepEnded, keepLapsed    bool
		keepRedeemed, keepExpiry bool
	}{
		{"past Closed only", stopped, stopped.Add(time.Millisecond), false, true, false, true},
		{"past Expired only", stopped.Add(time.Millisecond), stopped, true, false, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := sweepRig(t, brokerAt)
			if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
				for _, row := range []struct {
					query string
					args  []any
				}{
					{`INSERT INTO iam_sessions (lineage, person_id, ended_at, ended_reason,
						bucket, created_at, version, document)
						VALUES ('ended', ?, ?, 'logout', ?, 1, 1, x'')`,
						[]any{sweptPerson, stopped.UnixMilli(), int64(bucket)}},
					{`INSERT INTO iam_sessions (lineage, person_id, absolute_expires_at,
						bucket, created_at, version, document)
						VALUES ('lapsed', ?, ?, ?, 1, 1, x'')`,
						[]any{sweptPerson, stopped.UnixMilli(), int64(bucket)}},
				} {
					if _, err := tx.ExecContext(t.Context(), row.query, row.args...); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("plant the sessions: %v", err)
			}
			plantRedeemed(t, rig.db, "redeemed", stopped, bucket)
			plantExpiring(t, rig.db, "expiring", stopped, bucket)
			// A SERVICE ACCOUNT'S TWO TOKENS, in a bucket of its own: one the
			// broker stamped revoked at `stopped`, one whose deadline it is.
			pipeline := enrolPipeline(t, rig.writeRig)
			setCredentials(t, rig.writeRig, pipeline, "tokens",
				iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "revoked",
					Method: iamdomain.MethodToken, Verifier: "h1", RevokedAt: stopped},
				iamdomain.Credential{V: iamdomain.DocumentVersion, ID: "lapsed",
					Method: iamdomain.MethodToken, Verifier: "h2",
					ExpiresAt: fleettime.StoredDeadline(stopped)})
			if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(t.Context(), `UPDATE iam_credentials
					SET revoked_at = ? WHERE id = 'revoked'`, stopped.UnixMilli())
				return err
			}); err != nil {
				t.Fatalf("plant the revocation's broker instant: %v", err)
			}

			for _, b := range []iamdomain.Bucket{bucket, iamdomain.BucketOf(pipeline)} {
				rig.apply(sweepRecord(t, iamdomain.Sweep{
					V: iamdomain.DocumentVersion, Bucket: b,
					Expired: c.expired, Closed: c.closed,
				}), brokerAt)
			}
			for _, row := range []struct {
				what  string
				query string
				kept  bool
			}{
				{"the ended session", `SELECT COUNT(*) FROM iam_sessions WHERE lineage = 'ended'`, c.keepEnded},
				{"the lapsed session", `SELECT COUNT(*) FROM iam_sessions WHERE lineage = 'lapsed'`, c.keepLapsed},
				{"the redeemed invitation", `SELECT COUNT(*) FROM iam_invites WHERE id = 'redeemed'`, c.keepRedeemed},
				{"the expired invitation", `SELECT COUNT(*) FROM iam_invites WHERE id = 'expiring'`, c.keepExpiry},
				{"the revoked token", `SELECT COUNT(*) FROM iam_credentials WHERE id = 'revoked'`, c.keepEnded},
				{"the lapsed token", `SELECT COUNT(*) FROM iam_credentials WHERE id = 'lapsed'`, c.keepLapsed},
			} {
				if kept := countRows(t, rig.db, row.query) == 1; kept != row.kept {
					t.Errorf("%s kept: %v, want %v (Expired %s, Closed %s, stopped %s)",
						row.what, kept, row.kept, c.expired, c.closed, stopped)
				}
			}
		})
	}
}

// --- the rig ---------------------------------------------------------------- //

const sweptPerson = "018f3a9c-0000-7000-8000-00000000beef"

// sweepRigT is one node's applier and store, with a trail already in it.
type sweepRigT struct {
	*writeRig
	written int
}

// sweepRig builds a node whose clock is `now`, with three trail rows at
// positions 1, 2 and 3.
func sweepRig(t *testing.T, now time.Time) *sweepRigT {
	t.Helper()
	rig := &sweepRigT{writeRig: newWriteRig(t)}
	for seq := range 3 {
		rig.write(uint64(seq+1), now)
	}
	return rig
}

// write puts one trail row in, through the APPLIER rather than through SQL, so
// the rows are the ones a record actually produces.
func (r *sweepRigT) write(seq uint64, now time.Time) {
	r.t.Helper()
	payload, err := iamdomain.Encode(iamdomain.MutationRecord{
		RecordEnvelope: iamdomain.RecordEnvelope{
			V: iamdomain.RecordVersion, OpID: opIDFor(seq),
			Subject: iamdomain.PersonSubject(sweptPerson),
			Op:      iamdomain.OpStatus, Gen: 0, Writer: "node-a",
			Scope: iamdomain.PeopleScope(sweptPerson),
		},
		Person: sweptPerson, Actor: "suite", ActorKind: iam.KindMachine,
		Mutation: mustJSON(r.t, iamdomain.StatusChange{
			V: iamdomain.DocumentVersion, Stage: iam.StageActive,
		}),
	})
	if err != nil {
		r.t.Fatalf("encode: %v", err)
	}
	r.apply(statelog.Record{
		Envelope: statelog.Envelope{
			V: iamdomain.RecordVersion, Kind: string(iamdomain.KindPerson),
			Subject: statelog.Subject{
				Kind: string(iamdomain.KindPerson), ID: sweptPerson,
			},
			Op: string(iamdomain.OpStatus), OpID: opIDFor(seq),
		},
		Position: statelog.Position{
			Stream: iamdomain.Domain{}.Stream().Name, Seq: seq,
		},
		Payload: payload, StoredAt: brokerAt,
	}, now)
	r.written++
}

// fillTrail puts n more trail rows in, at ascending positions.
func (r *sweepRigT) fillTrail(n int) {
	r.t.Helper()
	for i := range n {
		r.write(uint64(r.written+i+1), brokerAt)
	}
}

// apply runs one record through this node's applier and returns the rows it
// wrote or deleted.
//
// `now` IS THE BATCH INSTANT AND NOTHING ELSE; StoredAt stays the broker's
// stamp, identical on every node. Varying both would prove only that two
// different records produce two different states.
func (r *sweepRigT) apply(rec statelog.Record, now time.Time) int {
	r.t.Helper()
	var rows int
	if err := r.db.Tx(r.t.Context(), func(tx *sql.Tx) error {
		var err error
		rows, err = r.applier.Apply(r.t.Context(), tx, rec,
			statelog.ApplyOptions{Now: now, StoredAt: rec.StoredAt})
		return err
	}); err != nil {
		r.t.Fatalf("apply: %v", err)
	}
	return rows
}

// trail is every trail row's id, in order — the thing two nodes must agree on.
func (r *sweepRigT) trail() []string {
	return r.column(`SELECT id FROM iam_history ORDER BY id`)
}

// sweepRecord wraps one sweep payload as the framework delivers it.
func sweepRecord(t *testing.T, sweep iamdomain.Sweep) statelog.Record {
	t.Helper()
	const version = iamdomain.RecordVersion
	subject := iamdomain.SweepSubject(sweep.Bucket)
	payload, err := iamdomain.Encode(iamdomain.MutationRecord{
		RecordEnvelope: iamdomain.RecordEnvelope{
			V: version, OpID: "sweep-" + subject.ID,
			Subject: subject, Op: iamdomain.OpSweep, Writer: "node-a",
			Scope: iamdomain.BucketScope(sweep.Bucket % iamdomain.Buckets),
		},
		Actor: "engine", ActorKind: iam.KindEngine,
		Mutation: mustJSON(t, sweep),
	})
	if err != nil {
		t.Fatalf("encode a sweep: %v", err)
	}
	return statelog.Record{
		Envelope: statelog.Envelope{
			V: version, Kind: string(iamdomain.KindSweep),
			Subject: statelog.Subject{
				Kind: string(iamdomain.KindSweep), ID: subject.ID,
			},
			Op: string(iamdomain.OpSweep), OpID: "sweep-" + subject.ID,
		},
		Position: statelog.Position{
			Stream: iamdomain.Domain{}.Stream().Name, Seq: 1 << 30,
		},
		Payload: payload, StoredAt: brokerAt,
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func opIDFor(seq uint64) string {
	return "op-" + string(rune('a'+int(seq%26))) + itoa(int(seq))
}

func equalRows(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

var _ = context.Background

// A SWEEP COLLECTS WHAT WAS SPENT, from the rows AND the document.
//
// A redeemed invitation and a revoked or expired credential are collected a
// week past the moment each stopped being presentable, by the record's own
// instant; anything more recent, or still presentable, stays. The last step
// holds the document half: the next credential change forms the new set from
// the document, so a row-only delete would be republished.
func TestASweepCollectsWhatWasSpent(t *testing.T) {
	t.Parallel()
	// THE PUBLISHER'S CLOCK IS brokerAt, so its collection instant is a week
	// before it; "long ago" is past that by more than the slack, which makes
	// the bucket due.
	cutoff := brokerAt.Add(-iamdomain.SessionRowGrace)
	long, recent := cutoff.Add(-2*iamdomain.SweepSlack), cutoff.Add(time.Hour)
	credentials := []iamdomain.Credential{
		{V: iamdomain.DocumentVersion, ID: "revoked-long-ago",
			Method: iamdomain.MethodToken, Verifier: "h1", RevokedAt: long},
		{V: iamdomain.DocumentVersion, ID: "expired-long-ago",
			Method: iamdomain.MethodToken, Verifier: "h2", ExpiresAt: fleettime.StoredDeadline(long)},
		{V: iamdomain.DocumentVersion, ID: "revoked-recently",
			Method: iamdomain.MethodToken, Verifier: "h3", RevokedAt: recent},
		{V: iamdomain.DocumentVersion, ID: "live-token",
			Method: iamdomain.MethodToken, Verifier: "h4",
			ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(30 * 24 * time.Hour))},
		{V: iamdomain.DocumentVersion, ID: "password",
			Method: iamdomain.MethodPassword, Verifier: "argon"},
		// A RESET LINK IS COLLECTED LIKE ANY OTHER CREDENTIAL: one past its
		// day goes, one still good stays.
		{V: iamdomain.DocumentVersion, ID: "reset-expired-long-ago",
			Method: iamdomain.MethodReset, Verifier: "h6", ExpiresAt: fleettime.StoredDeadline(long)},
		{V: iamdomain.DocumentVersion, ID: "reset-live",
			Method: iamdomain.MethodReset, Verifier: "h7",
			ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(24 * time.Hour))},
	}
	spent := func(t *testing.T) (*sweepRigT, string) {
		t.Helper()
		rig := &sweepRigT{writeRig: newWriteRig(t)}
		person := uuid.Must(uuid.NewV7()).String()
		if err := rig.enrol(iamdomain.Creation{
			PersonID: person, Kind: iam.KindMachine, Stage: iam.StageActive,
			Name: "Release pipeline", Login: "release:pipeline",
			OpID: "enrol-pipeline", Reason: "a pipeline",
		}); err != nil {
			t.Fatalf("enrol: %v", err)
		}
		if err := rig.during(func() error {
			_, err := rig.writer.SetCredentials(t.Context(), iamdomain.CredentialSet{
				PersonID: person, OpID: "tokens",
				Apply: func([]iamdomain.Credential) ([]iamdomain.Credential, error) {
					return credentials, nil
				},
			})
			return err
		}); err != nil {
			t.Fatalf("SetCredentials: %v", err)
		}
		bucket := int64(iamdomain.BucketOf(person))
		if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
			for id, redeemed := range map[string]time.Time{
				"spent-long-ago": long, "spent-recently": recent,
			} {
				if _, err := tx.ExecContext(t.Context(), `
					INSERT INTO iam_invites
						(id, email_blind, redeemed_at, bucket, created_at,
						 version, document)
					VALUES (?, ?, ?, ?, 1, 1, x'')`, "invite-"+id, "blind-"+id,
					redeemed.UnixMilli(), bucket); err != nil {
					return err
				}
			}
			// THE BROKER'S INSTANTS for the two revocations, which the
			// applier stamped at this record's and every later record keeps.
			for id, revoked := range map[string]time.Time{
				"revoked-long-ago": long, "revoked-recently": recent,
			} {
				if _, err := tx.ExecContext(t.Context(), `
					UPDATE iam_credentials SET revoked_at = ? WHERE id = ?`,
					revoked.UnixMilli(), id); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("plant the spent rows: %v", err)
		}
		return rig, person
	}
	held := func(rig *sweepRigT, person string) (rows, document []string) {
		rows = rig.column(`SELECT id FROM iam_credentials WHERE person_id = ?
			ORDER BY id`, person)
		raw := rig.column(`SELECT document FROM iam_people WHERE id = ?`, person)
		if len(raw) != 1 {
			rig.t.Fatalf("person %s has %d rows", person, len(raw))
		}
		doc, err := iamdomain.DecodePerson([]byte(raw[0]))
		if err != nil {
			rig.t.Fatalf("decode the person: %v", err)
		}
		for _, c := range doc.Credentials {
			document = append(document, c.ID)
		}
		slices.Sort(document)
		return rows, document
	}
	kept := []string{"live-token", "password", "reset-live", "revoked-recently"}

	t.Run("it collects what was spent a week ago", func(t *testing.T) {
		t.Parallel()
		rig, person := spent(t)
		// THROUGH THE PUBLISHER, so the record is the one a node writes and
		// sits at a real position on the log the next write follows.
		var report iamdomain.SweepReport
		if err := rig.during(func() error {
			var err error
			report, err = sweepOn(t.Context(), rig.sweeper(brokerAt), defaultHorizons)
			return err
		}); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		rig.drain()
		if !slices.Equal(report.Published, []iamdomain.Bucket{iamdomain.BucketOf(person)}) {
			t.Fatalf("the tick published %v, want the one bucket holding what was "+
				"spent", report.Published)
		}
		at, err := rig.log.End(t.Context())
		if err != nil {
			t.Fatalf("read the log's end: %v", err)
		}
		rows, document := held(rig, person)
		if !slices.Equal(rows, kept) {
			t.Errorf("the credential rows are %v, want %v", rows, kept)
		}
		if !slices.Equal(document, kept) {
			t.Errorf("the person's document lists %v, want %v — the next change "+
				"to their credentials would republish what the sweep deleted",
				document, kept)
		}
		for table, want := range map[string][]string{
			"iam_invites": {"invite-spent-recently"},
		} {
			if got := rig.column(`SELECT id FROM ` + table + ` ORDER BY id`); !slices.Equal(got, want) {
				t.Errorf("%s holds %v, want %v", table, got, want)
			}
		}
		// THE ROW'S VERSION MOVES WITH THE DOCUMENT, so a person record
		// redelivered from before the sweep cannot write back what it collected;
		// a writer arbitrates on the subject's anchor, never this column.
		stamped := rig.column(`SELECT version FROM iam_people WHERE id = ?`,
			person)
		if len(stamped) != 1 || stamped[0] != strconv.FormatUint(at, 10) {
			t.Errorf("the person's version is %v, want the sweep's position %d",
				stamped, at)
		}

		// AND THE NEXT CHANGE TO THEIR CREDENTIALS resurrects nothing.
		if err := rig.during(func() error {
			_, err := rig.writer.SetCredentials(t.Context(), iamdomain.CredentialSet{
				PersonID: person, OpID: "one-more",
				Apply: func(current []iamdomain.Credential) ([]iamdomain.Credential, error) {
					return append(current, iamdomain.Credential{
						V: iamdomain.DocumentVersion, ID: "new-token",
						Method: iamdomain.MethodToken, Verifier: "h5",
					}), nil
				},
			})
			return err
		}); err != nil {
			t.Fatalf("SetCredentials after the sweep: %v", err)
		}
		rows, _ = held(rig, person)
		want := append(slices.Clone(kept), "new-token")
		slices.Sort(want)
		if !slices.Equal(rows, want) {
			t.Errorf("after the next credential change the rows are %v, want "+
				"%v — a swept credential came back", rows, want)
		}
	})
}

// THE PUBLISHER FINDS A BUCKET DUE FOR WHAT WAS SPENT, and collects it: a
// bucket whose only due row is a credential revoked a week and a day ago,
// which probes of only the lapsed rows would never publish a record for.
func TestTheSweepPublisherFindsABucketDueForWhatWasSpent(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := uuid.Must(uuid.NewV7()).String()
	if err := rig.enrol(iamdomain.Creation{
		PersonID: person, Kind: iam.KindMachine, Stage: iam.StageActive,
		Name: "Release pipeline", Login: "release:pipeline",
		OpID: "enrol-pipeline", Reason: "a pipeline",
	}); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	wall := time.Now().UTC()
	if err := rig.during(func() error {
		_, err := rig.writer.SetCredentials(t.Context(), iamdomain.CredentialSet{
			PersonID: person, OpID: "revoke",
			Apply: func([]iamdomain.Credential) ([]iamdomain.Credential, error) {
				return []iamdomain.Credential{{V: iamdomain.DocumentVersion,
					ID: "revoked", Method: iamdomain.MethodToken, Verifier: "h",
					RevokedAt: wall}}, nil
			},
		})
		return err
	}); err != nil {
		t.Fatalf("SetCredentials: %v", err)
	}
	later := rig.sweeper(wall.Add(iamdomain.SessionRowGrace + iamdomain.SweepSlack +
		time.Hour))
	var report iamdomain.SweepReport
	if err := rig.during(func() error {
		var err error
		report, err = sweepOn(t.Context(), later, defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	want := iamdomain.BucketOf(person)
	if !slices.Equal(report.Published, []iamdomain.Bucket{want}) {
		t.Fatalf("a week and a day past a revocation the tick published %v, "+
			"want the revoked token's bucket %s", report.Published, want)
	}
	rig.drain()
	if env := rig.lastEnvelope(); env.Op != iamdomain.OpSweep {
		t.Errorf("the newest record is op %s, want the sweep", env.Op)
	}
	if got := rig.column(`SELECT id FROM iam_credentials WHERE person_id = ?`,
		person); len(got) != 0 {
		t.Errorf("the revoked token outlived the sweep that was due for it: %v", got)
	}
}

// AN INVITATION WITH NO EXPIRY IS COLLECTED, as one that aged out is: every
// reader reads it as aged out, so kept it would leave a dead invitation's
// sealed address in every data node's estate. The publisher finds its bucket
// due on it alone, and the apply collects it beside an outstanding invitation
// in the same bucket, which stays.
//
// Mutation: read a zero expiry as `never` in the publisher's probe and nothing
// is published; in the apply's delete and the row outlives the sweep.
func TestTheSweepCollectsAnInvitationWithNoExpiry(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	const address = "lee@example.com"
	dead := uuid.Must(uuid.NewV7()).String()
	applyInvitationByHand(t, rig, dead, address, "a-secret",
		rig.vacantSeat("platform-lead"), time.Time{}, 1)
	bucket := iamdomain.BucketOf(blindOf(t, address))
	// AN OUTSTANDING ONE IN THE SAME BUCKET, which the sweep leaves alone: the
	// control that the delete is about the expiry, not the bucket.
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO iam_invites (id, email_blind, expires_at, bucket,
				created_at, version, document)
			VALUES ('invite-outstanding', 'blind-outstanding', ?, ?, 1, 1, x'')`,
			brokerAt.Add(168*time.Hour).UnixMilli(), int64(bucket))
		return err
	}); err != nil {
		t.Fatalf("plant the outstanding invitation: %v", err)
	}

	var report iamdomain.SweepReport
	if err := rig.during(func() error {
		var err error
		report, err = sweepOn(t.Context(), rig.sweeper(brokerAt), defaultHorizons)
		return err
	}); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	rig.drain()
	if !slices.Equal(report.Published, []iamdomain.Bucket{bucket}) {
		t.Fatalf("the tick published %v, want the bucket holding the invitation "+
			"with no expiry, %s", report.Published, bucket)
	}
	if got := rig.column(`SELECT id FROM iam_invites ORDER BY id`); !slices.Equal(got,
		[]string{"invite-outstanding"}) {
		t.Errorf("the invitations after the sweep are %v, want the outstanding "+
			"one alone", got)
	}
}

// lastEnvelope is the newest record on the rig's log, as every build reads it.
func (r *writeRig) lastEnvelope() iamdomain.RecordEnvelope {
	r.t.Helper()
	last, err := r.log.End(r.t.Context())
	if err != nil {
		r.t.Fatalf("read the log's end: %v", err)
	}
	_, payload, _, ok, err := r.log.At(r.t.Context(), last)
	if err != nil || !ok {
		r.t.Fatalf("read record %d: %v (present %v)", last, err, ok)
	}
	body, verdict := r.verifier.Open(payload)
	if verdict != recordseal.Verified {
		r.t.Fatalf("record %d did not verify: %s", last, verdict)
	}
	env, err := iamdomain.DecodeEnvelope(body)
	if err != nil {
		r.t.Fatalf("decode the envelope: %v", err)
	}
	return env
}
