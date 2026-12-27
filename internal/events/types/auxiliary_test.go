package types

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

// AN AUXILIARY RECORD CARRIES NO `failed` KEY, and its type is not a failure.
//
// The store promotes a top-level `failed: true` into the tag the turn list
// marks a whole turn failed by, and the live projection derives a turn's
// failure from the same key — so a record of spend that carried one would
// paint a turn red because a model call beside it timed out. Failure travels as a
// COUNT, which no reader takes for the turn's outcome.
func TestAnAuxiliaryRecordCarriesNoFailureMark(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(filled(AuxiliarySpend{}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("remap: %v", err)
	}
	if _, present := keys["failed"]; present {
		t.Fatal("auxiliary_spend carries a `failed` key, which marks the turn it " +
			"names failed in the turn list and the live view")
	}
	if Failed(AuxiliarySpend{}.EventType(), false, false) {
		t.Fatal("auxiliary_spend is in the failure set, which marks every turn it names failed")
	}
}

// EVERY PURPOSE AND STAGE THIS BUILD PUBLISHES IS ONE IT KNOWS, every purpose there is a
// name for is published, since the ledger refuses the spend of one that is not, and an
// unknown one off the wire is a value rather than a match.
//
// Mutation: leave one out of auxPurposes.
func TestAuxiliaryPurposesAndStagesAreClosedSets(t *testing.T) {
	t.Parallel()
	for _, p := range AuxPurposes() {
		if !p.Valid() {
			t.Errorf("purpose %q is published and not valid", p)
		}
	}
	if named := namedPurposes(t); !slices.Equal(named, slices.Sorted(slices.Values(AuxPurposes()))) {
		t.Errorf("the purposes there is a name for are %q, and this build publishes %q", named, AuxPurposes())
	}
	for _, s := range AuxStages {
		if !s.Valid() {
			t.Errorf("stage %q is published and not valid", s)
		}
	}
	for _, unknown := range []AuxPurpose{"", "condense_thread", "a_later_worker"} {
		if unknown.Valid() {
			t.Errorf("purpose %q reads as valid", unknown)
		}
	}
	for _, unknown := range []AuxStage{"", "a_later_stage"} {
		if unknown.Valid() {
			t.Errorf("stage %q reads as valid", unknown)
		}
	}
}

// THE SUMMARY SAYS WHAT WAS SPENT, ON WHAT, IN HOW MANY CALLS, and a person's
// spend leads with the person rather than with nobody.
func TestAnAuxiliarySummaryNamesTheSpendAndWhoItWasFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rec  AuxiliarySpend
		want string
	}{{
		name: "a seat's",
		rec: AuxiliarySpend{RoleName: "Dev", Purpose: AuxIntake, Calls: 1,
			TotalTokens: 420, Model: "claude-haiku-4-5"},
		want: "Dev spent 420 tokens on intake (1 call, claude-haiku-4-5)",
	}, {
		name: "a person's, with a failed call",
		rec: AuxiliarySpend{ActorSeat: "alice", Purpose: AuxAssistantTitle, Calls: 3,
			FailedCalls: 1, TotalTokens: 9000, ProviderKey: "cheap"},
		want: "alice spent 9000 tokens on assistant title (3 calls, 1 failed, cheap)",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actor := tc.rec.Actor()
			if actor == "" {
				actor = tc.rec.Role()
			}
			if got := tc.rec.SummaryFor(actor); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// namedPurposes is every purpose auxiliary.go has a constant for, sorted.
func namedPurposes(t *testing.T) []AuxPurpose {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "auxiliary.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []AuxPurpose
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if of, typed := spec.Type.(*ast.Ident); !typed || of.Name != "AuxPurpose" {
			return false
		}
		for _, value := range spec.Values {
			literal, ok := value.(*ast.BasicLit)
			if !ok {
				t.Fatalf("a purpose is named by %T, want its text", value)
			}
			name, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, AuxPurpose(name))
		}
		return false
	})
	slices.Sort(out)
	return out
}
