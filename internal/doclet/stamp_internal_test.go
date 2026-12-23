package doclet

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// novelFields stands in for a field a later build adds to a pages record, so
// the stamping rule can be exercised on a field the production table does not
// name.
var novelFields = statelog.RecordFields{
	{Name: "PagePatch.Novel", Op: string(OpPatch), Path: []string{"mutation", "novel"}},
}

func stampRecord(op OpKind, mutation string, stated ...string) MutationRecord {
	return MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Needs: stated, OpID: "op-stamp", Subject: Subject{Kind: KindPage, ID: "stamp"},
			Op: op, CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Scope: ScopeSet{Subject: true, Container: "SUITE"},
		},
		Mutation: []byte(mutation), Actor: "ana", ActorKind: AuthorAgent,
	}
}

func needsOf(t *testing.T, body []byte) []string {
	t.Helper()
	env, err := DecodeEnvelope(body)
	if err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	return env.Needs
}

// THE PAGES DOMAIN NAMES WHAT A RECORD CARRIES, ON THE FRAMEWORK'S RULE: every
// versioned field it carries and no other, whatever its writer left unstated,
// and nothing on a record in the base format. A name already stated is kept, as
// a relay keeps its writer's, so encoding a record again never understates it.
//
// Mutation: encode without the table's names, or drop the stated ones.
func TestAPagesRecordNamesExactlyTheVersionedFieldsItCarries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op       OpKind
		mutation string
		stated   []string
		want     []string
	}{
		"a patch carrying nothing new":           {OpPatch, `{"body":"x"}`, nil, nil},
		"a patch carrying the new field":         {OpPatch, `{"novel":0}`, nil, []string{"PagePatch.Novel"}},
		"another op carrying the same key":       {OpCreate, `{"novel":0}`, nil, nil},
		"a patch whose new field is set to null": {OpPatch, `{"novel":null}`, nil, nil},
		"a patch stating a field and carrying another": {OpPatch, `{"novel":1}`, []string{"suite.Unread"},
			[]string{"PagePatch.Novel", "suite.Unread"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := encodeWith(stampRecord(tc.op, tc.mutation, tc.stated...), novelFields)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got := needsOf(t, body); !slices.Equal(got, tc.want) {
				t.Fatalf("the record needs %q, want %q", got, tc.want)
			}
		})
	}

	body, err := Encode(stampRecord(OpPatch, `{"body":"x"}`))
	if err != nil {
		t.Fatalf("the production encoder: %v", err)
	}
	if got := needsOf(t, body); len(got) != 0 {
		t.Fatalf("the production encoder says a base-format record needs %q", got)
	}
}

// A RECORD EVERY BUILD MUST READ NEVER CARRIES A VERSIONED FIELD — a gate, the
// read index's barrier, the trim's trimmed record and a reanchor's generation,
// carried or stated.
//
// Each is what an older node cannot afford to hold back: a deferred gate
// licenses every record it was meant to drop, a retained barrier is a deferral
// row per linearizable read, a retained trimmed record keeps every anchor it
// names, and a retained generation is a transition that node never makes. So a
// field one of them would need is refused at the encoder.
func TestARecordEveryBuildReadsRefusesAVersionedField(t *testing.T) {
	t.Parallel()
	everyOp := statelog.RecordFields{
		{Name: "Anything.Novel", Path: []string{"mutation", "novel"}},
	}
	for name, rec := range map[string]MutationRecord{
		"an eviction": {RecordEnvelope: RecordEnvelope{
			Subject: EvictionSubject("node-b"), Op: OpEviction}},
		"a purge": {RecordEnvelope: RecordEnvelope{
			Subject: PageSubject("stamp"), Op: OpPurge}},
		"a barrier": {RecordEnvelope: RecordEnvelope{
			Subject: BarrierSubject(), Op: OpBarrier}},
		"a trimmed record": {RecordEnvelope: RecordEnvelope{
			Subject: Subject{Kind: KindTrimmed, ID: "1.2"}, Op: OpTrimmed}},
		"a generation": {RecordEnvelope: RecordEnvelope{
			Subject: GenerationSubject(2), Op: OpGeneration}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec.OpID = "op-gate"
			rec.Scope = ScopeSet{Subject: true}
			rec.Mutation = []byte(`{"novel":1}`)
			_, err := encodeWith(rec, everyOp)
			if err == nil || !strings.Contains(err.Error(), "Anything.Novel") {
				t.Fatalf("%s carrying a versioned field encoded: %v", name, err)
			}
			// STATING THE FIELD WITHOUT CARRYING IT IS NO WAY ROUND IT.
			rec.Mutation, rec.Needs = []byte(`{}`), []string{"Anything.Novel"}
			if _, err := encodeWith(rec, everyOp); err == nil {
				t.Fatalf("%s stating it needs a versioned field encoded", name)
			}
			// AND CARRYING NOTHING NEW, it encodes and needs nothing.
			rec.Needs = nil
			body, err := encodeWith(rec, everyOp)
			if err != nil {
				t.Fatalf("%s carrying nothing new: %v", name, err)
			}
			if got := needsOf(t, body); len(got) != 0 {
				t.Fatalf("%s carrying nothing new needs %q, want nothing", name, got)
			}
		})
	}
}
