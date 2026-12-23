package doclet_test

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/jsonwhole"
)

// AN AGENT'S WRITE THAT WAKES SOMEBODY CARRIES WHOM IT WAS WRITTEN FOR, AND
// NOTHING ELSE DOES (ADR-0109). An agent's comment asking bob, made in a turn
// ada woke, records that the turn worked for ada and names the field that carries
// it, so an older build retains it rather than waking bob for the agent. A
// quiet rename, or a comment in a turn nobody woke, carries nobody and
// does not name the field. THE TYPE REFUSES THE ACTOR THAT FORGOT: an agent
// stating nobody it writes for writes nothing, nor does a person with a carrier.
//
// Mutation: leave the carrier off the record, and ada's comment carries nobody;
// keep it on a record that wakes nobody, and the quiet rename carries ada; drop
// the refusal in recordedFor, and the unstated agent's comment lands.
func TestAnAgentsPageWriteThatWakesSomebodyCarriesWhomItWasWrittenFor(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	page := r.write(author("jane"), doclet.NewPage{Title: "Runbook", Body: "prose"})
	forAda := agent("dev")
	forAda.WrittenFor = types.ForTurn(ada)
	mention := doclet.NewComment{Body: "@bob is this current?", Mentions: []string{"bob"}, Asks: ptr(true)}

	if _, _, err := r.store.Comment(t.Context(), forAda, page.Page.ID, mention); err != nil {
		t.Fatalf("dev comments for ada: %v", err)
	}
	expect := func(what string, want *types.WorkingFor, needs ...string) {
		t.Helper()
		record, err := doclet.Decode(r.lastRecord())
		if err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		if !reflect.DeepEqual(record.WorkingFor, want) || !slices.Equal(record.Needs, needs) {
			t.Errorf("%s is recorded written for %+v needing %q, want %+v needing %q",
				what, record.WorkingFor, record.Needs, want, needs)
		}
	}
	expect("the comment made for ada", ada, "CommentPatch.Asks", "MutationRecord.WorkingFor", "Notify.Asks")

	if _, err := r.store.Rename(t.Context(), forAda, page.Page.ID, "Runbook, current", true); err != nil {
		t.Fatalf("dev renames quietly: %v", err)
	}
	expect("the quiet rename", nil)

	if _, _, err := r.store.Comment(t.Context(), agent("dev"), page.Page.ID, mention); err != nil {
		t.Fatalf("dev comments in a turn nobody woke: %v", err)
	}
	expect("the comment of a turn nobody woke", nil, "CommentPatch.Asks", "Notify.Asks")

	unstated := agent("dev")
	unstated.WrittenFor = types.WrittenFor{}
	handed := author("jane")
	handed.WrittenFor = types.ForTurn(ada)
	for name, c := range map[string]struct {
		actor doclet.Actor
		cause error
	}{
		"an agent that states nobody": {unstated, types.ErrWrittenForUnstated},
		"a person handed a carrier":   {handed, types.ErrWrittenForNotAnAgents},
	} {
		if _, _, err := r.store.Comment(t.Context(), c.actor, page.Page.ID, mention); !errors.Is(err, c.cause) {
			t.Errorf("%s comments: %v, want refused for %v", name, err, c.cause)
		}
	}

	// AN ACTOR THAT CROSSED THE WIRE carrying nobody is stated: the node
	// that built it decided, and an older node sends exactly this.
	var crossed doclet.Actor
	if err := json.Unmarshal([]byte(`{"Handle":"dev","Kind":"agent"}`), &crossed); err != nil {
		t.Fatalf("decode an actor: %v", err)
	}
	if _, _, err := r.store.Comment(t.Context(), crossed, page.Page.ID, mention); err != nil {
		t.Errorf("an agent's comment that crossed the wire carrying nobody was refused: %v", err)
	}
}

// A PAGE ACTOR CROSSES THE WIRE AS IT WAS STATED (ADR-0109), under the rule of
// the arguments it crosses in (crewlet#910). Through the estate's encoder every
// zero field is left off, so an actor stated for nobody goes out without the
// key, as a build without the field sends it. Through its decoder it arrives
// stated, so an older node's actor arrives as stated nobody, and an undeclared
// member, in the actor or its carrier, is refused where it is rather than
// dropped below where the rule can see. (internal/estate holds that no node
// asks a write whose actor may write nothing.)
//
// Mutation: give the actor an UnmarshalJSON over encoding/json in place of its
// UnmarshalJSONFrom, and the member inside it is dropped; state the actor only
// where a carrier arrives, and the older node's actor arrives stating nothing.
func TestAPageActorCrossesTheWireAsItWasStated(t *testing.T) {
	t.Parallel()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	wire := jsonv2.OmitZeroStructFields(true)
	for name, c := range map[string]struct {
		writtenFor types.WrittenFor
		want       string
	}{
		"an agent stated for nobody": {types.ForTurn(nil), `{"Handle":"dev","Kind":"agent"}`},
		"an agent stated for ada": {types.ForTurn(ada),
			`{"Handle":"dev","Kind":"agent","WrittenFor":{"kind":"seat","seat":"ada"}}`},
	} {
		got, err := jsonv2.Marshal(doclet.Actor{Handle: "dev", Kind: doclet.AuthorAgent,
			WrittenFor: c.writtenFor}, wire)
		var back doclet.Actor
		if err == nil {
			err = jsonv2.Unmarshal(got, &back, jsonwhole.Rule)
		}
		if err != nil || string(got) != c.want || !back.WrittenFor.Stated() ||
			!reflect.DeepEqual(back.WrittenFor.Carrier(), c.writtenFor.Carrier()) {
			t.Errorf("%s goes out as %s and arrives written for %+v, stated %v (%v), want %s, stated",
				name, got, back.WrittenFor.Carrier(), back.WrittenFor.Stated(), err, c.want)
		}
	}

	var older doclet.Actor
	if err := jsonv2.Unmarshal([]byte(`{"Handle":"dev","Kind":"agent"}`), &older,
		jsonwhole.Rule); err != nil || !older.WrittenFor.Stated() ||
		older.WrittenFor.Carrier() != nil {
		t.Errorf("an older node's actor arrives written for %+v, stated %v (%v), want nobody, stated",
			older.WrittenFor.Carrier(), older.WrittenFor.Stated(), err)
	}

	for _, c := range []struct{ raw, at string }{
		{`{"Actor":{"Handle":"dev","Kind":"agent","Later":1}}`, "/Actor/Later"},
		{`{"Actor":{"Handle":"dev","Kind":"agent","WrittenFor":{"kind":"seat","seat":"ada","later":1}}}`,
			"/Actor/WrittenFor/later"},
	} {
		var args struct{ Actor doclet.Actor }
		err := jsonv2.Unmarshal([]byte(c.raw), &args, jsonwhole.Rule)
		var semantic *jsonv2.SemanticError
		if !errors.As(err, &semantic) || !errors.Is(err, jsonv2.ErrUnknownName) ||
			string(semantic.JSONPointer) != c.at {
			t.Errorf("%s decoded as %v, want it refused at %s", c.raw, err, c.at)
		}
	}
}

// A PAGE WRITE CARRIES WHOM IT WAS WRITTEN FOR WHERE IT MAY WAKE AN AGENT, AND
// NOWHERE ELSE (ADR-0109), as its decide proves from the record's own Notify.
// A page an agent creates in a container offers the container's lead, whom
// only the parser's chart names, so it always carries, however few watch it.
// An agent's comment that asks nothing wakes only the askers its thread
// awaits: with none it carries nothing and names no carrier,
// however many people watch the page, and as a reply to an agent's open ask
// it carries.
//
// Mutation: drop the arm for a change that offers the lead, and the page
// carries nobody; carry on every Notify, and the comment that asks nothing
// carries ada.
func TestAPageWriteCarriesWhomItWasWrittenForWhereItMayWakeAnAgent(t *testing.T) {
	t.Parallel()
	r := newRoundTrip(t)
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	forAda := agent("dev")
	forAda.WrittenFor = types.ForTurn(ada)
	expect := func(what string, want *types.WorkingFor, needs ...string) {
		t.Helper()
		record, err := doclet.Decode(r.lastRecord())
		if err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
		if !reflect.DeepEqual(record.WorkingFor, want) || !slices.Equal(record.Needs, needs) {
			t.Errorf("%s is recorded written for %+v needing %q, want %+v needing %q",
				what, record.WorkingFor, record.Needs, want, needs)
		}
	}

	r.write(forAda, doclet.NewPage{Title: "Runbook for ada", Body: "prose"})
	expect("the page dev made for ada in ENG", ada, "MutationRecord.WorkingFor")

	page := r.write(author("jane"), doclet.NewPage{Title: "Jane's notes", Body: "prose"})
	if _, _, err := r.store.Comment(t.Context(), forAda, page.Page.ID,
		doclet.NewComment{Body: "noted", Asks: ptr(false)}); err != nil {
		t.Fatalf("dev remarks on jane's page: %v", err)
	}
	expect("dev's remark that asks nothing", nil, "CommentPatch.Asks", "Notify.Asks")

	ask, _, err := r.store.Comment(t.Context(), agent("qa"), page.Page.ID,
		doclet.NewComment{Body: "@dev is this current?", Mentions: []string{"dev"}, Asks: ptr(true)})
	if err != nil {
		t.Fatalf("qa asks dev: %v", err)
	}
	if _, _, err := r.store.Comment(t.Context(), forAda, page.Page.ID,
		doclet.NewComment{Body: "it is", ReplyTo: ask.ID, Asks: ptr(false)}); err != nil {
		t.Fatalf("dev answers qa for ada: %v", err)
	}
	expect("dev's reply to qa's open ask", ada, "CommentPatch.Asks", "CommentPatch.Closes",
		"MutationRecord.WorkingFor", "Notify.Asks", "Notify.Awaiting")
}
