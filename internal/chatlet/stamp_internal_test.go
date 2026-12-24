package chatlet

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// novelFields stands in for a field a later build adds to a chat record, so
// the stamping rule can be exercised on a field the production table does not
// name.
var novelFields = statelog.RecordFields{
	{Name: "MessagePost.Novel", Op: string(OpPost), Path: []string{"mutation", "novel"}},
}

func stampRecord(op OpKind, mutation string, stated ...string) MutationRecord {
	return MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Needs: stated, OpID: "op-stamp", Subject: MessageSubject("room-stamp"),
			Op: op, CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Scope: ScopeSet{Subject: true},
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

// CHAT NAMES WHAT A RECORD CARRIES, ON THE FRAMEWORK'S RULE: every
// versioned field it carries and no other, whatever its writer left unstated,
// and nothing on a record in the base format. A name already stated is kept, as
// a relay keeps its writer's, so encoding a record again never understates it.
//
// Mutation: encode without the table's names, or drop the stated ones.
func TestAChatRecordNamesExactlyTheVersionedFieldsItCarries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op       OpKind
		mutation string
		stated   []string
		want     []string
	}{
		"a post carrying nothing new":           {OpPost, `{"body":"x"}`, nil, nil},
		"a post carrying the new field":         {OpPost, `{"novel":0}`, nil, []string{"MessagePost.Novel"}},
		"another op carrying the same key":      {OpEdit, `{"novel":0}`, nil, nil},
		"a post whose new field is set to null": {OpPost, `{"novel":null}`, nil, nil},
		"a post stating a field and carrying another": {OpPost, `{"novel":1}`, []string{"suite.Unread"},
			[]string{"MessagePost.Novel", "suite.Unread"}},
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

	body, err := Encode(stampRecord(OpPost, `{"body":"x"}`))
	if err != nil {
		t.Fatalf("the production encoder: %v", err)
	}
	if got := needsOf(t, body); len(got) != 0 {
		t.Fatalf("the production encoder says a base-format record needs %q", got)
	}
}

// A RECORD EVERY BUILD MUST READ NEVER CARRIES A VERSIONED FIELD — a gate, the
// read index's barrier and a reanchor's generation, carried or stated.
//
// CHAT HAS THREE GATES, and two of them are by their OP on an ordinary room:
// the erase and the prune. Both delete rows, so an older node that deferred one
// would go on serving what every other node destroyed, with no inverse that
// repairs it. A field either would need is refused at the encoder.
func TestARecordEveryBuildReadsRefusesAVersionedField(t *testing.T) {
	t.Parallel()
	everyOp := statelog.RecordFields{
		{Name: "Anything.Novel", Path: []string{"mutation", "novel"}},
	}
	for name, rec := range map[string]MutationRecord{
		"an eviction": {RecordEnvelope: RecordEnvelope{
			Subject: EvictionSubject("node-b"), Op: OpEviction}},
		"an erase": {RecordEnvelope: RecordEnvelope{
			Subject: ChannelSubject("room-stamp"), Op: OpErase}},
		"a prune": {RecordEnvelope: RecordEnvelope{
			Subject: ChannelSubject("room-stamp"), Op: OpPrune}},
		"a barrier": {RecordEnvelope: RecordEnvelope{
			Subject: BarrierSubject(), Op: OpBarrier}},
		"a trimmed record": {RecordEnvelope: RecordEnvelope{
			Subject: Subject{Kind: KindTrimmed, ID: "1.2"},
			Op:      OpTrimmed}},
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

// THE BARRIER AND THE GENERATION NEED NOTHING OF A READER, because what an older
// node does with one it cannot read is retain it — a deferral row per
// linearizable read, or a transition it never makes.
func TestTheBarrierAndTheGenerationNeedNothingOfAReader(t *testing.T) {
	t.Parallel()
	barrier, err := EncodeBarrier(statelog.Envelope{Kind: statelog.BarrierKind, Gen: 3})
	if err != nil {
		t.Fatalf("encode a barrier: %v", err)
	}
	if got := needsOf(t, barrier); len(got) != 0 {
		t.Errorf("a barrier needs %q, want nothing", got)
	}
	generation, ok, err := GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: 2, By: "tok-1", Writer: "node-a",
		At:     time.Unix(1_700_000_000, 0).UTC(),
		Inputs: statelog.ReanchorInputs{StreamCreatedAt: time.Unix(1_700_000_000, 0).UTC()},
	})
	if err != nil || !ok {
		t.Fatalf("encode a generation: %v (kept: %v)", err, ok)
	}
	if got := needsOf(t, generation.Payload); len(got) != 0 {
		t.Errorf("a generation needs %q, want nothing", got)
	}
	env, err := (Domain{}).Envelope(generation.Payload)
	if err != nil {
		t.Fatalf("the generation's envelope: %v", err)
	}
	if env.Writer != "node-a" || env.Gen != 2 || env.OpID != generation.OpID {
		t.Errorf("the generation's envelope carries writer %q, gen %d, op %q — "+
			"it opens the generation it names, and the eviction gate reads "+
			"the node that wrote it", env.Writer, env.Gen, env.OpID)
	}
}
