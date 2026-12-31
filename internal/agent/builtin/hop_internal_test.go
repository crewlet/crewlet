package builtin

import (
	"cmp"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
)

// outsidersThread is the email thread an outsider wrote in.
var outsidersThread = uuid.MustParse("7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77")

// WHO A HAND-ON WORKS FOR IS THE HANDING TURN'S OWN CEILING (ADR-0109), read
// off the call's binding and nothing else: nobody for a turn that works for its
// own seat; the seat of a person or a colleague seat, pinned to the grants the
// ceiling holds them to, expanded; a credential with its ceiling's apps; the same
// outsider; a stranger for a stranger and for any ceiling this build cannot read.
// EACH WITH THE OUTSIDER'S WORDS THE WORK CAME WITH, the turn's own seat by its
// name then, and a follow-up of such work with nobody and the words.
//
// Mutation: carry a credential's grants as the directory states them, not as the
// ceiling narrowed them; leave a seat's off; hand an outsider's work on as
// nobody's, as its bound is; or the seat's own with their words as nobody's.
func TestWhoAHandOnWorksForIsTheHandingTurnsOwnCeiling(t *testing.T) {
	t.Parallel()
	token := iam.Principal{Kind: iam.KindMachine, Login: "token:ci", Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantWorklet}}
	admin := iam.Principal{Kind: iam.KindPerson, Seat: "founder", Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}}
	pinned := func(seat string, grants ...iam.Grant) *types.WorkingFor {
		held := append([]iam.Grant{}, grants...)
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &held}
	}
	words := types.EmailConversation(outsidersThread)
	for name, tc := range map[string]struct {
		ceiling authz.Ceiling
		want    *types.WorkingFor
	}{
		"its own seat's, with an outsider's words": {authz.Ceiling{Kind: authz.CeilingNone, Seat: "ops-bot", WordsOf: words},
			&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ops-bot", WordsOf: words}},
		"a person's, with an outsider's words": {authz.Ceiling{Kind: authz.CeilingRequester, Principal: lena, Seat: "ops-bot",
			WordsOf: words}, types.WithWords(pinned("lena", iam.GrantWorklet), "ops-bot", words)},
		"a stranger's, and nobody can tell whose words came with it": {authz.Ceiling{Kind: authz.CeilingStranger,
			Seat: "ops-bot", WordsOf: types.WordsUntold},
			&types.WorkingFor{Kind: types.WorkingForStranger, WordsOf: types.WordsUntold}},
		"an outsider's own, named once": {authz.Ceiling{Kind: authz.CeilingOutsider, Outsider: words, Seat: "ops-bot",
			WordsOf: words}, types.OutsiderOf(outsidersThread)},
		"its own seat's": {authz.Ceiling{Kind: authz.CeilingNone}, nil},
		"a stranger's":   {authz.Ceiling{Kind: authz.CeilingStranger}, &types.WorkingFor{Kind: types.WorkingForStranger}},
		"an outsider's": {authz.Ceiling{Kind: authz.CeilingOutsider, Outsider: types.EmailConversation(outsidersThread)},
			types.OutsiderOf(outsidersThread)},
		"a person's": {authz.Ceiling{Kind: authz.CeilingRequester, Principal: lena}, pinned("lena", iam.GrantWorklet)},
		"an administrator's, expanded": {authz.Ceiling{Kind: authz.CeilingRequester, Principal: admin},
			pinned("founder", iam.Expand([]iam.Grant{iam.GrantAdmin})...)},
		"a colleague seat holding none": {authz.Ceiling{Kind: authz.CeilingRequester, Principal: iam.Principal{Kind: iam.KindSeat, Seat: "cto"}}, pinned("cto")},
		"a credential's": {authz.Ceiling{Kind: authz.CeilingRequester, Principal: token},
			&types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}}},
		"a person with no seat": {authz.Ceiling{Kind: authz.CeilingRequester, Principal: iam.Principal{Kind: iam.KindPerson}}, &types.WorkingFor{Kind: types.WorkingForStranger}},
		"a ceiling of no kind":  {authz.Ceiling{Kind: "lost"}, &types.WorkingFor{Kind: types.WorkingForStranger}},
	} {
		if got := workingForOf(tc.ceiling); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the hand-on works for %+v, want %+v", name, got, tc.want)
		}
	}
	want := &types.WorkingFor{Kind: types.WorkingForNobody, WordsOf: words}
	if got := followUpWorkingFor(authz.Ceiling{Kind: authz.CeilingNone, Seat: "ops-bot", WordsOf: words}); !reflect.DeepEqual(got, want) {
		t.Errorf("a follow-up of the seat's own work with an outsider's words is for %+v, want %+v", got, want)
	}
}

// A HANDED-ON TURN IS HELD TO WHOEVER IT CARRIED, read before the seat that
// asked or answered, and composed again on this node: a person as the
// directory holds them now, a credential narrowed by this node's resolution and
// never widened, the seat itself (carried back to it) as its own work, an outsider
// as one, a stranger as one, and a kind this build does not know, or an outsider
// that names no email thread, as a stranger.
//
// THE WORDS IT CAME WITH BOUND NOTHING AND STAY ON THE CEILING, beside whomever it is held to.
//
// Mutation: read the turn's requester before its carrier, and the turn a
// meet's call started for mallory uses the calling agent's every app; or drop the words, those
// that came with it or those that it was shown since, and what it hands on has none.
func TestAHandedOnTurnIsHeldToWhoeverItCarried(t *testing.T) {
	t.Parallel()
	asked := &atomic.Int64{}
	r := countedRequesters{asked: asked, of: map[string]iam.Principal{
		"mallory": mallory, "lena": lena,
		"agent-asker":     {Kind: iam.KindSeat, Seat: "agent-asker", Grants: iam.Apps},
		"login:token:ci":  {Kind: iam.KindMachine, Login: "token:ci", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}},
		"login:token:off": {},
	}}
	turn := func(w *types.WorkingFor) *turnctx.Turn {
		t := opsBotTurn("agent-asker")
		t.WorkingFor = w
		return t
	}
	for name, tc := range map[string]struct {
		w      *types.WorkingFor
		kind   authz.CeilingKind
		who    string
		grants []iam.Grant
	}{
		"a person who uses no app": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "mallory"},
			authz.CeilingRequester, "mallory", nil},
		"a credential, narrowed here": {&types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
			Apps: []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}}, authz.CeilingRequester, "token:ci",
			[]iam.Grant{iam.GrantWorklet}},
		"the seat itself, carried back": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ops-bot"},
			authz.CeilingNone, "", nil},
		"an outsider": {types.OutsiderOf(outsidersThread), authz.CeilingOutsider,
			types.EmailConversation(outsidersThread), nil},
		"an outsider of no thread": {&types.WorkingFor{Kind: types.WorkingForOutsider}, authz.CeilingStranger, "", nil},
		"a seat with no handle":    {&types.WorkingFor{Kind: types.WorkingForSeat}, authz.CeilingStranger, "", nil},
		"a stranger":               {&types.WorkingFor{Kind: types.WorkingForStranger}, authz.CeilingStranger, "", nil},
		"a kind this build lacks":  {&types.WorkingFor{Kind: "guest"}, authz.CeilingStranger, "", nil},
	} {
		c, err := composeCeiling(t.Context(), turn(tc.w), "ops-bot", r)
		who := cmp.Or(c.Principal.Seat, c.Outsider)
		if c.Principal.Kind == iam.KindMachine {
			who = c.Principal.Login
		}
		if err != nil || c.Kind != tc.kind || who != tc.who || !reflect.DeepEqual(iam.AppsOf(c.Principal.Grants),
			iam.AppsOf(tc.grants)) {
			t.Errorf("%s: the turn is held to %s %q using %v (%v), want %s %q using %v", name, c.Kind, who,
				c.Principal.Grants, err, tc.kind, tc.who, tc.grants)
		}
		// AS IT IS WITHOUT THEM, and an outsider's own work has theirs whoever states it.
		of := types.EmailConversation(outsidersThread)
		if tc.w.Kind == types.WorkingForOutsider && !tc.w.IsOutsiders() {
			of = types.WordsUntold
		}
		with, err := composeCeiling(t.Context(), turn(types.WithWords(tc.w, "ops-bot", of)), "ops-bot", r)
		if err != nil || with.WordsOf != of || with.Seat != "ops-bot" {
			t.Errorf("%s, with an outsider's words: the ceiling has the words of %q (%v), want %q", name, with.WordsOf, err, of)
		}
		// AND THE SAME WHERE THE TURN WAS SHOWN THEM SINCE IT BEGAN.
		since := turn(tc.w)
		since.OutsideWords = turnctx.NewOutsideWords()
		since.OutsideWords.Came(of)
		if got, err := composeCeiling(t.Context(), since, "ops-bot", r); err != nil || !reflect.DeepEqual(got, with) {
			t.Errorf("%s, shown an outsider's words: the turn is held to %+v (%v), want %+v", name, got, err, with)
		}
		with.WordsOf, with.Seat = c.WordsOf, c.Seat
		if !reflect.DeepEqual(with, c) {
			t.Errorf("%s: the turn is held to %+v with an outsider's words and to %+v without", name, with, c)
		}
	}
	// A TURN NO HAND-ON WOKE reads its requester as before: the asking agent, and a stranger where nobody
	// knows who sent it, each with the words that it was shown.
	words := types.EmailConversation(outsidersThread)
	for kind, tn := range map[authz.CeilingKind]*turnctx.Turn{
		authz.CeilingRequester: opsBotTurn("agent-asker"), authz.CeilingStranger: opsBotTurn(""), authz.CeilingNone: opsBotTurn(""),
	} {
		if kind == authz.CeilingStranger {
			tn.Senders = []types.CanonicalIdentity{{ExternalID: "U0NOBODY", Platform: "slack"}}
		}
		tn.OutsideWords = turnctx.NewOutsideWords()
		for _, of := range []string{"", words} {
			tn.OutsideWords.Came(of)
			c, err := composeCeiling(t.Context(), tn, "ops-bot", r)
			if err != nil || c.Kind != kind || c.WordsOf != of || kind == authz.CeilingRequester && c.Principal.Seat != "agent-asker" {
				t.Errorf("a turn no hand-on woke, shown the words of %q, is held to %+v (%v), want a %s", of, c, err, kind)
			}
		}
	}
}

// A HAND-ON CARRIES WHOEVER THE HANDING TURN WORKS FOR, from the call's own
// ceiling: an ask and a follow-up ([workingForOf]) as every write on an item, a
// page, in chat or on a change ([writtenForTurn]). A person's turn hands on for the
// person at the grants it holds them to, a credential's for the credential at the
// apps it is held to here, a turn a hand-on woke for whoever that carried, within
// what it pinned (so a chain never widens, and a grant gained since never reaches
// it), an outsider's for them, whoever handed it on, one that somebody the company
// doesn't know woke for a stranger, and a turn nobody woke for nobody beyond its
// seat. The words that came with the work go on with it, through as many hands.
//
// Mutations, each red: leave a seat's grants off, and the turn pinned to nothing for
// lena hands on for her Worklet; or read a stranger's turn as one nobody woke.
func TestAHandOnCarriesWhoeverTheHandingTurnWorksFor(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Roles: []*org.Role{
		{Name: "Ops Bot", DeclaredHandle: "ops-bot"},
		{Name: "CTO", DeclaredHandle: "cto"},
		{Name: "CEO", DeclaredHandle: "ceo"},
		{Name: "Lena", DeclaredHandle: "lena", Kind: org.KindHuman},
	}}
	o.Normalize()
	r := countedRequesters{asked: &atomic.Int64{}, of: map[string]iam.Principal{
		"lena":           lena,
		"login:token:ci": {Kind: iam.KindMachine, Login: "token:ci", Stage: iam.StageActive, Grants: []iam.Grant{iam.GrantWorklet}},
	}}
	turnOf := func(requester string) *turnctx.Turn {
		return &turnctx.Turn{Org: o, Seat: o.SeatByHandle("ops-bot"), Requester: requester}
	}
	token := turnOf("")
	token.RequesterLogin, token.RequesterApps = "token:ci", []iam.Grant{iam.GrantWorklet, iam.GrantDoclet}
	chained := turnOf("cto")
	chained.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lena"}
	// lena has gained Worklet since the turn that pinned her to nothing.
	none := []iam.Grant{}
	pinned := turnOf("cto")
	pinned.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lena", Grants: &none}
	outsiders := turnOf("cto")
	outsiders.WorkingFor = types.OutsiderOf(outsidersThread)
	words := types.EmailConversation(outsidersThread)
	withWords, ownWithWords := turnOf("cto"), turnOf("cto")
	withWords.WorkingFor = types.WithWords(chained.WorkingFor, "", words)
	ownWithWords.WorkingFor = types.WithWords(nil, "ops-bot", words)
	stranger := &types.WorkingFor{Kind: types.WorkingForStranger}
	unknown := turnOf("")
	unknown.Senders = []types.CanonicalIdentity{{ExternalID: "U0NOBODY", Platform: "slack"}}
	strangersOn := turnOf("cto")
	strangersOn.WorkingFor = types.WithWords(stranger, "", words)
	lenaHeld := func(grants ...iam.Grant) *types.WorkingFor {
		held := append([]iam.Grant{}, grants...)
		return &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lena", Grants: &held}
	}
	for name, tc := range map[string]struct {
		turn *turnctx.Turn
		want *types.WorkingFor
	}{
		"a person's turn": {turnOf("lena"), lenaHeld(iam.GrantWorklet)},
		"a credential's turn": {token, &types.WorkingFor{Kind: types.WorkingForCredential,
			Login: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}}},
		"a turn a hand-on woke for lena":        {chained, lenaHeld(iam.GrantWorklet)},
		"a turn a pinned hand-on woke for lena": {pinned, lenaHeld()},
		"a turn for an outsider":                {outsiders, types.OutsiderOf(outsidersThread)},
		"lena's, with an outsider's words":      {withWords, types.WithWords(lenaHeld(iam.GrantWorklet), "", words)},
		"its own, with an outsider's words":     {ownWithWords, types.WithWords(nil, "ops-bot", words)},
		"a turn a stranger woke":                {unknown, stranger},
		"a stranger's, with those words":        {strangersOn, types.WithWords(stranger, "", words)},
		"a turn nobody woke":                    {turnOf(""), nil},
	} {
		ceiling, err := composeCeiling(t.Context(), tc.turn, "ops-bot", r)
		if err != nil {
			t.Errorf("%s: compose the handing turn's ceiling: %v", name, err)
			continue
		}
		if got := workingForOf(ceiling); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the hand-on carries %+v, want %+v", name, got, tc.want)
		}
		if got, err := writtenForTurn(t.Context(), tc.turn, "ops-bot", r); err != nil || !got.Stated() ||
			!reflect.DeepEqual(got.Carrier(), tc.want) {
			t.Errorf("%s: a write in it carries %+v (%v), want %+v, stated", name, got.Carrier(), err, tc.want)
		}
	}
}

// A PICKUP TURN IS HELD AS THE ASSIGNMENT TURN IS (ADR-0109, ADR-0112): the
// turn the pickup starts on an item is held to the person or the credential
// the item is for exactly as the turn the item's assignment woke, so work a
// person without an app filed is refused that app in both.
//
// Mutation: compose the pickup turn as a turn nobody woke, and it uses the
// seat's every app.
func TestAPickupTurnIsHeldAsTheAssignmentTurnIs(t *testing.T) {
	t.Parallel()
	r := countedRequesters{asked: &atomic.Int64{}, of: map[string]iam.Principal{
		"lena": lena,
		"login:token:ci": {Kind: iam.KindMachine, Login: "token:ci", Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantWorklet}},
	}}
	assignedBy := opsBotTurn("lena")
	pickedUp := opsBotTurn("")
	pickedUp.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lena"}
	byToken := opsBotTurn("")
	byToken.RequesterLogin, byToken.RequesterApps = "token:ci", []iam.Grant{iam.GrantWorklet}
	pickedForToken := opsBotTurn("")
	pickedForToken.WorkingFor = &types.WorkingFor{Kind: types.WorkingForCredential,
		Login: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}}
	for name, pair := range map[string][2]*turnctx.Turn{
		"a person's item":     {assignedBy, pickedUp},
		"a credential's item": {byToken, pickedForToken},
	} {
		assignment, err := composeCeiling(t.Context(), pair[0], "ops-bot", r)
		if err != nil {
			t.Fatalf("%s: compose the assignment turn: %v", name, err)
		}
		picked, err := composeCeiling(t.Context(), pair[1], "ops-bot", r)
		if err != nil {
			t.Fatalf("%s: compose the pickup turn: %v", name, err)
		}
		if picked.Kind != authz.CeilingRequester || !reflect.DeepEqual(picked, assignment) {
			t.Errorf("%s: the pickup turn is held to %+v and the assignment turn to %+v",
				name, picked, assignment)
		}
		if slices.Contains(picked.Principal.Grants, iam.GrantDoclet) {
			t.Errorf("%s: the pickup turn may use Doclet, which the item's requester may not", name)
		}
	}
}
