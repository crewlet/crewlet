package iamdomain

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RECORD NAMES EXACTLY THE VERSIONED FIELDS IT CARRIES, KEEPS WHAT IT ALREADY
// NAMED, AND ONE EVERY BUILD MUST READ NAMES NONE.
//
// A record naming a field a peer does not read is deferred there and blocks its
// scope, so a later field holds back only the records carrying it. Refused: a
// gate, barrier or generation carrying or naming one (an older node halts at or
// retains it), save a change to the gate's own apply
// ([statelog.VersionedField.Gate]), which halts older builds; a field beside it
// is still refused. Mutation, each red: name a field no record carries, leave a
// carried one out, drop what was already named, drop the refusal, refuse gate
// fields.
func TestARecordNamesExactlyTheFieldsItCarries(t *testing.T) {
	t.Parallel()
	person := "0192f00d-0000-7000-8000-0000000000aa"
	status := func(needs []string, reason string) MutationRecord {
		return MutationRecord{
			RecordEnvelope: RecordEnvelope{Needs: needs, OpID: "op-1",
				Subject: PersonSubject(person), Op: OpStatus, Scope: PeopleScope(person)},
			Person: person, Actor: "ana.admin", ActorKind: iam.KindPerson,
			OperatorID: "pat:x", Reason: reason,
		}
	}
	// A FIELD A LATER BUILD ADDS, on every op.
	const reason = "MutationRecord.Reason"
	later := append(slices.Clone(versionedFields), statelog.VersionedField{
		Name: reason, Path: []string{"reason"}})

	for _, tc := range []struct {
		name   string
		rec    MutationRecord
		fields statelog.RecordFields
		want   []string
	}{
		{"carrying nothing versioned", status(nil, ""), versionedFields, nil},
		{"carrying a later field", status(nil, "left the building"), later, []string{reason}},
		{"not carrying the later field", status(nil, ""), later, nil},
		{"relayed, naming what it carries", status([]string{reason}, "left"), later,
			[]string{reason}},
		// A relay keeps its writer's names, and states what is left out: a
		// build that does not read the field would apply the record without it.
		{"naming another field", status([]string{"suite.Unread"}, "left"), later,
			[]string{reason, "suite.Unread"}},
	} {
		if got, err := needsUnder(tc.rec, tc.fields); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("a record %s names (%q, %v), want %q", tc.name, got, err, tc.want)
		}
	}

	// A RECORD EVERY BUILD MUST READ carries no versioned field, named or not.
	gate := MutationRecord{
		RecordEnvelope: RecordEnvelope{OpID: "op-remove",
			Subject: DirectorySubject(), Op: OpRemove, Scope: PeopleScope(person)},
		Person: person, Reason: "left the building",
	}
	if _, err := gate.encodeWith(later); err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("a removal carrying a later field encoded with %v, want a refusal "+
			"naming %s — an older node halts at a gate it cannot read", err, reason)
	}
	gate.Needs = []string{reason}
	if _, err := gate.encodeWith(later); err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("a removal naming the later field it carries encoded with %v, want a "+
			"refusal naming %s", err, reason)
	}

	// SAVE A CHANGE TO THE GATE'S OWN APPLY, which the record names so every
	// older build halts at it.
	gateField := statelog.VersionedField{Name: reason, Op: string(OpRemove),
		Path: []string{"reason"}, Gate: true}
	changed := append(slices.Clone(versionedFields), gateField)
	gate.Needs = nil
	if got, err := needsUnder(gate, changed); err != nil || !slices.Equal(got, []string{reason}) {
		t.Errorf("a removal carrying its own changed apply names (%q, %v), want %s — an "+
			"older build must halt at the record rather than apply it by the rule it has",
			got, err, reason)
	}
	// AND NOTHING BESIDE IT, which the gate did not need and an older node
	// would leave service for.
	const actor = "MutationRecord.Actor"
	beside := append(slices.Clone(changed), statelog.VersionedField{
		Name: actor, Path: []string{"actor"}})
	gate.Actor = "ana.admin"
	if _, err := gate.encodeWith(beside); err == nil || !strings.Contains(err.Error(), actor) {
		t.Errorf("a removal carrying a field beside its own changed apply encoded with %v, "+
			"want a refusal naming %s — an older node would halt for a field rather than "+
			"for a rule it cannot honour", err, actor)
	}
}

// needsUnder encodes a record under a field table and reads back the fields it
// names.
func needsUnder(rec MutationRecord, fields statelog.RecordFields) ([]string, error) {
	body, err := rec.encodeWith(fields)
	if err != nil {
		return nil, err
	}
	env, err := DecodeEnvelope(body)
	return env.Needs, err
}

// A CREDENTIAL RIDES EVERY RECORD ITS PARTY WRITES, the gates included.
//
// A token acts as its owner, so the actor is the owner either way and the
// credential alone tells the gestures apart; without it a trail row reads a
// token's gesture as the owner's, worst on a removal or a company-wide
// invalidation. The node's own writer, acting through nothing, carries none.
// Mutation: leave it off the gates, or off every record, and a row goes red.
func TestACredentialRidesEveryRecordItsPartyWrites(t *testing.T) {
	t.Parallel()
	const via = "pat:0192f00d-0000-7000-8000-00000000000a"
	person := "0192f00d-0000-7000-8000-0000000000aa"
	bucket := BucketOf(person)
	now := func() time.Time { return time.Unix(1_700_000_000, 0).UTC() }
	for _, tc := range []struct {
		op      OpKind
		subject Subject
		scope   ScopeSet
	}{
		{OpUpdate, PersonSubject(person), PeopleScope(person)},
		{OpStatus, PersonSubject(person), PeopleScope(person)},
		{OpClose, SessionSubject("0192f00d-0000-7000-8000-0000000000bb"),
			PeopleScope(person)},
		{OpRemove, DirectorySubject(), PeopleScope(person)},
		{OpInvalidate, InvalidationSubject(), RootScope()},
		{OpEviction, EvictionSubject("node-z"), RootScope()},
		{OpSweep, SweepSubject(bucket), BucketScope(bucket)},
	} {
		through := &Writer{Actor: "ana.admin", ActorKind: iam.KindPerson,
			OperatorID: via, Now: now}
		rec, err := through.record(tc.subject, tc.op, person, tc.scope, nil, "")
		if err != nil {
			t.Fatalf("%s: build the record: %v", tc.op, err)
		}
		if rec.OperatorID != via {
			t.Errorf("%s through a token carries operator %q, want %q",
				tc.op, rec.OperatorID, via)
		}
		if _, err := Encode(rec); err != nil {
			t.Errorf("%s through a token does not encode: %v", tc.op, err)
		}

		own := &Writer{Actor: "node-a", ActorKind: iam.KindEngine, Now: now}
		rec, err = own.record(tc.subject, tc.op, person, tc.scope, nil, "")
		if err != nil {
			t.Fatalf("%s: build the node's record: %v", tc.op, err)
		}
		if rec.OperatorID != "" {
			t.Errorf("the node's own %s carries operator %q, want none",
				tc.op, rec.OperatorID)
		}
	}
}
