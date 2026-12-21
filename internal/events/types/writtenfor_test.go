package types_test

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsonwhole"
)

// AN AGENT'S WRITE STATES WHOM IT WAS MADE FOR, AND NOBODY ELSE'S CARRIES
// ANYBODY (ADR-0109). An agent writes only in a turn, which works for somebody
// or for the seat itself, or as the engine writes for it, so an agent's actor
// that states none of the three came from a builder that forgot: refused,
// never read as a write made for nobody, which would wake whoever it reaches
// for the agent with every app. A person, a credential and the engine write
// for nobody but themselves: the zero value is their answer, and a carrier on
// their write is refused.
//
// Mutation: read an agent's unstated actor as nobody — the forgotten builder's
// write is answered as made for nobody; let a person's write carry somebody —
// jane's write is made for ada.
func TestAnAgentsWriteStatesWhomItWasMadeFor(t *testing.T) {
	t.Parallel()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for name, c := range map[string]struct {
		kind       iam.ActorKind
		writtenFor types.WrittenFor
		want       *types.WorkingFor
		cause      error
	}{
		"an agent that states nothing":         {iam.ActorAgent, types.WrittenFor{}, nil, types.ErrWrittenForUnstated},
		"an agent in a turn nobody woke":       {iam.ActorAgent, types.ForTurn(nil), nil, nil},
		"an agent in a turn ada woke":          {iam.ActorAgent, types.ForTurn(ada), ada, nil},
		"the engine's own write as an agent":   {iam.ActorAgent, types.ForNobody(), nil, nil},
		"a person, stating nothing":            {iam.ActorHuman, types.WrittenFor{}, nil, nil},
		"a person handed a carrier":            {iam.ActorHuman, types.ForTurn(ada), nil, types.ErrWrittenForNotAnAgents},
		"a credential, stating nobody":         {iam.ActorOperator, types.ForNobody(), nil, nil},
		"a credential handed a carrier":        {iam.ActorOperator, types.ForTurn(ada), nil, types.ErrWrittenForNotAnAgents},
		"the engine, stating nothing":          {iam.ActorSystem, types.WrittenFor{}, nil, nil},
		"a kind this build does not know, too": {"guest", types.ForTurn(ada), nil, types.ErrWrittenForNotAnAgents},
	} {
		got, err := c.writtenFor.For(c.kind)
		if !errors.Is(err, c.cause) || (c.cause == nil && err != nil) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: written for %+v (%v), want %+v (%v)", name, got, err, c.want, c.cause)
		}
	}

	// THE CARRIER IS THE ACTOR'S OWN COPY: a turn's carrier mended after the
	// actor was built does not move what its write carries.
	carried := &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
		Apps: []iam.Grant{iam.GrantWorklet}}
	stated := types.ForTurn(carried)
	carried.Apps[0] = iam.GrantAdmin
	if got := stated.Carrier(); got.Apps[0] != iam.GrantWorklet {
		t.Errorf("the actor's carrier moved with its builder's: %+v", got)
	}
}

// WHOM A WRITE WAS MADE FOR CROSSES THE WIRE AS ITS BUILDER STATED IT. An actor
// carrying nobody goes out without the key, byte for byte as a build without
// the field sends it; one carrying somebody goes out with them. On the far
// side what arrived is stated: a carrier as itself, an absent one as nobody
// ([types.WrittenFor.Received]), as an older node sends. And it crosses under
// the rule of what holds it: a member inside the carrier that nothing declares
// is refused where it is, as the estate's wire decodes an operation.
//
// Mutation: drop `stated` from UnmarshalJSONFrom — a carrier that crossed the
// wire is refused as unstated; have IsZero answer the zero value alone — an
// actor stated for nobody puts a null key on the wire; decode the carrier with
// an encoding/json of its own — the member inside it is dropped.
func TestWhomAWriteWasMadeForCrossesTheWireAsStated(t *testing.T) {
	t.Parallel()
	type actor struct {
		Handle     string
		WrittenFor types.WrittenFor `json:",omitzero"`
	}
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for name, c := range map[string]struct {
		sent types.WrittenFor
		wire string
	}{
		"nobody, in a turn nobody woke": {types.ForTurn(nil), `{"Handle":"dev"}`},
		"nobody, as the engine":         {types.ForNobody(), `{"Handle":"dev"}`},
		"ada":                           {types.ForTurn(ada), `{"Handle":"dev","WrittenFor":{"kind":"seat","seat":"ada"}}`},
	} {
		b, err := json.Marshal(actor{Handle: "dev", WrittenFor: c.sent})
		if err != nil || string(b) != c.wire {
			t.Errorf("%s goes out as %s (%v), want %s", name, b, err, c.wire)
			continue
		}
		var got actor
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		received := got.WrittenFor.Received()
		carrier, err := received.For(iam.ActorAgent)
		if err != nil || !reflect.DeepEqual(carrier, c.sent.Carrier()) {
			t.Errorf("%s arrives written for %+v (%v), want %+v", name, carrier, err, c.sent.Carrier())
		}
	}
	// A NULL IS NOBODY, AND STATED, decoded as the estate's wire decodes it.
	var null types.WrittenFor
	if err := jsonv2.Unmarshal([]byte(`null`), &null); err != nil || !null.Stated() || null.Carrier() != nil {
		t.Errorf("a null carrier decoded as %+v (%v), want nobody, stated", null, err)
	}

	// UNDER THE CALLER'S RULE, through the caller's own decoder.
	var strict actor
	err := jsonv2.Unmarshal([]byte(`{"Handle":"dev","WrittenFor":{"kind":"seat","seat":"ada","later":1}}`),
		&strict, jsonwhole.Rule)
	var semantic *jsonv2.SemanticError
	if !errors.As(err, &semantic) || !errors.Is(err, jsonv2.ErrUnknownName) || semantic.JSONPointer != "/WrittenFor/later" {
		t.Errorf("a carrier holding a member nothing declares decoded as %v, want it refused at /WrittenFor/later", err)
	}
}

// AN EMPTY PIN STAYS A PIN (ADR-0109): a seat's carrier pinned to no grant
// keeps none, while an unpinned one reads the directory, so `[]` must never
// come back nil. Through encoding/json, through json/v2 under its own
// semantics, and on an ask's event, which crosses every node, it arrives
// pinned to none.
//
// Mutation: tag Grants omitempty, and json/v2 drops the empty pin, so the turn
// it wakes reads its requester's current grants.
func TestAnEmptyPinArrivesAPinOfNone(t *testing.T) {
	t.Parallel()
	none := []iam.Grant{}
	carrier := types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &none}
	pinnedToNone := func(w *types.WorkingFor) bool { return w != nil && w.Grants != nil && len(*w.Grants) == 0 }
	for name, codec := range map[string]struct {
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		"encoding/json": {json.Marshal, json.Unmarshal},
		"json/v2": {func(v any) ([]byte, error) { return jsonv2.Marshal(v) },
			func(b []byte, v any) error { return jsonv2.Unmarshal(b, v) }},
	} {
		raw, err := codec.marshal(carrier)
		var got types.WorkingFor
		if err == nil {
			err = codec.unmarshal(raw, &got)
		}
		if err != nil || !pinnedToNone(&got) {
			t.Errorf("through %s an empty pin goes out as %s and arrives as %+v (%v), want a pin of none",
				name, raw, got, err)
		}
	}
	raw, err := json.Marshal(events.New(types.MeetStart{Message: types.MeetMessage{WorkingFor: &carrier}}, events.TraceContext{}))
	var start events.Event
	if err == nil {
		err = json.Unmarshal(raw, &start)
	}
	got, ok := events.DataAs[*types.MeetStart](&start)
	if err != nil || !ok || !pinnedToNone(got.Message.WorkingFor) {
		t.Errorf("a meet's start pinned to none goes out as %s and arrives as %+v (%v)", raw, got, err)
	}
}

// A PIN IS A SEAT'S EXPANDED GRANTS, OR WHOEVER CARRIES IT IS A STRANGER
// (ADR-0109): every writer refuses a carrier whose grants are not a seat's,
// each once, none empty, the known ones their own expansion (For), and every
// reader takes one as a stranger's, by kind (ActingAs) and in the rows an apply
// keeps (Kept), so a faulty node's carrier widens nothing. A grant or kind this
// build does not know is a later build's and passes.
//
// Mutation: drop any one test from PinFault, or For's, ActingAs's or Kept's
// use of it, and a row goes red.
func TestAPinIsASeatsExpandedGrantsOrAStrangers(t *testing.T) {
	t.Parallel()
	pin := func(kind types.WorkingForKind, grants ...iam.Grant) *types.WorkingFor {
		return &types.WorkingFor{Kind: kind, Seat: "ada", Grants: &grants}
	}
	seat := types.WorkingForSeat
	for name, c := range map[string]struct {
		carrier *types.WorkingFor
		faulty  bool
	}{
		"nobody":                           {nil, false},
		"a seat unpinned":                  {&types.WorkingFor{Kind: seat, Seat: "ada"}, false},
		"a seat pinned to none":            {pin(seat), false},
		"a seat pinned to its grants":      {pin(seat, iam.GrantWorklet, iam.GrantDoclet), false},
		"a seat pinned to admin, expanded": {pin(seat, iam.Expand([]iam.Grant{iam.GrantAdmin})...), false},
		"a seat pinned to a later grant":   {pin(seat, iam.GrantWorklet, iam.Grant("ledger")), false},
		"a later kind pinned":              {pin(types.WorkingForKind("robot"), iam.GrantAdmin), false},
		"a seat pinned to admin alone":     {pin(seat, iam.GrantAdmin), true},
		"a seat pinned to a grant twice":   {pin(seat, iam.GrantWorklet, iam.GrantWorklet), true},
		"a seat pinned to an empty name":   {pin(seat, ""), true},
		"a credential pinned":              {pin(types.WorkingForCredential, iam.GrantWorklet), true},
		"a stranger pinned":                {pin(types.WorkingForStranger), true},
	} {
		err := c.carrier.PinFault()
		if (err != nil) != c.faulty || (err != nil && !errors.Is(err, types.ErrPinInvalid)) {
			t.Errorf("%s: PinFault = %v, want faulty %v", name, err, c.faulty)
		}
		_, forErr := types.ForTurn(c.carrier).For(iam.ActorAgent)
		as := types.ActingAs("swe", "", "", nil, c.carrier)
		kept := c.carrier.Kept()
		switch {
		case c.faulty && (!errors.Is(forErr, types.ErrPinInvalid) || as.Kind != types.ActsAsStranger ||
			kept == nil || kept.Kind != types.WorkingForStranger || kept.Grants != nil):
			t.Errorf("%s: written refused %v, read as %s, kept as %+v; want refused, a stranger, a stranger's",
				name, forErr, as.Kind, kept)
		case !c.faulty && (forErr != nil || kept != c.carrier):
			t.Errorf("%s: written refused %v, kept as %+v; want written and kept as it is", name, forErr, kept)
		}
	}
}
