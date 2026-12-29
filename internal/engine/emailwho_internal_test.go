package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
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

// emailWho IS WHO THE DOOR OF A MAIL SERVER ASKS about the company.
var _ door.Company = (*emailWho)(nil)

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
	return e, newEmailWho(e)
}

// AN EMAIL MAY COME ONLY WHILE ALL OF THIS HOLDS, each asked at the very moment: the server isn't going
// down, its tests have the door open, it takes on work, the company has email, and what an email
// starts can reach the company's streams.
//
// Mutations, each red: leave out any of them.
func TestWhenAnEmailMayCome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		breaks func(e *Engine)
		says   string // empty for a yes
	}{
		"all of it holds":              {func(*Engine) {}, ""},
		"it goes down":                 {func(e *Engine) { e.shuttingDown.Store(true) }, "going down"},
		"a test says no":               {func(e *Engine) { e.email.server.state = coord.MailShut }, "a test of this mail server"},
		"it takes on no work":          {func(e *Engine) { e.SetAdmits(func() bool { return false }) }, "takes on no work"},
		"somebody stopped email":       {func(e *Engine) { e.adoptEmailStop(t.Context(), &coord.EmailStop{By: "jane-doe"}) }, "Email is stopped"},
		"the streams are out of reach": {func(e *Engine) { e.backends.Queue = pathsOf{data: errors.New("silent")} }, "the data path"},
	} {
		e := emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		e.adoptEmailStop(t.Context(), nil)
		e.adoptCompanyHold(t.Context(), nil)
		e.email.server.state, e.backends.Queue = coord.MailOpen, pathsOf{}
		tc.breaks(e)
		if err := newEmailWho(e).Now(t.Context()); (err == nil) != (tc.says == "") || err != nil && !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: an email may come, but for %v; want %q", name, err, tc.says)
		}
	}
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

// THE OTHER SERVERS ARE ASKED ONCE IN A WHILE, however many addresses a stranger tries, and not
// once for good: a newer Crewlet that joins is seen.
//
// Mutation: ask them for every address, or never again.
func TestTheOtherServersAreAskedOnceInAWhile(t *testing.T) {
	t.Parallel()
	e, who := newestServer(t, twoAgentsDoc)
	now := time.Now()
	who.carried.now = func() time.Time { return now }
	saysNobody := func() bool {
		_, err := who.Target(t.Context(), mailAddress(t, "carl@agents.example.com"))
		return errors.Is(err, email.ErrNobody)
	}
	first := saysNobody()
	fleetOf(t, e, map[string]*coord.NodeStatusRecord{"node-b": {Mail: &coord.MailStatus{Carries: emailCarries() + 1, State: coord.MailOpen}}})
	now = now.Add(emailBuildsFor - time.Second)
	if again, asked := saysNobody(), who.carried.reads.Load(); !first || !again || asked != 1 {
		t.Errorf("two questions within %s are answered with nobody: %t and %t, and the servers were asked %d times, want once",
			emailBuildsFor, first, again, asked)
	}
	now = now.Add(2 * time.Second)
	if saysNobody() {
		t.Error("a server says that an address is nobody's though a newer Crewlet has joined")
	}
}

// gatedLeases can't be listed before its test says so.
type gatedLeases struct {
	coord.Backend
	listed chan struct{}
}

func (l gatedLeases) ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error) {
	select {
	case <-l.listed:
		return l.Backend.ListLive(ctx, class)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// NO QUESTION HANGS ON ANOTHER ONE'S. While the other servers can't be listed, which domains are
// the company's own is answered all the same, and a stranger who hangs up ends the listing for
// nobody else who waits for it.
//
// Mutation: hold one lock for both, or list with the context of whoever asked first.
func TestAStrangerWhoHangsUpFailsNobodyElse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e, who := newestServer(t, twoAgentsDoc)
		slow := gatedLeases{e.backends.Coord, make(chan struct{})}
		e.backends.Coord = slow
		asks := func(ctx context.Context) chan error {
			told := make(chan error, 1)
			go func() {
				_, err := who.Target(ctx, mailAddress(t, "carl@agents.example.com"))
				told <- err
			}()
			synctest.Wait()
			return told
		}
		ctx, hangUp := context.WithCancel(t.Context())
		stranger, other := asks(ctx), asks(t.Context())
		hangUp()
		if err := <-stranger; !errors.Is(err, context.Canceled) {
			t.Errorf("whoever hung up is told %v, want that they did", err)
		}
		if _, err := who.Own(t.Context()); !errors.Is(err, errNoCoreRuntime) {
			t.Errorf("the company's own domains are asked with %v, want this node's own answer, that it has no accounts", err)
		}
		close(slow.listed)
		if err := <-other; !errors.Is(err, email.ErrNobody) {
			t.Errorf("whoever waited on is told %v, want that nobody has the address", err)
		}
	})
}

// companyOfPeople is a whole node whose company has two agents, with a seat for each of people,
// and an account in it where they have an address.
func companyOfPeople(t *testing.T, people map[string]string) (*Engine, map[string]string) {
	t.Helper()
	doc := strings.Replace(twoAgentsDoc, "enabled: true", "enabled: false", 1)
	for seat := range people {
		doc += "  - {name: " + seat + ", handle: " + seat + ", kind: human}\n"
	}
	e := newSandboxNodeWith(t, parseCompany(t, doc), func(*Options) {})
	ids := map[string]string{}
	for seat, address := range people {
		if address != "" {
			ids[seat] = join(t, e, iamdomain.Creation{Kind: iam.KindPerson, Email: address, Login: "login." + seat, Seat: seat})
		}
	}
	return e, ids
}

// join adds an account to e's company, which is active, and answers its id.
func join(t *testing.T, e *Engine, c iamdomain.Creation) string {
	t.Helper()
	c.PersonID, c.Stage, c.Name = uuid.Must(uuid.NewV7()).String(), iam.StageActive, "Somebody"
	if c.Kind == iam.KindPerson {
		c.LinkExpiresAt = e.FleetTime().DeadlineIn(time.Hour)
	}
	c.OpID, c.Reason = statelog.NewOpID(time.Now(), "case"), "a case"
	if _, err := e.IAMWriter().Create(t.Context(), c); err != nil {
		t.Fatalf("add %s: %v", c.Email, err)
	}
	return c.PersonID
}

// from is an email whose writer both proofs prove, unless the case says otherwise.
func from(t *testing.T, address string) mailproof.Result {
	t.Helper()
	proof := mailproof.Proof{Verdict: mailproof.VerdictPass, Aligned: mailproof.Yes}
	return mailproof.Result{Writer: mailAddress(t, address), Name: "Dana Founder", Proven: mailproof.Yes, Both: mailproof.Yes,
		SPF: proof, Signatures: []mailproof.Proof{proof}}
}

// is wants whoever wrote p to maya and sent it there now to be somebody, once this node's rows hold
// what was just written.
func (w *emailWho) is(t *testing.T, p mailproof.Result, want email.Party) {
	t.Helper()
	w.isAs(t, p, "", want)
}

// isAs is [emailWho.is] of an email that has a doubt against that.
func (w *emailWho) isAs(t *testing.T, p mailproof.Result, doubt email.Doubt, want email.Party) {
	t.Helper()
	var got email.Party
	waitFor(t, "the accounts to be read", func() bool {
		var err error
		got, err = w.Writer(t.Context(), email.Target{Agent: "maya"}, p, doubt)
		return err == nil
	})
	if want.Address, want.Name = p.Writer, p.Name; got != want {
		t.Errorf("whoever wrote as %s with the doubt %q is %+v, want %+v", p.Writer, doubt, got, want)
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
	who := newEmailWho(e)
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

// sits wants whoever is in seat to act or not, by the account who, as the turn of an email asks for it.
func sits(t *testing.T, e *Engine, seat, who string, acts bool) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the seat %s to act (%v) by %q", seat, acts, who), func() bool {
		account, may, err := e.emailPeople().In(t.Context(), seat)
		return err == nil && account == who && may == acts
	})
}

// ONLY SOMEBODY ACTIVE WITH BOTH PROOFS IS ONE OF YOUR PEOPLE. One proof alone can be brought
// about by others, so with one a person is an outsider for that reason, as is somebody who was suspended, or
// whose seat the company has given up or to an agent, and a machine that has an address. The
// same people are in their seats as a turn starts, and there an agent acts too, as somebody does
// whom the chart knows and who has no account. Where the second proof can't be told now,
// or this node's copy of the accounts is wrong, nobody is taken for either: the email comes
// again.
//
// Mutation: ask for one proof, take an account for a person whatever it is and stands for, take
// a seat that this server's settings lack for one that is given up, or read "can't tell" as a no.
func TestOnlySomebodyActiveWithBothProofsIsYourPerson(t *testing.T) {
	t.Parallel()
	people := map[string]string{"dana": "dana@example.com", "omar": "omar@example.com", "kim": "kim@example.com", "lee": ""}
	e, ids := companyOfPeople(t, people)
	who := newEmailWho(e)
	outsider := func(proof string) email.Party { return email.Party{Who: email.WhoOutsider, Proof: proof} }
	halfProven := func(proof string) email.Party {
		return email.Party{Who: email.WhoOutsider, Proof: proof, Doubt: email.DoubtProof}
	}
	for seat, id := range ids {
		who.is(t, from(t, people[seat]), email.Party{Who: email.WhoPerson, Seat: seat, Proof: "SPF and DKIM"})
		if account, at, err := e.emailPeople().At(t.Context(), mailAddress(t, people[seat])); err != nil || account != id || at != seat {
			t.Errorf("%s belongs to %q in the seat %q (%v), want %s in %s", people[seat], account, at, err, id, seat)
		}
		sits(t, e, seat, id, true)
	}
	sits(t, e, "maya", "", true) // An agent.
	sits(t, e, "lee", "", true)
	join(t, e, iamdomain.Creation{Kind: iam.KindMachine, Email: "robot@example.com", Login: "ci:robot", Seat: "lee"})
	who.is(t, from(t, "robot@example.com"), outsider("SPF and DKIM"))

	signed := from(t, "dana@example.com")
	signed.Both, signed.SPF.Verdict = mailproof.No, mailproof.VerdictNone
	who.is(t, signed, halfProven("DKIM"))
	listed := from(t, "dana@example.com")
	listed.Both, listed.Signatures = mailproof.No, nil
	who.is(t, listed, halfProven("SPF"))
	unsure := from(t, "dana@example.com")
	unsure.Both = mailproof.Unknown
	if got, err := who.Writer(t.Context(), email.Target{Agent: "maya"}, unsure, ""); err == nil {
		t.Errorf("where the second proof can't be told dana's email is from %+v, want that it comes again", got)
	}
	unsure = from(t, "carl@example.com")
	unsure.Both = mailproof.Unknown
	who.is(t, unsure, outsider("SPF and DKIM")) // Nobody of the company, whatever the proof says.

	if _, err := e.IAMWriter().SetStage(t.Context(), ids["omar"], iam.StageSuspended, statelog.NewOpID(time.Now(), "case"), "left"); err != nil {
		t.Fatalf("suspend omar: %v", err)
	}
	who.is(t, from(t, "omar@example.com"), outsider("SPF and DKIM"))
	sits(t, e, "omar", "", false)

	runs := e.Company()
	for name, doc := range map[string]string{"gone": twoAgentsDoc, "an agent's": twoAgentsDoc + "  - {name: Kim, llm: big}\n"} {
		t.Logf("kim's seat is %s", name)
		old := *runs
		old.Org = seatedEmailCompany(t, doc).Org
		changed := old
		e.epoch.current.Store(&old)
		// A SERVER THAT IS BEHIND says no to nobody, since the newest settings may have the seat.
		changed.ActivatedAt = activate(t, e.backends.Fleet, "rev of a seat that is "+name).At
		if got, err := who.Writer(t.Context(), email.Target{Agent: "maya"}, from(t, "kim@example.com"), ""); !errors.As(err, new(*errBehindFleet)) {
			t.Errorf("on a server that is behind kim is %+v (%v), want that their email comes again", got, err)
		}
		if account, seat, err := e.emailPeople().At(t.Context(), mailAddress(t, "kim@example.com")); err == nil {
			t.Errorf("on a server that is behind the address is %s's in the seat %q", account, seat)
		}
		isAgent := name == "an agent's"
		if account, acts, err := e.emailPeople().In(t.Context(), "kim"); isAgent != (err == nil) {
			t.Errorf("on a server that is behind %q acts in kim's seat (%v): %v", account, acts, err)
		}
		e.epoch.current.Store(&changed)
		who.is(t, from(t, "kim@example.com"), outsider("SPF and DKIM"))
		sits(t, e, "kim", "", isAgent)
	}
	e.epoch.current.Store(runs)

	// WHAT CAN'T BE READ IS NO STRANGER.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := who.Writer(ctx, email.Target{Agent: "maya"}, from(t, "dana@example.com"), ""); err == nil {
		t.Errorf("where the accounts can't be read dana's email is from %+v, want that it comes again", got)
	}
	waitFor(t, "a wrong copy of the accounts to be asked nothing", func() bool {
		e.local.mu.Lock()
		e.local.slot.held = heldVerdict{at: e.local.now(), copyVerdict: wrongOn(iamdomain.Domain{}.Name())}
		e.local.mu.Unlock()
		_, err := who.Writer(t.Context(), email.Target{Agent: "maya"}, from(t, "dana@example.com"), "")
		return err != nil
	})
}

// BOTH PROOFS HOLD ON A COPY TOO, so where something speaks against it that they sent the email here
// now a colleague is an outsider, with that reason. Nobody has to wait for a proof then that would
// change nothing. Of whoever is none of the company's people there is no such reason to tell.
//
// Mutation: go by the proofs alone, look at them before the doubt, or tell the reason of anybody.
func TestAColleagueWhoseEmailCanBeACopyIsAnOutsider(t *testing.T) {
	t.Parallel()
	e, _ := companyOfPeople(t, map[string]string{"dana": "dana@example.com"})
	who, unsure := newEmailWho(e), from(t, "dana@example.com")
	unsure.Both = mailproof.Unknown
	for _, doubt := range email.Doubts {
		want := email.Party{Who: email.WhoOutsider, Proof: "SPF and DKIM", Doubt: doubt}
		who.isAs(t, from(t, "dana@example.com"), doubt, want)
		if got, err := who.Writer(t.Context(), email.Target{Agent: "maya"}, unsure, doubt); err != nil || got.Who != email.WhoOutsider || got.Doubt != doubt {
			t.Errorf("with the doubt %q, and one proof that can't be told now, dana is %+v (%v)", doubt, got, err)
		}
		who.isAs(t, from(t, "tom@client.example"), doubt, email.Party{Who: email.WhoOutsider, Proof: "SPF and DKIM"})
	}
}

// settingsCome is a fleet whose server takes up the newest settings as it asks which they are.
type settingsCome struct {
	sharedFleet
	takeUp func()
}

func (f settingsCome) Target(ctx context.Context) (coord.Activation, bool, error) {
	f.takeUp()
	return f.sharedFleet.Target(ctx)
}

// A SEAT THAT CAME THIS MOMENT IS NO SEAT THAT WAS GIVEN UP: a server that lacks it asks whether it runs the
// newest settings, and takes them up meanwhile. So it is looked up once more, by those.
//
// Mutation: go by what was looked up before.
func TestASeatThatCameThisMomentIsThere(t *testing.T) {
	t.Parallel()
	e, _ := newestServer(t, twoAgentsDoc)
	newest := *e.Company()
	newest.Org = seatedEmailCompany(t, twoAgentsDoc+"  - {name: Kim, llm: big}\n").Org
	e.backends.Fleet = settingsCome{e.backends.Fleet, func() { e.epoch.current.Store(&newest) }}
	if account, acts, err := e.emailPeople().In(t.Context(), "kim"); err != nil || !acts || account != "" {
		t.Errorf("whoever is in a seat that came this moment may act: %v, by %q (%v)", acts, account, err)
	}
	if _, acts, err := e.emailPeople().In(t.Context(), "carl"); err != nil || acts {
		t.Errorf("whoever is in a seat that nobody knows may act: %v (%v)", acts, err)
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
	if own := ownDomains([]string{"agents.acme.co.uk", "gmail.com", "acme.co.uk", "mail.acme.onmicrosoft.com"}); !slices.Equal(own,
		[]string{"acme.co.uk", "acme.onmicrosoft.com"}) {
		t.Errorf("the company's own domains are %v, want the one its people registered and its name at the service", own)
	}
	e, ids := companyOfPeople(t, map[string]string{"dana": "dana@gmail.com", "omar": "omar@mail.acme.co.uk", "kim": "kim@client.example"})
	owns := func(who *emailWho, want ...string) bool {
		own, err := who.Own(t.Context())
		return err == nil && slices.Equal(own, want)
	}
	waitFor(t, "the domains of the people and the agents", func() bool {
		return owns(newEmailWho(e), "acme.co.uk", "client.example", "example.com")
	})
	who, now := newEmailWho(e), time.Now()
	who.people.now = func() time.Time { return now }
	first := owns(who, "acme.co.uk", "client.example", "example.com")
	if _, err := e.IAMWriter().SetStage(t.Context(), ids["kim"], iam.StageSuspended, statelog.NewOpID(time.Now(), "case"), "left"); err != nil {
		t.Fatalf("suspend kim: %v", err)
	}
	waitFor(t, "the domain of somebody who left to go", func() bool {
		return owns(newEmailWho(e), "acme.co.uk", "example.com")
	})
	// A SERVER GOES BY WHAT IT READ FOR A WHILE, and not for good.
	now = now.Add(emailDomainsFor - time.Second)
	if again, read := owns(who, "acme.co.uk", "client.example", "example.com"), who.people.reads.Load(); !first || !again || read != 1 {
		t.Errorf("two questions within %s are answered with the same domains: %t and %t, and the people were read %d times, want once",
			emailDomainsFor, first, again, read)
	}
	now = now.Add(2 * time.Second)
	if !owns(who, "acme.co.uk", "example.com") {
		t.Error("the domain of somebody who left is still one of the company's own later")
	}
}

// THE DOMAIN OF EVERY ACTIVE PERSON IS YOUR OWN, however many they are, and a machine's is not. An
// address that can't be opened is left out, since its key may be gone for good and every email
// would be kept out for it, whoever wrote. Rows that can't be read are an error all the same.
//
// Mutation: read the first page alone, count a machine's, give up at an address that can't be
// opened, or leave out what the store didn't answer.
func TestEveryPersonsDomainIsYourOwn(t *testing.T) {
	t.Parallel()
	people, want := map[string]string{}, []string{"example.com"}
	for n := range iamdomain.DefaultPageSize + 1 {
		seat := fmt.Sprintf("p%02d", n)
		people[seat] = "somebody@" + seat + ".example"
		want = append(want, seat+".example")
	}
	e, ids := companyOfPeople(t, people)
	join(t, e, iamdomain.Creation{Kind: iam.KindMachine, Email: "robot@machine.example", Login: "ci:robot"})
	owns := func(want []string) {
		t.Helper()
		var own []string
		var err error
		defer func() {
			if t.Failed() {
				t.Errorf("the company's own domains are %v (%v), want %v", own, err, want)
			}
		}()
		waitFor(t, "the domains of everybody", func() bool {
			own, err = newEmailWho(e).Own(t.Context())
			return err == nil && slices.Equal(own, want)
		})
	}
	owns(want)
	if err := e.core.Load().log.estate().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE iam_people SET email_sealed = 'damaged' WHERE id = ?`, ids["p07"])
		return err
	}); err != nil {
		t.Fatalf("damage the address of one of them: %v", err)
	}
	owns(slices.DeleteFunc(want, func(domain string) bool { return domain == "p07.example" }))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := (emailAccounts{e}).domains(ctx); err == nil {
		t.Errorf("where the people can't be read their domains are %v, want an error", got)
	}
}
