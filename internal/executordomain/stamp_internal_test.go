package executordomain

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RECORD ALWAYS STATES THE FIELDS IT CARRIES, whatever it states already: a
// build that reads no such field retains only a record that names it, and would
// apply this one short, so its rows would differ from this build's. A record
// every build must read is refused with a versioned field, stated or not.
//
// Mutation: keep what a record states as it came, or pass every record to
// [statelog.RecordFields.Stamp] as one some build may retain, and a case is red.
func TestARecordStatesEveryFieldItCarries(t *testing.T) {
	t.Parallel()
	record := func(needs []string, subject Subject, op OpKind, mutation string) MutationRecord {
		return MutationRecord{
			RecordEnvelope: RecordEnvelope{Needs: needs, OpID: statelog.NewOpID(monday, "stamp"), Subject: subject,
				Op: op, CreatedAt: monday, Gen: 1, Writer: "node-a", Scope: ScopeSet{Subject: true}},
			Mutation: json.RawMessage(mutation), Actor: "executor", ActorKind: iam.ActorSystem,
		}
	}
	const servedField, newer = "End.Served", "End.SomethingNewer"
	end := ConversationSubject(servedSeat, servedChat, newTurn())
	for name, tc := range map[string]struct{ states, want []string }{
		"stating nothing":               {nil, []string{servedField}},
		"stating it":                    {[]string{servedField}, []string{servedField}},
		"stating a newer build's field": {[]string{newer}, []string{servedField, newer}},
	} {
		body, err := Encode(record(tc.states, end, OpEnd, `{"v":1,"served":["ticket:42"]}`))
		if err != nil {
			t.Fatalf("an end that names what it served, %s: %v", name, err)
		}
		env, err := DecodeEnvelope(body)
		if err != nil {
			t.Fatalf("decode the envelope: %v", err)
		}
		if !slices.Equal(env.Needs, tc.want) {
			t.Errorf("an end that names what it served, %s, went out stating %q, want %q", name, env.Needs, tc.want)
		}
	}

	for name, states := range map[string][]string{
		"carrying a versioned field":                nil,
		"carrying a versioned field and stating it": {fieldHarnessExecutable},
	} {
		_, err := Encode(record(states, GenerationSubject(2), OpGeneration, `{"v":1,"put":[{"executable":true}]}`))
		if err == nil || !strings.Contains(err.Error(), "readable by every build") ||
			!strings.Contains(err.Error(), fieldHarnessExecutable) {
			t.Errorf("a generation %s encoded: %v", name, err)
		}
	}
}
