package executordomain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RECORD SET BELOW THE VERSION THAT READS IT IS REFUSED, naming the field:
// the applier reads what a record carries without asking its version, so an end
// published at 4 with the conversations it served would have its rows written
// here and not on a node that reads 4. A record every build must read is refused
// with a versioned field at any version.
//
// Mutation: return the bytes in either refusing arm of [Encode] and its cases
// encode, red.
func TestARecordSetBelowWhatItCarriesIsRefused(t *testing.T) {
	t.Parallel()
	record := func(v int, subject Subject, op OpKind, scope ScopeSet, mutation string) MutationRecord {
		return MutationRecord{
			RecordEnvelope: RecordEnvelope{V: v, OpID: statelog.NewOpID(monday, "stamp"), Subject: subject, Op: op,
				CreatedAt: monday, Gen: 1, Writer: "node-a", Scope: scope},
			Mutation: json.RawMessage(mutation), Actor: "executor", ActorKind: iam.ActorSystem,
		}
	}
	end := ConversationSubject(servedSeat, servedChat, newTurn())
	const served, novel = `{"v":1,"served":["ticket:42"]}`, `{"v":1,"put":[{"executable":true}]}`
	for name, tc := range map[string]struct {
		rec  MutationRecord
		says []string
	}{
		"an end at 4 that names what it served": {
			record(servedVersion-1, end, OpEnd, ScopeSet{Subject: true}, served),
			[]string{"stamped version 4", "End.Served"}},
		"a generation carrying a versioned field": {
			record(baseRecordVersion, GenerationSubject(2), OpGeneration, ScopeSet{Subject: true}, novel),
			[]string{"every build for ever", "HarnessFiles.Put.Executable"}},
		"a generation at the version that reads the field": {
			record(RecordVersion, GenerationSubject(2), OpGeneration, ScopeSet{Subject: true}, novel),
			[]string{"every build for ever", "HarnessFiles.Put.Executable"}},
	} {
		_, err := Encode(tc.rec)
		if err == nil {
			t.Errorf("%s encoded", name)
			continue
		}
		for _, want := range tc.says {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q does not say %q", name, err, want)
			}
		}
	}

	// THE CONTROL: the same end at the version that reads it, and unset.
	for _, v := range []int{servedVersion, 0} {
		body, err := Encode(record(v, end, OpEnd, ScopeSet{Subject: true}, served))
		if err != nil {
			t.Fatalf("an end set at %d that names what it served: %v", v, err)
		}
		env, err := DecodeEnvelope(body)
		if err != nil {
			t.Fatalf("decode the envelope: %v", err)
		}
		if env.V != servedVersion {
			t.Errorf("an end set at %d went out at %d, want %d", v, env.V, servedVersion)
		}
	}
}
