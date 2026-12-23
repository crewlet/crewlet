package worklet

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// novelFields is a field table with one row, standing in for a field a later
// build adds: the stamping rule is pinned over a table the test controls,
// independent of whichever rows the production table holds today.
var novelFields = statelog.RecordFields{
	{Name: "Comment.Novel", Op: string(OpPatch), Path: []string{"mutation", "comment", "novel"}},
}

func stampRecord(t *testing.T, op OpKind, needs []string, mutation any) MutationRecord {
	t.Helper()
	body, err := json.Marshal(mutation)
	if err != nil {
		t.Fatalf("marshal the mutation: %v", err)
	}
	return MutationRecord{
		RecordEnvelope: RecordEnvelope{
			Needs: needs, OpID: "op-stamp", Subject: Subject{Kind: KindTask, ID: "stamp"},
			Op: op, CreatedAt: time.Unix(1_700_000_000, 0).UTC(),
			Scope: ScopeSet{Subject: true},
		},
		Mutation: body, Actor: "ana", ActorKind: AuthorAgent,
	}
}

// statedNeeds is the fields an encoded record names.
func statedNeeds(t *testing.T, body []byte) []string {
	t.Helper()
	env, err := DecodeEnvelope(body)
	if err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	return env.Needs
}

// A RECORD WITHOUT A NEW FIELD NAMES NONE, whatever the build reads: named and
// not carried, a field would have every node on an older build retain the
// record, with everything its scope met, for the length of an upgrade.
func TestARecordWithoutANewFieldNamesNone(t *testing.T) {
	t.Parallel()
	for name, mutation := range map[string]any{
		"a patch that sets no new field": map[string]any{"comment": map[string]any{"body": "hi"}},
		"a new field's key set to null":  map[string]any{"comment": map[string]any{"novel": nil}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := stampRecord(t, OpPatch, nil, mutation).encodeWith(novelFields)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if got := statedNeeds(t, body); len(got) != 0 {
				t.Fatalf("the record names %q and carries none — an older build retains it "+
					"for nothing", got)
			}
		})
	}
	// And the production encoder, over the production table.
	body, err := stampRecord(t, OpPatch, nil, map[string]any{"title": "x"}).Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if got := statedNeeds(t, body); len(got) != 0 {
		t.Fatalf("the production encoder named %q, want nothing", got)
	}
}

// A RECORD CARRYING A NEW FIELD NAMES IT, so a build that predates the field
// retains it rather than applying it with the field dropped — and a record
// carrying the same key under ANOTHER op does not, since the row is scoped to
// the payload it was written for.
func TestARecordCarryingANewFieldNamesIt(t *testing.T) {
	t.Parallel()
	carrying := map[string]any{"comment": map[string]any{"novel": false}}
	body, err := stampRecord(t, OpPatch, nil, carrying).encodeWith(novelFields)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	env, err := Domain{}.Envelope(body)
	if err != nil {
		t.Fatalf("envelope: %v", err)
	}
	// THE PRODUCTION TABLE is the older build here: it has no such row.
	if got := (Domain{}).RecordFields().Unread(env.Needs); !slices.Equal(got, []string{"Comment.Novel"}) {
		t.Fatalf("a build without Comment.Novel finds %q unread in the record carrying it — it "+
			"would decode the record and drop the field", got)
	}

	body, err = stampRecord(t, OpCreate, nil, carrying).encodeWith(novelFields)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if got := statedNeeds(t, body); len(got) != 0 {
		t.Fatalf("a create carrying the patch field's key names %q, want nothing — the row is "+
			"scoped to the op it names", got)
	}
}

// A RECORD EVERY BUILD MUST READ MAY CARRY OR STATE NO VERSIONED FIELD: a gate,
// the barrier, a trimmed record and a reanchor's generation, each of which an
// older node would halt at, defer or retain.
func TestARecordEveryBuildMustReadNamesNoField(t *testing.T) {
	t.Parallel()
	fields := statelog.RecordFields{{Name: "Everywhere.Novel",
		Path: []string{"mutation", "comment", "novel"}}}
	carrying := map[string]any{"comment": map[string]any{"novel": "yes"}}
	plain := map[string]any{"comment": map[string]any{"body": "hi"}}
	for name, op := range map[string]OpKind{
		"a purge": OpPurge, "the barrier": OpBarrier, "a trimmed record": OpTrimmed,
		"a generation": OpGeneration,
	} {
		for how, record := range map[string]MutationRecord{
			"carrying": stampRecord(t, op, nil, carrying),
			"stating":  stampRecord(t, op, []string{"Everywhere.Novel"}, plain),
		} {
			_, err := record.encodeWith(fields)
			if err == nil || !strings.Contains(err.Error(), "readable by every build") ||
				!strings.Contains(err.Error(), "Everywhere.Novel") {
				t.Errorf("%s %s a versioned field encoded: %v", name, how, err)
			}
		}
		// AND THE SAME RECORD CARRYING NOTHING NEWER ENCODES, naming nothing.
		body, err := stampRecord(t, op, nil, plain).encodeWith(fields)
		if err != nil {
			t.Fatalf("%s carrying no versioned field: %v", name, err)
		}
		if got := statedNeeds(t, body); len(got) != 0 {
			t.Errorf("%s names %q, want nothing", name, got)
		}
	}
}

// A RELAY KEEPS WHAT ITS WRITER STATED beside what this build finds carried: a
// field this build does not know is one only the statement says is there.
func TestARelayedRecordKeepsTheFieldsItsWriterNamed(t *testing.T) {
	t.Parallel()
	carrying := map[string]any{"comment": map[string]any{"novel": "yes"}}
	body, err := stampRecord(t, OpPatch, []string{"Later.Field"}, carrying).encodeWith(novelFields)
	if err != nil {
		t.Fatalf("encode a relayed record: %v", err)
	}
	if got := statedNeeds(t, body); !slices.Equal(got, []string{"Comment.Novel", "Later.Field"}) {
		t.Fatalf("a relayed record names %q, want its writer's field and the one it carries", got)
	}
}
