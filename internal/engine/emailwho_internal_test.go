package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// peopleAndAgentsDoc is a company with two agents, and three people who have seats.
const peopleAndAgentsDoc = twoAgentsDoc + `  - {name: Dana Founder, handle: dana, kind: human}
  - {name: Omar Ali, handle: omar, kind: human}
  - {name: Kim Lee, handle: kim, kind: human}
`

// emailWho IS WHO THE DOOR OF A MAIL SERVER ASKS, but for whether an email may come at this
// moment, which its server knows by itself.
var _ door.Company = struct {
	*emailWho
	mayCome
}{}

type mayCome interface {
	Now(ctx context.Context) error
}

func mailAddress(t *testing.T, text string) mailtext.Address {
	t.Helper()
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		t.Fatalf("%s is no address: %v", text, err)
	}
	return a
}

// newestServer is a mail server that runs the settings the fleet is to run, as c is, and its
// answers.
func newestServer(t *testing.T, doc string) (*Engine, *emailWho) {
	t.Helper()
	e := emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, doc))
	e.email.book = newSharedBook()
	e.Company().ActivatedAt = activate(t, e.backends.Fleet, "rev-1").At
	return e, &emailWho{engine: e}
}

// ONLY AGENTS HAVE AN ADDRESS at the company's mail domain, each the one its handle makes,
// however it is written. A person with a seat has none here, and neither has a name with a
// tag. A return address leads to the email that it was made for.
//
// Mutation: look the name up among all seats, or drop a tag from it.
func TestOnlyAgentsHaveAnAddress(t *testing.T) {
	t.Parallel()
	e, who := newestServer(t, peopleAndAgentsDoc)
	shared := e.email.book.(*sharedBook)
	s := &mailLoop{T: t, e: e, book: shared}
	in := s.takes(email.WhoPerson, "maya")
	out, err := shared.Write(t.Context(), email.Draft{ID: uuid.Must(uuid.NewV7()), Answers: in, Agent: "maya",
		Body: email.Body{Text: "Answer.", Bytes: []byte("finished")}})
	if err != nil {
		t.Fatal(err)
	}
	draft, _, err := shared.List(t.Context(), email.Filter{ID: out.ID})
	if err != nil || len(draft) != 1 {
		t.Fatalf("maya's answer is in the book %d times: %v", len(draft), err)
	}
	for to, want := range map[string]email.Target{
		"maya@agents.example.com":                              {Agent: "maya"},
		"Ben@Agents.Example.COM":                               {Agent: "ben"},
		draft[0].Return.String():                               {Returned: out.ID},
		"dana@agents.example.com":                              {}, // a person
		"carl@agents.example.com":                              {}, // nobody
		"maya+x@agents.example.com":                            {},
		"engine.aaaaaaaaaaaaaaaaaaaaaaaaaa@agents.example.com": {}, // no email's
	} {
		got, err := who.Target(t.Context(), mailAddress(t, to))
		if wantErr := want == (email.Target{}); got != want || errors.Is(err, email.ErrNobody) != wantErr || err != nil != wantErr {
			t.Errorf("%s stands for %+v (%v), want %+v", to, got, err, want)
		}
	}
	// ANOTHER DOMAIN is one that this server's settings don't know yet, or no longer.
	if got, err := who.Target(t.Context(), mailAddress(t, "maya@example.com")); err == nil || errors.Is(err, email.ErrNobody) {
		t.Errorf("an address at another domain stands for %+v (%v), want that it can't be told now", got, err)
	}
}

// POSTMASTER AND ABUSE REACH THE AGENT THE COMPANY NAMED, as every mail domain has to have
// them. Where the settings name none, an email to them can't be taken now: a no for good
// would be one that no mail domain may give.
//
// Mutation: look the two up among the agents, or answer that nobody has them.
func TestPostmasterReachesTheAgentYouNamed(t *testing.T) {
	t.Parallel()
	_, who := newestServer(t, twoAgentsDoc)
	for _, to := range []string{"postmaster@agents.example.com", "Abuse@agents.example.com"} {
		if got, err := who.Target(t.Context(), mailAddress(t, to)); err != nil || got != (email.Target{Agent: "maya", Postmaster: true}) {
			t.Errorf("%s stands for %+v (%v), want maya as postmaster", to, got, err)
		}
	}
	_, who = newestServer(t, strings.Replace(twoAgentsDoc, "postmaster: maya", "postmaster: carl", 1))
	if got, err := who.Target(t.Context(), mailAddress(t, "postmaster@agents.example.com")); err == nil || errors.Is(err, email.ErrNobody) {
		t.Errorf("where no agent reads it postmaster stands for %+v (%v), want that it can't be taken now", got, err)
	}
}

// AN OLD SERVER NEVER SAYS THAT AN ADDRESS IS NOBODY'S. The other mail server would give up
// on an agent that was added a moment ago. A server is old whose settings are not the ones
// the fleet is to run, or that can't tell, and so is one beside a newer Crewlet. Whom it
// knows it knows all the same.
//
// Mutation: answer from the settings that the server runs, leave out what the other servers
// carry, or read a store that is away as nothing newer.
func TestAnOldServerNeverSaysNoSuchAddress(t *testing.T) {
	t.Parallel()
	carries := func(n int) *coord.NodeStatusRecord {
		return &coord.NodeStatusRecord{Mail: &coord.MailStatus{Carries: n, State: coord.MailOpen}}
	}
	for name, tc := range map[string]struct {
		change func(e *Engine)
		nobody bool
	}{
		"the newest settings": {func(*Engine) {}, true},
		"beside its like":     {func(e *Engine) { fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": carries(emailCarries())}) }, true},
		"beside a newer Crewlet": {func(e *Engine) {
			fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": carries(emailCarries() + 1)})
		}, false},
		"settings that came since":         {func(e *Engine) { activate(t, e.backends.Fleet, "rev-2") }, false},
		"settings nobody made the fleet's": {func(e *Engine) { e.backends.Fleet = coordmem.NewFleet() }, false},
		"no store to ask":                  {func(e *Engine) { e.backends.Fleet = nil }, false},
		"servers that can't be listed": {func(e *Engine) {
			e.backends.Coord = deafLeases{e.backends.Coord, errors.New("nobody answers")}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, who := newestServer(t, twoAgentsDoc)
			tc.change(e)
			if got, err := who.Target(t.Context(), mailAddress(t, "carl@agents.example.com")); err == nil || errors.Is(err, email.ErrNobody) != tc.nobody {
				t.Errorf("carl stands for %+v (%v), want a no for good: %t", got, err, tc.nobody)
			}
			if got, err := who.Target(t.Context(), mailAddress(t, "maya@agents.example.com")); err != nil || got.Agent != "maya" {
				t.Errorf("maya stands for %+v (%v), want her", got, err)
			}
		})
	}
}

// companyOfPeople is a whole node whose company has two agents, with an account for each of
// people, their address by their seat.
func companyOfPeople(t *testing.T, people map[string]string) (*Engine, map[string]string) {
	t.Helper()
	doc := strings.Replace(peopleAndAgentsDoc, "enabled: true", "enabled: false", 1)
	e := newSandboxNodeWith(t, parseCompany(t, doc), func(*Options) {})
	ids := map[string]string{}
	for seat, address := range people {
		ids[seat] = uuid.Must(uuid.NewV7()).String()
		if _, err := e.IAMWriter().Create(t.Context(), iamdomain.Creation{PersonID: ids[seat], Kind: iam.KindPerson,
			Stage: iam.StageActive, Name: "Somebody", Email: address, Login: "login." + seat, Seat: seat,
			LinkExpiresAt: e.FleetTime().DeadlineIn(time.Hour), OpID: statelog.NewOpID(time.Now(), "case"), Reason: "a case"}); err != nil {
			t.Fatalf("add %s: %v", address, err)
		}
	}
	return e, ids
}

// from is an email whose writer both proofs prove, unless the case says otherwise.
func from(t *testing.T, address string) mailproof.Result {
	t.Helper()
	proof := mailproof.Proof{Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
	return mailproof.Result{Writer: mailAddress(t, address), Name: "Dana Founder", Proven: mailproof.Yes, Both: mailproof.Yes,
		SPF: proof, Signatures: []mailproof.Proof{proof}}
}

// is wants whoever wrote p to be somebody, once this node's rows hold what was just written.
func (w *emailWho) is(t *testing.T, p mailproof.Result, want email.Party) {
	t.Helper()
	var got email.Party
	waitFor(t, "the accounts to be read", func() bool {
		var err error
		got, err = w.Writer(t.Context(), email.Target{Agent: "maya"}, p)
		return err == nil
	})
	if want.Address, want.Name = p.Writer, p.Name; got != want {
		t.Errorf("whoever wrote as %s is %+v, want %+v", p.Writer, got, want)
	}
}

// WHAT PROVES A WRITER SPEAKS FOR THEIR DOMAIN. SPF passes for whoever sent the email, which can
// be a service of the writer's or anybody who sends it on, and that proves the service alone.
//
// Mutation: go by the verdict alone.
func TestAnAgentIsToldOnlyWhatProvesTheWriter(t *testing.T) {
	t.Parallel()
	holds := mailproof.Proof{Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
	another := mailproof.Proof{Verdict: mailproof.VerdictPass, Aligned: mailproof.No}
	fails := mailproof.Proof{Verdict: mailproof.VerdictFail, Aligned: mailproof.Yes}
	for want, p := range map[string]mailproof.Result{
		"SPF and DKIM": {SPF: holds, Signatures: []mailproof.Proof{another, holds}},
		"DKIM":         {SPF: another, Signatures: []mailproof.Proof{fails, holds}},
		"SPF":          {SPF: holds, Signatures: []mailproof.Proof{another, fails}},
		"":             {SPF: another, Signatures: []mailproof.Proof{another}},
	} {
		if got := provenBy(p); got != want {
			t.Errorf("SPF %+v with the signatures %+v is told as %q, want %q", p.SPF, p.Signatures, got, want)
		}
	}
}

// A PERSON IS KNOWN ONLY BY THE VERY ADDRESS that is theirs. The one with a tag is not: a
// list or a shared address can stand behind it, although a sign-in takes the two for one.
// Nor are a name like theirs and their name at another domain.
//
// Mutation: go by the row that the address's hash leads to.
func TestAPersonIsKnownOnlyByTheExactAddress(t *testing.T) {
	t.Parallel()
	e, _ := companyOfPeople(t, map[string]string{"dana": "dana.founder@example.com", "omar": "omar+work@example.com"})
	who := &emailWho{engine: e}
	const both = "SPF and DKIM"
	for address, seat := range map[string]string{
		"dana.founder@example.com":              "dana",
		"Dana.Founder@Example.COM":              "dana",
		"omar+work@example.com":                 "omar",
		"dana.founder+list@example.com":         "",
		"omar@example.com":                      "",
		"danafounder@example.com":               "",
		"dana.founder@mail.example.com":         "",
		"dana.founder@example.com.test.example": "",
	} {
		want := email.Party{Who: email.WhoOutsider, Proof: both}
		if seat != "" {
			want = email.Party{Who: email.WhoPerson, Seat: seat, Proof: both}
		}
		who.is(t, from(t, address), want)
	}
}

// ONLY SOMEBODY ACTIVE WITH BOTH PROOFS IS ONE OF YOUR PEOPLE. One proof alone can be brought
// about by others, so with one a person is an outsider, as is somebody who was suspended, or
// whose seat the company has given up. Where the second proof can't be told now, nobody is
// taken for either: the email comes again.
//
// Mutation: ask for one proof, take a person for one whatever stands of them, or read "can't
// tell" as a no.
func TestOnlySomebodyActiveWithBothProofsIsYourPerson(t *testing.T) {
	t.Parallel()
	e, ids := companyOfPeople(t, map[string]string{"dana": "dana@example.com", "omar": "omar@example.com", "kim": "kim@example.com"})
	who := &emailWho{engine: e}
	outsider := func(proof string) email.Party { return email.Party{Who: email.WhoOutsider, Proof: proof} }
	for _, seat := range []string{"dana", "omar", "kim"} {
		who.is(t, from(t, seat+"@example.com"), email.Party{Who: email.WhoPerson, Seat: seat, Proof: "SPF and DKIM"})
	}

	signed := from(t, "dana@example.com")
	signed.Both, signed.SPF.Verdict = mailproof.No, mailproof.VerdictNone
	who.is(t, signed, outsider("DKIM"))
	listed := from(t, "dana@example.com")
	listed.Both, listed.Signatures = mailproof.No, nil
	who.is(t, listed, outsider("SPF"))
	unsure := from(t, "dana@example.com")
	unsure.Both = mailproof.Unknown
	if got, err := who.Writer(t.Context(), email.Target{Agent: "maya"}, unsure); err == nil {
		t.Errorf("where the second proof can't be told dana's email is from %+v, want that it comes again", got)
	}
	unsure = from(t, "carl@example.com")
	unsure.Both = mailproof.Unknown
	who.is(t, unsure, outsider("SPF and DKIM")) // Nobody of the company, whatever the proof says.

	if _, err := e.IAMWriter().SetStage(t.Context(), ids["omar"], iam.StageSuspended, statelog.NewOpID(time.Now(), "case"), "left"); err != nil {
		t.Fatalf("suspend omar: %v", err)
	}
	who.is(t, from(t, "omar@example.com"), outsider("SPF and DKIM"))

	without := *e.Company()
	without.Org = seatedEmailCompany(t, twoAgentsDoc).Org
	e.epoch.current.Store(&without)
	who.is(t, from(t, "kim@example.com"), outsider("SPF and DKIM"))
	e.epoch.current.Store(seatedEmailCompany(t, peopleAndAgentsDoc))

	// WHAT CAN'T BE READ IS NO STRANGER.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := who.Writer(ctx, email.Target{Agent: "maya"}, from(t, "dana@example.com")); err == nil {
		t.Errorf("where the accounts can't be read dana's email is from %+v, want that it comes again", got)
	}
}

// A MAIL SERVICE IS NEVER YOUR OWN DOMAIN, though half of the company has an address there:
// whoever writes from it would need both proofs, as only your own people do. Neither is a
// domain where every customer of a service has a name, only your name there. Your own are the
// domain somebody registered that your agents' is below, and those of your active people.
//
// Mutation: leave the services in, take the agents' domain as it stands, go by whoever
// registered a domain, or count somebody who was suspended.
func TestAMailServiceIsNeverYourOwnDomain(t *testing.T) {
	t.Parallel()
	if own := ownDomains([]string{"agents.acme.co.uk", "Gmail.com", "acme.co.uk", "mail.acme.onmicrosoft.com"}); !slices.Equal(own,
		[]string{"acme.co.uk", "acme.onmicrosoft.com"}) {
		t.Errorf("the company's own domains are %v, want the one its people registered and its name at the service", own)
	}
	e, ids := companyOfPeople(t, map[string]string{"dana": "dana@gmail.com", "omar": "omar@mail.acme.co.uk", "kim": "kim@client.example"})
	owns := func(who *emailWho, want ...string) func() bool {
		return func() bool {
			own, err := who.Own(t.Context())
			return err == nil && slices.Equal(own, want)
		}
	}
	waitFor(t, "the domains of the people and the agents", func() bool {
		return owns(&emailWho{engine: e}, "acme.co.uk", "client.example", "example.com")()
	})
	if _, err := e.IAMWriter().SetStage(t.Context(), ids["kim"], iam.StageSuspended, statelog.NewOpID(time.Now(), "case"), "left"); err != nil {
		t.Fatalf("suspend kim: %v", err)
	}
	waitFor(t, "the domain of somebody who left to go", func() bool {
		return owns(&emailWho{engine: e}, "acme.co.uk", "example.com")()
	})
}
