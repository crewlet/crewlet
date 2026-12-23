package gitlet

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// novelFields stands in for a field a later build adds to a code record, so
// the stamping rule runs on a field the production table does not name, under
// a table this test holds still whatever rows the production one gains.
var novelFields = statelog.RecordFields{
	{Name: "PushBatch.Novel", Op: string(OpPush), Path: []string{"mutation", "novel"}},
}

func stampRecord(op OpKind, mutation string) MutationRecord {
	return MutationRecord{
		RecordEnvelope: RecordEnvelope{
			OpID: "op-stamp", Subject: RepoSubject("stamp"),
			Op: op, CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Scope: Scope{RepoPath("stamp")},
		},
		Mutation: []byte(mutation), Actor: "node-a", ActorKind: ActorSystem,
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

// A CODE RECORD NAMES EXACTLY THE VERSIONED FIELDS IT CARRIES, the tracker's
// rule, through the production encoder as under a stand-in table: nothing where
// it carries none, and what a record already states is kept beside them. A new
// op is its own versioned field, so a viewed record and a viewed key's name
// theirs.
//
// Mutation: drop either op's versionedFields row and its record names nothing,
// red.
func TestACodeRecordNamesExactlyTheVersionedFieldsItCarries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op       OpKind
		mutation string
		want     []string
	}{
		"a push carrying nothing new":           {OpPush, `{"repo_id":"stamp"}`, nil},
		"a push carrying the new field":         {OpPush, `{"novel":0}`, []string{"PushBatch.Novel"}},
		"another op carrying the same key":      {OpSettings, `{"novel":0}`, nil},
		"a push whose new field is set to null": {OpPush, `{"novel":null}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := encodeWith(stampRecord(tc.op, tc.mutation), novelFields)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got := needsOf(t, body); !slices.Equal(got, tc.want) {
				t.Fatalf("needs %v, want %v", got, tc.want)
			}
		})
	}
	relayed := stampRecord(OpPush, `{"novel":1}`)
	relayed.Needs = []string{"A.Later"}
	body, err := encodeWith(relayed, novelFields)
	if err != nil {
		t.Fatalf("encode a record stating what it needs: %v", err)
	}
	if got, want := needsOf(t, body), []string{"A.Later", "PushBatch.Novel"}; !slices.Equal(got, want) {
		t.Fatalf("a push stating A.Later and carrying the new field needs %v, want %v", got, want)
	}
	versioned := map[OpKind]string{OpViewed: "RecordEnvelope.Op viewed", OpViewedKey: "RecordEnvelope.Op viewed_key",
		OpCommentEdit: "RecordEnvelope.Op comment_edit", OpCommentDelete: "RecordEnvelope.Op comment_delete"}
	for _, op := range OpKinds {
		body, err := Encode(stampRecord(op, `{}`))
		if err != nil {
			t.Fatalf("the production encoder on a %s: %v", op, err)
		}
		var want []string
		if field, isNew := versioned[op]; isNew {
			want = []string{field}
		}
		if got := needsOf(t, body); !slices.Equal(got, want) {
			t.Fatalf("the production encoder says a %s needs %v, want %v: a new op is its own versioned field, "+
				"and a record that carries nothing new is read by every build", op, got, want)
		}
	}
}

// A RECORD EVERY BUILD MUST READ NEVER CARRIES A VERSIONED FIELD — a gate (an
// eviction, a purge, the activation fence), the read index's barrier, the
// trimmed record and a reanchor's generation. An older node cannot afford to
// hold one back, so a field one would need is refused at the encoder, carried
// or only stated.
func TestARecordEveryBuildReadsRefusesAVersionedField(t *testing.T) {
	t.Parallel()
	everyOp := statelog.RecordFields{
		{Name: "Anything.Novel", Path: []string{"mutation", "novel"}},
	}
	for name, rec := range map[string]MutationRecord{
		"an eviction": {RecordEnvelope: RecordEnvelope{
			Subject: EvictionSubject("node-b"), Op: OpEviction}},
		"a purge": {RecordEnvelope: RecordEnvelope{
			Subject: RepoSubject("stamp"), Op: OpPurge}},
		"the activation fence": {RecordEnvelope: RecordEnvelope{
			Subject: CompanySubject(), Op: OpActivate}},
		"a barrier": {RecordEnvelope: RecordEnvelope{
			Subject: BarrierSubject(), Op: OpBarrier}},
		"a trimmed record": {RecordEnvelope: RecordEnvelope{
			Subject: Subject{Kind: KindTrimmed, ID: "1.2"}, Op: OpTrimmed}},
		"a generation": {RecordEnvelope: RecordEnvelope{
			Subject: GenerationSubject(2), Op: OpGeneration}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec.OpID = "op-every-build"
			rec.Scope = Scope{DomainPath()}
			rec.Mutation = []byte(`{"novel":1}`)
			_, err := encodeWith(rec, everyOp)
			if err == nil || !strings.Contains(err.Error(), "Anything.Novel") {
				t.Fatalf("%s carrying a versioned field encoded: %v", name, err)
			}
			// STATED AND NOT CARRIED, it is refused the same.
			rec.Needs, rec.Mutation = []string{"Anything.Novel"}, []byte(`{}`)
			if _, err := encodeWith(rec, everyOp); err == nil || !strings.Contains(err.Error(), "Anything.Novel") {
				t.Fatalf("%s stating a versioned field encoded: %v", name, err)
			}
			// AND CARRYING NOTHING NEW, it encodes needing nothing.
			rec.Needs = nil
			body, err := encodeWith(rec, everyOp)
			if err != nil {
				t.Fatalf("%s carrying nothing new: %v", name, err)
			}
			if got := needsOf(t, body); len(got) != 0 {
				t.Fatalf("%s carrying nothing new needs %v, want nothing", name, got)
			}
		})
	}
}
