package iam

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// TestActorForIsTotalOverFourCases protects the one property a row-writing
// call needs: every principal, however malformed, comes back as exactly one of
// the four author kinds three stores already hold, under a name that is never
// empty. There is nowhere for this function to return an error to.
func TestActorForIsTotalOverFourCases(t *testing.T) {
	const patID = "0192f00d-0000-7000-8000-00000000000a"
	cases := []struct {
		name string
		in   Principal
		want Actor
	}{{
		name: "a seat acting inside its turn is the agent",
		in:   Principal{Kind: KindSeat, Seat: "backend-lead"},
		want: Actor{Name: "backend-lead", Kind: ActorAgent},
	}, {
		// The degradation rule: the DECLARED kind stands, only the
		// name falls back. Calling this the engine's write would put
		// somebody else's name on somebody's decision.
		name: "a seat with no handle is still an agent, under nobody's name",
		in:   Principal{Kind: KindSeat},
		want: Actor{Name: AnonymousActor, Kind: ActorAgent},
	}, {
		name: "a person bound to a seat acts as themselves",
		in:   Principal{Kind: KindPerson, Login: "jane.doe", Seat: "founder"},
		want: Actor{Name: "founder", Kind: ActorHuman, OperatorID: "jane.doe"},
	}, {
		// THE SEATLESS LOGIN, which carries a dot: an operator who is
		// not in the org chart acts as the credential, under its own
		// login, and the dot is what stops that name being read as a
		// seat handle.
		name: "a person with no seat acts as the credential",
		in:   Principal{Kind: KindPerson, Login: "jane.doe"},
		want: Actor{Name: "jane.doe", Kind: ActorOperator, OperatorID: "jane.doe"},
	}, {
		// THE MACHINE HANDLE, which carries a colon, for the same
		// reason and into the same column.
		name: "a machine is an operator under its own handle",
		in:   Principal{Kind: KindMachine, Login: "ci:release"},
		want: Actor{Name: "ci:release", Kind: ActorOperator, OperatorID: "ci:release"},
	}, {
		name: "a machine with no handle is still an operator",
		in:   Principal{Kind: KindMachine},
		want: Actor{Name: AnonymousActor, Kind: ActorOperator},
	}, {
		name: "the engine names itself with the node id",
		in:   Principal{Kind: KindEngine, Login: "node-7"},
		want: Actor{Name: "node-7", Kind: ActorSystem, OperatorID: "node-7"},
	}, {
		name: "the engine with no node id is still the system",
		in:   Principal{Kind: KindEngine},
		want: Actor{Name: AnonymousActor, Kind: ActorSystem},
	}, {
		// A kind this build cannot read claims neither a seat nor the
		// engine, which is the least it can claim and stay total.
		name: "the zero kind is an operator nobody can name",
		in:   Principal{},
		want: Actor{Name: AnonymousActor, Kind: ActorOperator},
	}, {
		name: "a newer peer's kind is an operator nobody can name",
		in:   Principal{Kind: Kind("delegate-swarm"), Seat: "backend-lead", Login: "ci:release"},
		want: Actor{Name: AnonymousActor, Kind: ActorOperator, OperatorID: "ci:release"},
	}, {
		// A MACHINE TOKEN ACTING AS ITS OWNER: the author is the owner,
		// because it is their authority being exercised, and the
		// operator is the TOKEN — which is the only thing that keeps its
		// write apart from one the owner made themselves.
		name: "a person acting through their machine token",
		in: Principal{Kind: KindPerson, Login: "jane.doe", Seat: "founder",
			Via: MachineTokenName(patID)},
		want: Actor{Name: "founder", Kind: ActorHuman,
			OperatorID: MachineTokenName(patID)},
	}, {
		name: "a service account acting through its token",
		in: Principal{Kind: KindMachine, Login: "svc:ci",
			Via: MachineTokenName(patID)},
		want: Actor{Name: "svc:ci", Kind: ActorOperator,
			OperatorID: MachineTokenName(patID)},
	}}

	produced := map[ActorKind]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ActorFor(tc.in)
			if got != tc.want {
				t.Fatalf("ActorFor(%+v) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
		produced[ActorFor(tc.in).Kind] = true
	}

	// THE CONTROL, and the reason this test is not a list of literals: a
	// function that answered `operator` to everything would satisfy every
	// case above that expects one. All four have to come out of it.
	for _, kind := range ActorKinds {
		if !produced[kind] {
			t.Errorf("no case produced %q — ActorFor is not total over the four", kind)
		}
	}
}

// TestActorForNeverEscapesTheFourKinds is the universal half: over every
// declared kind and a spread of junk ones, with and without each name field,
// the answer is always one of the four and never nameless.
func TestActorForNeverEscapesTheFourKinds(t *testing.T) {
	kinds := append([]Kind{}, Kinds...)
	kinds = append(kinds, "", "Person", "seat ", "operator", "engine\n", "🙂")

	seats := []string{"", "backend-lead"}
	logins := []string{"", "jane.doe", "ci:release", "not a name at all"}

	checked := 0
	for _, kind := range kinds {
		for _, seat := range seats {
			for _, login := range logins {
				p := Principal{
					ID: uuid.New(), Kind: kind, Seat: seat, Login: login,
					Stage: StageActive,
				}
				got := ActorFor(p)
				if !got.Kind.Valid() {
					t.Fatalf("ActorFor(%+v).Kind = %q, which is not one of %v", p, got.Kind, ActorKinds)
				}
				if got.Name == "" {
					t.Fatalf("ActorFor(%+v) produced an empty author name", p)
				}
				checked++
			}
		}
	}
	if checked != len(kinds)*len(seats)*len(logins) {
		t.Fatalf("checked %d principals, want %d", checked, len(kinds)*len(seats)*len(logins))
	}
}

// A CALLER'S OWN RECORD IS KEPT UNDER THE NAME THEY WRITE UNDER.
//
// The tools wrote a caller's inbox, pins, priorities and personal views under
// [ActorFor]'s name and the query surface read them back under the principal's
// SEAT — one value for a bound person, and nothing at all for an unbound one,
// whose record was written under a login nothing ever read. The three shapes
// of caller are the first three cases, and the universal half holds the two
// functions to one name for every principal that has one.
func TestTheOwnRecordIsKeptUnderTheNameAWriteIsMadeUnder(t *testing.T) {
	for _, c := range []struct {
		name string
		in   Principal
		want string
	}{
		{"a bound person's is their seat",
			Principal{Kind: KindPerson, Login: "jane.doe", Seat: "founder"}, "founder"},
		{"an unbound person's is their login",
			Principal{Kind: KindPerson, Login: "jane.doe"}, "jane.doe"},
		{"an unbound token's is its login, colon and all",
			Principal{Kind: KindMachine, Login: "token:ops"}, "token:ops"},
		{"a machine carrying a seat is still the credential",
			Principal{Kind: KindMachine, Login: "token:ops", Seat: "founder"}, "token:ops"},
		{"a seat's is its handle",
			Principal{Kind: KindSeat, Seat: "backend-lead"}, "backend-lead"},
		// NOBODY HAS NO RECORD, rather than sharing one called
		// "anonymous" with everybody else who is nobody.
		{"a person with no name has none", Principal{Kind: KindPerson}, ""},
		{"a kind this build cannot read has none",
			Principal{Kind: Kind("delegate-swarm"), Login: "jane.doe"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := RecordOwner(c.in); got != c.want {
				t.Fatalf("RecordOwner(%+v) = %q, want %q", c.in, got, c.want)
			}
		})
	}

	for _, kind := range Kinds {
		for _, seat := range []string{"", "founder"} {
			for _, login := range []string{"", "jane.doe", "token:ops"} {
				p := Principal{Kind: kind, Seat: seat, Login: login}
				owner := RecordOwner(p)
				if owner == "" {
					continue
				}
				if got := ActorFor(p).Name; got != owner {
					t.Errorf("%+v writes as %q and keeps its record under %q",
						p, got, owner)
				}
			}
		}
	}
}

// EITHER OF A PERSON'S NAMES IS THEM, AND NOTHING ELSE IS.
//
// A bound person is known by their seat and by their login, and a surface that
// compared against one of them read the other as a colleague's name. Nobody
// names nothing, so a principal with no record is never "self" — least of all
// under the empty name every unnamed argument arrives as.
func TestEitherOfAPersonsNamesIsThem(t *testing.T) {
	bound := Principal{Kind: KindPerson, Login: "jane.doe", Seat: "jane"}
	for _, c := range []struct {
		p    Principal
		name string
		self bool
	}{
		{bound, "jane", true},
		{bound, "jane.doe", true},
		{bound, "bo", false},
		{bound, "", false},
		{Principal{Kind: KindMachine, Login: "token:ops"}, "token:ops", true},
		{Principal{Kind: KindMachine, Login: "token:ops", Seat: "jane"}, "jane", false},
		{Principal{Kind: KindPerson}, "", false},
		{Principal{Kind: Kind("delegate-swarm"), Login: "jane.doe"}, "jane.doe", false},
	} {
		if got := NamesSelf(c.p, c.name); got != c.self {
			t.Errorf("NamesSelf(%+v, %q) = %v, want %v", c.p, c.name, got, c.self)
		}
	}
}

// holdersSpy is a directory that answers from a map and counts what it was
// asked, so a case can show which names never reached it.
type holdersSpy struct {
	records map[string]string
	unseat  map[string]bool
	err     error
	asked   []string
}

func (h *holdersSpy) HolderRecord(_ context.Context, login string) (string, error) {
	h.asked = append(h.asked, login)
	switch {
	case h.err != nil:
		return "", h.err
	case h.unseat[login]:
		return "", ErrHolderUnseated
	}
	owner, held := h.records[login]
	if !held {
		return "", ErrNoHolder
	}
	return owner, nil
}

// mayLook is a gate that lets every caller look, for the cases about what the
// directory's answers mean rather than about who may learn them.
func mayLook(context.Context, string) error { return nil }

// A NAME ADDRESSES ONE RECORD, WHOEVER NAMES IT, AND A LOGIN IS NEVER A SEAT.
//
// [RecordOwner] made the caller's own record one name for the read and the
// write; somebody else's was read and written under whatever was typed. An
// administrator's `jane.doe`, for a person the directory binds to the seat
// `jane`, read an empty inbox and wrote pins under the login that no screen of
// hers reads — and `set_priorities` sent it through the colleague resolver,
// which set the priorities of whichever seat it resembled. A login is looked
// up, and a name that is not one is handed back for the chart, UNSETTLED.
func TestANameAddressesTheRecordItsHolderKeeps(t *testing.T) {
	t.Parallel()
	jane := Principal{Kind: KindPerson, Login: "jane.doe", Seat: "jane"}
	admin := Principal{Kind: KindMachine, Login: "token:admin"}
	directory := func() *holdersSpy {
		return &holdersSpy{
			records: map[string]string{
				"jane.doe": "jane", "bo.smith": "bo.smith",
				"token:ci": "ops", "token:admin": "token:admin",
			},
			unseat: map[string]bool{"leaver.person": true},
		}
	}
	for _, c := range []struct {
		name    string
		caller  Principal
		typed   string
		owner   string
		settled bool
		err     error
		lookup  bool
	}{
		{"nothing typed is your own", jane, "", "jane", true, nil, false},
		{"your own login is your own record", jane, "jane.doe", "jane", true, nil, false},
		{"your own seat is your own record", jane, "jane", "jane", true, nil, false},
		{"a bound person's login is their seat's record", admin, "jane.doe",
			"jane", true, nil, true},
		{"an unbound person's login is their own", admin, "bo.smith",
			"bo.smith", true, nil, true},
		{"a bound token's login is its seat's record", admin, "token:ci",
			"ops", true, nil, true},
		{"a login nobody holds names no record", admin, "ghost.person",
			"", false, ErrNoHolder, true},
		{"a holder whose seat is gone names none either", admin, "leaver.person",
			"", false, ErrHolderUnseated, true},
		{"a seat's handle is the chart's to resolve", admin, "dev",
			"dev", false, nil, false},
		{"so are words", admin, "Jane Doe", "Jane Doe", false, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			holders := directory()
			owner, settled, err := OwnerOf(context.Background(), c.caller, c.typed,
				holders, mayLook)
			switch {
			case c.err != nil && !errors.Is(err, c.err):
				t.Fatalf("OwnerOf(%q) = %v, want %v", c.typed, err, c.err)
			case c.err == nil && err != nil:
				t.Fatalf("OwnerOf(%q) = %v", c.typed, err)
			}
			if owner != c.owner || settled != c.settled {
				t.Errorf("OwnerOf(%q) = %q settled=%v, want %q settled=%v",
					c.typed, owner, settled, c.owner, c.settled)
			}
			if asked := len(holders.asked) > 0; asked != c.lookup {
				t.Errorf("OwnerOf(%q) asked the directory = %v, want %v — "+
					"your own names and a seat's handle are not its to answer",
					c.typed, asked, c.lookup)
			}
		})
	}
}

// A DIRECTORY THAT CANNOT SAY IS NEVER READ AS NOBODY, and a surface wired
// without one reads no login literally.
//
// Both are the UNKNOWN arm: "nobody holds it" answered off a directory that
// could not be read is a guess about whose record to write, and a missing
// directory answering the login itself is the defect this function replaced.
func TestADirectoryThatCannotSayIsNeverReadAsNobody(t *testing.T) {
	t.Parallel()
	admin := Principal{Kind: KindMachine, Login: "token:admin"}
	for name, holders := range map[string]Holders{
		"a directory that could not be read": &holdersSpy{err: errors.New("store blip")},
		"no directory at all":                nil,
	} {
		owner, settled, err := OwnerOf(context.Background(), admin, "jane.doe",
			holders, mayLook)
		if err == nil || errors.Is(err, ErrNoHolder) || errors.Is(err, ErrHolderUnseated) {
			t.Errorf("%s: OwnerOf = %q, %v, %v — want the unknown arm", name,
				owner, settled, err)
		}
		if owner != "" || settled {
			t.Errorf("%s: OwnerOf answered %q settled=%v beside an error", name,
				owner, settled)
		}
	}
}

// A LOGIN'S SHAPE IS NEVER A SEAT'S, in either grammar.
func TestALoginShapedNameIsNeverASeat(t *testing.T) {
	t.Parallel()
	for name, login := range map[string]bool{
		"jane.doe": true, "token:ops": true, "ci:release": true,
		"jane": false, "Jane Doe": false, "jane@example.com": false, "": false,
		"Jane.Doe": false,
	} {
		if got := NamesLogin(name); got != login {
			t.Errorf("NamesLogin(%q) = %v, want %v", name, got, login)
		}
	}
}

// A CALLER WHO MAY NOT LOOK NEVER REACHES THE DIRECTORY.
//
// Asked after the lookup, the directory's answers differed by login — nobody
// holds this one, that one's holder cannot be placed on this node — and a
// caller with no authority over anybody read which logins exist off the
// difference. The gate's refusal comes back UNCHANGED, marked as the gate's,
// whatever the directory would have said and whether or not there is one; a
// surface wired with no gate at all cannot say, rather than looking anyway.
func TestACallerWhoMayNotLookNeverReachesTheDirectory(t *testing.T) {
	t.Parallel()
	stranger := Principal{Kind: KindPerson, Login: "pat.nobody"}
	refusal := errors.New("pat.nobody may not read somebody else's queue")
	refuse := func(context.Context, string) error { return refusal }
	for _, c := range []struct {
		name    string
		holders *holdersSpy
	}{
		{"a login somebody holds", &holdersSpy{records: map[string]string{
			"jane.doe": "jane"}}},
		{"a login nobody holds", &holdersSpy{}},
		{"a directory that cannot say", &holdersSpy{err: errors.New("behind")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			owner, settled, err := OwnerOf(context.Background(), stranger,
				"jane.doe", c.holders, refuse)
			var refused *LookRefused
			if !errors.As(err, &refused) || !errors.Is(err, refusal) {
				t.Fatalf("OwnerOf = %v, want the gate's own refusal", err)
			}
			if owner != "" || settled {
				t.Errorf("OwnerOf answered %q settled=%v beside a refusal", owner, settled)
			}
			if len(c.holders.asked) != 0 {
				t.Errorf("the directory was asked %v for a caller who may not look",
					c.holders.asked)
			}
		})
	}

	// NO DIRECTORY AT ALL REFUSES THE SAME WAY, so the answer does not
	// say whether this surface could have looked.
	if _, _, err := OwnerOf(context.Background(), stranger, "jane.doe", nil,
		refuse); !errors.Is(err, refusal) {
		t.Errorf("with no directory wired, OwnerOf = %v, want the gate's refusal", err)
	}

	// AND NO GATE IS NOT "GO AHEAD": it cannot say, and asks nobody.
	holders := &holdersSpy{records: map[string]string{"jane.doe": "jane"}}
	_, _, err := OwnerOf(context.Background(), stranger, "jane.doe", holders, nil)
	if err == nil || errors.Is(err, ErrNoHolder) || errors.Is(err, ErrHolderUnseated) {
		t.Errorf("with no gate wired, OwnerOf = %v, want the unknown arm", err)
	}
	if len(holders.asked) != 0 {
		t.Errorf("with no gate wired, the directory was asked %v", holders.asked)
	}

	// YOUR OWN NAMES, AND A SEAT'S, NEVER ASK THE GATE: neither is
	// somebody else's login, so there is nothing to refuse the looking of.
	for _, typed := range []string{"", "pat.nobody", "dev"} {
		if _, _, err := OwnerOf(context.Background(), stranger, typed, holders,
			refuse); err != nil {
			t.Errorf("OwnerOf(%q) asked the gate: %v", typed, err)
		}
	}
}

// TestAnActorAnswersInTheAPIsSnakeCase holds the wire keys every surface that
// encodes an author shares: an untagged struct answered `Name`, `Kind` and
// `OperatorID`, the only PascalCase keys in the API. A credential the author
// acted under is said beside the name, and a row with none says nothing.
func TestAnActorAnswersInTheAPIsSnakeCase(t *testing.T) {
	cases := []struct {
		name string
		in   Actor
		want string
	}{
		{"with a credential", Actor{Name: "maya", Kind: ActorHuman, OperatorID: "session:0192f00e"},
			`{"name":"maya","kind":"human","operator_id":"session:0192f00e"}`},
		{"without one", Actor{Name: "compactor", Kind: ActorSystem},
			`{"name":"compactor","kind":"system"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(tc.in)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("an actor encodes as %s, want %s", got, tc.want)
			}
			var back Actor
			if err := json.Unmarshal(got, &back); err != nil || back != tc.in {
				t.Fatalf("an actor reads back as %+v (%v), want %+v", back, err, tc.in)
			}
		})
	}
}

// WHAT IS DONE LATER FOR SOMEBODY IS DONE IN THE SAME NAME AS WHAT THEY ASKED FOR: whoever is taken from a record writes under the name,
// the kind and the credential that the record has. An agent asks for nothing that outlasts its turn, and nobody is nobody.
//
// Mutation: lose the credential, take a machine for a person, or a person without a seat for a machine.
func TestWhoARecordNamesWritesUnderThatName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		a    Actor
		kind Kind
	}{
		"a person with a seat":                 {Actor{Name: "founder", Kind: ActorHuman, OperatorID: "jane.doe"}, KindPerson},
		"a person without one":                 {Actor{Name: "jane.doe", Kind: ActorOperator, OperatorID: "jane.doe"}, KindPerson},
		"a person without one, over a session": {Actor{Name: "jane.doe", Kind: ActorOperator, OperatorID: "session:jane"}, KindPerson},
		"a machine":                            {Actor{Name: "ci:release", Kind: ActorOperator, OperatorID: "ci:release"}, KindMachine},
		"a machine, over a token": {Actor{Name: "ci:release", Kind: ActorOperator,
			OperatorID: "0192f00d-0000-7000-8000-00000000000a"}, KindMachine},
		"the engine": {Actor{Name: "node-7", Kind: ActorSystem, OperatorID: "node-7"}, KindEngine},
	} {
		p, err := PrincipalOf(tc.a, GrantAdmin)
		if err != nil || ActorFor(p) != tc.a || p.Kind != tc.kind || !p.Can(GrantAdmin) {
			t.Errorf("%s is %+v (%v), which writes as %+v, want %+v of a %s", name, p, err, ActorFor(p), tc.a, tc.kind)
		}
	}
	for name, a := range map[string]Actor{
		"an agent":        {Name: "backend-lead", Kind: ActorAgent},
		"nobody":          {Kind: ActorHuman, OperatorID: "jane.doe"},
		"an unknown kind": {Name: "jane.doe", Kind: "robot", OperatorID: "jane.doe"},
	} {
		if p, err := PrincipalOf(a, GrantAdmin); !errors.Is(err, ErrInvalidPrincipal) {
			t.Errorf("%s is %+v (%v), want nobody", name, p, err)
		}
	}
}
