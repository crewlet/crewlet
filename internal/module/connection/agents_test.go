package connection_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// staffed is the desk with all a module may ask, make and find for an agent.
var staffed = strings.Replace(moduletest.Desk, `  settings:
    token: {kind: secret, label: Personal token}
  check:
    get: "{company.url}/api/me"
    account: {id: id}
`, `  steps:
    - Under [{agent.name}](https://desk.example.com/{company.country}/{company.plan.page}/{agent.handle}?to={agent.queue}), on the {company.plan} plan in {company.country}, create a token for {agent.queue}.
  settings:
    backup: {kind: secret, label: Backup token, optional: true}
    queue: {kind: text, label: Queue, optional: true, shape: {pattern: "[a-z]+", says: small letters}}
    token: {kind: secret, label: Personal token}
  keeps:
    hook: {secret: true, make: token}
    mailbox: {label: Mailbox}
  check:
    get: "{company.url}/api/me"
    expires: ends_at
    account: {id: id, name: name, also: [login, email]}
    keeps: {mailbox: mailbox}
  box: {env: {DESK_QUEUE: "{agent.queue}", DESK_BACKUP: "{agent.backup}", DESK_HOOK: "{agent.hook}"}}
`, 1)

// desk is the staffed desk with every other text put in the place of the one
// before it, each of which has to be there.
func desk(t *testing.T, pairs ...string) string {
	t.Helper()
	definition := staffed
	for pair := range slices.Chunk(pairs, 2) {
		if strings.Count(definition, pair[0]) != 1 {
			t.Fatalf("the desk does not have this once:\n%s", pair[0])
		}
		definition = strings.Replace(definition, pair[0], pair[1], 1)
	}
	return definition
}

// unstaffed is the desk without its part for an agent.
func unstaffed(t *testing.T) string {
	t.Helper()
	from, to := strings.Index(staffed, "\nagent:\n"), strings.Index(staffed, "\nauth:\n")
	return desk(t, staffed[from:to], "", "  agent: {headers: {Authorization: \"Bearer {agent.token}\"}}\n", "")
}

// store is a company's sealed values, and what it fails with where it does not
// answer.
type store struct {
	*seataccesstest.Sink
	silent error
}

func (s store) Value(ctx context.Context, name string) (string, bool, error) {
	if s.silent != nil {
		return "", false, s.silent
	}
	return s.Sink.Value(ctx, name)
}

func (s store) Create(ctx context.Context, name, value string) (bool, error) {
	if _, held := s.Held(name); held {
		return false, nil
	}
	return true, s.Record(ctx, name, value)
}

// staff is a company's agents at a desk: what is sealed for them, what the
// ledger has of them, and whom each token signs in as.
type staff struct {
	t          *testing.T
	definition string
	sealed     store
	ledger     *seataccesstest.Ledger

	desk  http.Handler
	mu    sync.Mutex
	users map[string]http.HandlerFunc
	asked []string
}

func newStaff(t *testing.T) *staff {
	t.Helper()
	s := &staff{t: t, definition: staffed, sealed: store{Sink: seataccesstest.NewSink()}, ledger: seataccesstest.NewLedger(),
		users: map[string]http.HandlerFunc{}}
	s.desk = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		user := s.users[token]
		s.asked = append(s.asked, token)
		s.mu.Unlock()
		if user == nil {
			user = answers(http.StatusUnauthorized, `{"error": "No such token."}`)
		}
		user(w, r)
	})
	s.seal("DESK", "https://desk.example.com")
	s.seal("KEY", "k")
	return s
}

func (s *staff) seal(name, value string) {
	s.t.Helper()
	if err := s.sealed.Record(s.t.Context(), name, value); err != nil {
		s.t.Fatal(err)
	}
}

// user has the desk know somebody by the token.
func (s *staff) user(token, id, more string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[token] = answers(http.StatusOK, fmt.Sprintf(`{"id": %q, "mailbox": "%s@example.com"%s}`, id, id, more))
}

// company is one whose roles are these, by name and whether each is on.
func (s *staff) company(roles ...string) *config.Company {
	s.t.Helper()
	doc := `integrations: {desk: {settings: {url: "${DESK}", key: "${KEY}"}}}` + "\nroles:\n  - {name: Boss}\n"
	for _, role := range roles {
		doc += "  - {name: " + role + "}\n"
	}
	return company(s.t, s.definition, doc)
}

const (
	ada    = "Ada, integrations: {desk: {enabled: true}}"
	adaOff = "Ada, integrations: {desk: {enabled: false}}"
	bob    = "Bob, integrations: {desk: {enabled: true}}"
	cleo   = "Cleo, integrations: {desk: {enabled: true}}"
	dan    = "Dan, integrations: {desk: {enabled: true}}"

	adasToken  = "MODULE_DESK__TOKEN__ADA"
	adasBackup = "MODULE_DESK__BACKUP__ADA"
	bobsToken  = "MODULE_DESK__TOKEN__BOB"
	adasHook   = "MODULE_DESK__HOOK__ADA"
	adasMail   = "MODULE_DESK__MAILBOX__ADA"
)

// input is a sync of the company's agents as the engine makes one.
func (s *staff) input(c *config.Company) seataccess.SyncInput {
	s.t.Helper()
	vendor, ok := seataccess.VendorOf(c, "desk")
	if !ok {
		s.t.Fatal("a connection has nothing to say about the agents")
	}
	of, err := connection.Of(c, "desk")
	if err != nil {
		s.t.Fatal(err)
	}
	sender, err := call.New(call.Options{
		Definition: of.Module, Connection: of.Name, Stored: of.Stored(s.sealed.Held), HTTP: httpxtest.InProcess(s.t, s.desk),
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return seataccess.SyncInput{
		Vendor: vendor, Ledger: s.ledger, Sink: s.sealed, Pass: "test", By: "test", Fleet: fleettime.New(nil, nil),
		Open: seataccess.OpenInput{Config: c, Sink: s.sealed,
			Reads: connection.Reads{Connection: of.Name, Sender: sender, Read: s.sealed.Held}},
	}
}

func (s *staff) run(in seataccess.SyncInput) []integration.Finding {
	s.t.Helper()
	report, err := seataccess.Sync(s.t.Context(), in)
	if err != nil {
		s.t.Fatal(err)
	}
	return report.Findings
}

// look is a pass that changes nothing, as the engine makes one after each change to an
// agent's access.
func (s *staff) look(roles ...string) []integration.Finding {
	s.t.Helper()
	in := s.input(s.company(roles...))
	in.Sink, in.Open.Sink = nil, nil
	return s.run(in)
}

func (s *staff) sync(roles ...string) []integration.Finding {
	s.t.Helper()
	return s.run(s.input(s.company(roles...)))
}

// is what the ledger says of an agent: how its last sync went, and who it is.
func (s *staff) is(handle string) string {
	s.t.Helper()
	rec, ok := s.ledger.Record("desk", handle)
	if !ok {
		return "nobody"
	}
	said := "never synced"
	if last := rec.Lanes["desk"].Sync; last != nil {
		said = string(last.Outcome)
		if last.Error != nil {
			said += ": " + last.Error.Said
		}
	}
	if ids, name, ok := connection.Account(rec); ok {
		said += " as " + strings.Join(append(ids, name), " ")
	}
	return said
}

func (s *staff) want(handle, want string) {
	s.t.Helper()
	if got := s.is(handle); got != want {
		s.t.Errorf("%s is %q, want %q", handle, got, want)
	}
}

// has is which of these names something is sealed under.
func (s *staff) has(names ...string) []string {
	return slices.DeleteFunc(names, func(name string) bool {
		_, held := s.sealed.Held(name)
		return !held
	})
}

// AN AGENT IS WHOEVER ITS CREDENTIAL SIGNS IN AS. A person may paste another
// account's at any time, and from then on the agent is that one.
func TestAnAgentIsWhoeverItsCredentialSignsInAs(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", `, "name": "Ada", "login": "ada", "email": "ada@example.com"`)
	s.user("pat-2", "U2", `, "login": "U2"`)
	s.seal(adasToken, "pat-1")
	if found := s.sync(ada); len(found) != 0 {
		t.Errorf("an agent that signs in is told %+v", found)
	}
	s.want("ada", "ok as U1 ada ada@example.com Ada")
	if got, _ := s.sealed.Held(adasMail); got != "U1@example.com" {
		t.Errorf("the mailbox the desk answered is kept as %q", got)
	}

	s.seal(adasToken, "pat-2")
	s.sync(ada)
	s.want("ada", "ok as U2 ")
	s.want("boss", "ok")
}

// AN AGENT TURNED ON WAITS FOR WHAT ONLY A PERSON HAS, and the row says which:
// the vendor is not asked meanwhile.
func TestAnAgentTurnedOnWaitsForItsCredential(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	found := s.sync(ada)
	s.want("ada", `waiting: Fill in its "Personal token".`)
	if len(found) != 1 || found[0].Kind != integration.FindingApprovalRequired || found[0].Subject != "ada" {
		t.Errorf("the connection says %+v", found)
	}
	// A SECRET THE ENGINE MAKES IS THERE BEFORE: a page at the vendor may want
	// it before it shows the token.
	hook, _ := s.sealed.Held(adasHook)
	if len(hook) < 40 || len(s.asked) != 0 {
		t.Errorf("a secret of %d characters is made, and the desk was asked %d times", len(hook), len(s.asked))
	}
	// A LOOK SAYS IT TOO, or the connection would read as ready while she waits.
	if again := s.look(ada); !reflect.DeepEqual(again, found) {
		t.Errorf("a look says %+v, where the sync said %+v", again, found)
	}

	s.sync(ada)
	s.want("ada", `waiting: Fill in its "Personal token".`)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.want("ada", "ok as U1 ")
	if again, _ := s.sealed.Held(adasHook); again != hook {
		t.Error("a later sync replaced the secret a person pasted at the desk")
	}
}

// THE CREDENTIAL ON AN AGENT'S RECORD is the one it cannot do without, whatever
// else is sealed for it, and there is none before that is given.
func TestTheCredentialOnAnAgentsRecord(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasBackup, "pat-0")
	s.sync(ada)
	s.want("ada", `waiting: Fill in its "Personal token".`)
	if rec, _ := s.ledger.Record("desk", "ada"); rec.Credential != nil {
		t.Errorf("before its token is given it has %+v", rec.Credential)
	}
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	if rec, _ := s.ledger.Record("desk", "ada"); rec.Credential == nil || rec.Credential.Variable != adasToken {
		t.Errorf("with its token it has %+v", rec.Credential)
	}
}

// WHAT IS FETCHED WHILE AN AGENT WORKS IS SEALED NOWHERE: it is over within the
// hour, and what fetches it is what there is to forget.
func TestWhatIsSealedForAnAgent(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = desk(t, "    mailbox: {label: Mailbox}\n", `    mailbox: {label: Mailbox}
    pass: {secret: true, issued: {post: "{company.url}/api/pass", as: trade, value: pass, expires: ends_in}}
`, `Authorization: "Bearer {agent.token}"`, `Authorization: "Bearer {agent.pass}"`,
		"\nauth:\n", "\nauth:\n  trade: {headers: {X-Token: \"{agent.token}\"}}\n")
	if got, want := s.input(s.company(ada)).Vendor.Catalog().Credentials, []string{"token", "backup", "hook", "mailbox"}; !slices.Equal(got, want) {
		t.Errorf("it is %q, want %q", got, want)
	}
}

// OFF IS FORGOTTEN: what an agent signed in with is deleted when it is turned
// off and when it leaves the company, and is asked for anew after that.
func TestAnAgentTurnedOffIsForgotten(t *testing.T) {
	t.Parallel()
	for name, off := range map[string][]string{"off": {adaOff}, "gone": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStaff(t)
			s.user("pat-1", "U1", "")
			s.seal(adasToken, "pat-1")
			s.seal(adasBackup, "pat-0")
			s.sync(ada)
			asked := len(s.asked)
			if found := s.sync(off...); len(found) != 0 || len(s.asked) != asked {
				t.Errorf("it says %+v and asked %d times more", found, len(s.asked)-asked)
			}
			if left := s.has(adasToken, adasHook, adasMail, adasBackup); len(left) != 0 {
				t.Errorf("%q is still sealed", left)
			}
			if got := s.has("DESK", "KEY"); len(got) != 2 {
				t.Errorf("of the company's own only %q is left", got)
			}
			rec, here := s.ledger.Record("desk", "ada")
			if ids, _, ok := connection.Account(rec); ok {
				t.Errorf("it is still %q", ids)
			}
			if here {
				if did := rec.Lanes["desk"].Sync.Steps; len(did) != 1 || !did[0].Done ||
					did[0].Text != "Forgot what it signed in to Acme Desk with" {
					t.Errorf("a person reads that it did %+v", did)
				}
			}

			s.sync(ada)
			s.want("ada", `waiting: Fill in its "Personal token".`)
		})
	}
}

// WHAT IS PASTED AHEAD STAYS. The secrets of a change that still waits for its
// approval are sealed already, and a pass over the agents as they are now would
// have them pasted again. That the agent was on once makes no difference.
func TestASecretPastedAheadStays(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	for _, before := range []string{"never on", "on before"} {
		s.seal(adasToken, "pat-1")
		if found := s.sync(adaOff); len(found) != 0 || len(s.has(adasToken)) != 1 {
			t.Errorf("%s: it says %+v, and %q is sealed", before, found, s.has(adasToken))
		}
		s.sync(ada)
		s.want("ada", "ok as U1 ")
		s.sync(adaOff)
		if left := s.has(adasToken); len(left) != 0 {
			t.Errorf("%s: turned off, it keeps %q", before, left)
		}
	}
}

// A REFUSED CREDENTIAL IS KEPT until a person replaces it: the vendor may be
// wrong today, and nobody can read the value again to paste it back.
func TestARefusedCredentialIsAPersonsToReplace(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	delete(s.users, "pat-1")
	found := s.sync(ada)
	const said = `Acme Desk no longer takes its "Personal token". It said: No such token. Paste a new one.`
	s.want("ada", "waiting: "+said+" as U1 ")
	if len(found) != 1 || found[0].Kind != integration.FindingApprovalRequired || found[0].Detail != said {
		t.Errorf("the connection says %+v", found)
	}
	if got := s.has(adasToken); len(got) != 1 {
		t.Error("the refused token is gone")
	}
	s.user("pat-1", "U1", "")
	s.sync(ada)
	s.want("ada", "ok as U1 ")
}

// AN APP'S OWN ERROR FOR ONE AGENT IS SAID OF THAT AGENT, where another's account was read:
// the app is there, and nobody would learn whose account never answers. Where it has one for
// all of them it is the app's. Mutation: say it of the app both times.
func TestAnErrorOfTheAppsForOneAgentNamesIt(t *testing.T) {
	t.Parallel()
	const says = "Acme Desk answered with an error of its own (502)"
	for name, all := range map[string]bool{"for one": false, "for all": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStaff(t)
				s.users["pat-1"] = answers(http.StatusBadGateway, ``)
				s.user("pat-2", "U2", "")
				if all {
					s.users["pat-2"] = answers(http.StatusBadGateway, ``)
				}
				s.seal(adasToken, "pat-1")
				s.seal(bobsToken, "pat-2")
				report, err := seataccess.Sync(t.Context(), s.input(s.company(ada, bob)))
				if err != nil {
					t.Fatal(err)
				}
				if all {
					if integration.Problem(report.Away) != says+"." || len(report.Findings) != 0 || s.is("ada") != "nobody" {
						t.Errorf("it says %v, %+v; ada is %q", report.Away, report.Findings, s.is("ada"))
					}
					return
				}
				if f := report.Findings; report.Away != nil || len(f) != 1 || f[0].Subject != "ada" || f[0].Detail != says ||
					f[0].Kind != integration.FindingIdentityPending {
					t.Errorf("it says %v, %+v", report.Away, f)
				}
				if got := s.is("ada"); !strings.HasPrefix(got, "failed: "+says) {
					t.Errorf("ada is %q", got)
				}
				s.want("bob", "ok as U2 ")
			})
		})
	}
}

// WHAT THE DESK ANSWERS IS A PERSON'S TO REPAIR ONLY WHERE IT SAID NO, and one
// agent's answer is never another's.
func TestWhatTheVendorSaysOfAnAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want string
		by   seataccess.StepActor
	}{
		"forbidden": {answers(http.StatusForbidden, `{"error": "Read only."}`),
			"failed: Acme Desk knows its account, and does not let it do what is needed. It said: Read only", seataccess.ByYou},
		"unknown": {answers(http.StatusNotFound, `{}`), "failed: Acme Desk does not know what its setup names", seataccess.ByYou},
		"nobody": {answers(http.StatusOK, `{"mailbox": "a@example.com"}`),
			"failed: Acme Desk answered nothing at id, where the account's id should be", seataccess.ByCrewlet},
		"no id": {answers(http.StatusOK, `{"mailbox": "a@example.com", "id": "`+strings.Repeat("x", 300)+`"}`),
			"failed: Acme Desk answered 300 characters at id, which is no account's", seataccess.ByCrewlet},
		"nothing to keep": {answers(http.StatusOK, `{"id": "U1"}`), "failed: ", seataccess.ByCrewlet},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStaff(t)
				s.users["pat-1"] = tc.h
				s.user("pat-2", "U2", "")
				s.seal(adasToken, "pat-1")
				s.seal(bobsToken, "pat-2")
				s.sync(ada, bob)
				rec, _ := s.ledger.Record("desk", "ada")
				last := rec.Lanes["desk"].Sync
				if last == nil || last.Error == nil || !strings.HasPrefix(s.is("ada"), tc.want) || last.Error.Actor != tc.by || last.Error.Remedy == "" {
					t.Errorf("ada is %q, by %+v", s.is("ada"), last)
				}
				if strings.Contains(s.is("ada"), "pat-1") {
					t.Errorf("it says the token: %s", s.is("ada"))
				}
				s.want("bob", "ok as U2 ")
				if len(s.has(adasToken)) != 1 {
					t.Error("the token is gone")
				}
			})
		})
	}
}

// A VENDOR THAT ASKS ONE AGENT TO WAIT HAS ANSWERED. It says nothing of that
// agent, whom nobody has to repair, and nothing of the ones after it.
func TestAVendorThatIsBusyWithOneAgent(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	busy := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	s.users["pat-1"], s.users["pat-2"] = busy, busy
	s.user("pat-3", "U3", "")
	s.seal(adasToken, "pat-1")
	s.seal(bobsToken, "pat-2")
	s.seal("MODULE_DESK__TOKEN__CLEO", "pat-3")
	s.sync(ada, bob, cleo)
	for _, handle := range []string{"ada", "bob"} {
		rec, _ := s.ledger.Record("desk", handle)
		last := rec.Lanes["desk"].Sync
		if !strings.HasPrefix(s.is(handle), "failed: Acme Desk did not say who the agent is: ") || last.Error.Actor != seataccess.ByCrewlet {
			t.Errorf("%s is %q, by %+v", handle, s.is(handle), last)
		}
	}
	s.want("cleo", "ok as U3 ")
}

// AN AGENT CANNOT REPAIR THE COMPANY'S KEY: where the check is made with that, a
// refusal is said of the company's setup, and the agent is asked for nothing.
func TestACheckMadeWithTheCompanysKey(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = desk(t, `    get: "{company.url}/api/me"
`, `    get: "{company.url}/api/users/{agent.handle}"
    as: company
`, "\ntools:\n", "\ntools:\n  mine: {about: List my tickets., get: \"{company.url}/api/mine\"}\n")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.want("ada", "failed: Acme Desk does not take what Crewlet signs in with for it. It said: No such token")
	rec, _ := s.ledger.Record("desk", "ada")
	if last := rec.Lanes["desk"].Sync.Error; last.Remedy != "Repair the company's own setup first" || !slices.Equal(s.asked, []string{""}) {
		t.Errorf("the remedy is %q, and the desk was asked as %q", last.Remedy, s.asked)
	}
	s.users[""] = answers(http.StatusOK, `{"id": "U1", "mailbox": "a@example.com"}`)
	s.sync(ada)
	s.want("ada", "ok as U1 ")
}

// A PASS CUT SHORT IS NO AGENT'S FAULT: the node stops, or somebody else holds
// the integration now, and what the ledger says of each stays as it was.
func TestAPassCutShortIsNoAgentsFault(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.users["pat-1"] = func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	s.seal(adasToken, "pat-1")
	s.seal(bobsToken, "pat-2")
	if _, err := seataccess.Sync(ctx, s.input(s.company(ada, bob))); !errors.Is(err, context.Canceled) {
		t.Errorf("it answered %v", err)
	}
	s.want("ada", "nobody")
	s.want("bob", "nobody")
}

// A VENDOR THAT IS DOWN COSTS TWO AGENTS' TIME, not every agent's: each waits a
// request's whole time, and the pass has a deadline.
func TestAVendorThatIsDownIsNotAskedForEveryAgent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStaff(t)
		down := answers(http.StatusBadGateway, ``)
		for i, handle := range []string{"ADA", "BOB", "CLEO", "DAN"} {
			token := fmt.Sprintf("pat-%d", i)
			s.users[token] = down
			s.seal("MODULE_DESK__TOKEN__"+handle, token)
		}
		s.sync(ada, bob, cleo, dan)
		if slices.Contains(s.asked, "pat-2") || slices.Contains(s.asked, "pat-3") || !slices.Contains(s.asked, "pat-1") {
			t.Errorf("it asked as %q", s.asked)
		}
		for _, handle := range []string{"cleo", "dan"} {
			if got := s.is(handle); !strings.HasPrefix(got, "failed: Acme Desk gave no answer") {
				t.Errorf("%s is %q", handle, got)
			}
		}

		// ONE THE DESK DOES ANSWER FOR ends the row, whatever it says.
		for says, answer := range map[string]http.HandlerFunc{
			"no": nil, "yes": answers(http.StatusOK, `{"id": "U2", "mailbox": "u2@example.com"}`),
		} {
			s.asked, s.users["pat-1"] = nil, answer
			s.sync(ada, bob, cleo, dan)
			if !slices.Contains(s.asked, "pat-3") {
				t.Errorf("after a %s it asked as %q", says, s.asked)
			}
		}
	})
}

// ONE ACCOUNT IS ONE AGENT'S: what arrives for it would wake both, and what one
// does there the other would read as its own. The agent that had it keeps it,
// also when the other is synced alone.
func TestTwoAgentsNeverHaveOneAccount(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.user("pat-2", "U1", "")
	s.user("pat-3", "U3", "")
	s.seal(bobsToken, "pat-1")
	s.sync(ada, bob)
	s.want("bob", "ok as U1 ")

	const shared = "failed: it signs in to Acme Desk as Bob does"
	s.seal(adasToken, "pat-2")
	s.sync(ada, bob)
	s.want("ada", shared)
	s.want("bob", "ok as U1 ")
	alone := s.input(s.company(ada, bob))
	alone.Handles, s.asked = []string{"ada"}, nil
	s.run(alone)
	s.want("ada", shared)
	if !slices.Equal(s.asked, []string{"pat-2"}) {
		t.Errorf("a sync of one agent asked as %q", s.asked)
	}

	// BOB TAKES ANOTHER, and leaves this one to Ada.
	s.seal(bobsToken, "pat-3")
	s.sync(ada, bob)
	s.want("ada", "ok as U1 ")
	s.want("bob", "ok as U3 ")

	// AN AGENT THAT IS OFF HAS NONE TO KEEP, also before a pass has got to it.
	s.seal(bobsToken, "pat-1")
	alone = s.input(s.company(adaOff, bob))
	alone.Handles = []string{"bob"}
	s.run(alone)
	s.want("bob", "ok as U1 ")
}

// SEVERAL AGENTS HAVE ONE ACCOUNT where the module says they may, each with a token of its
// own: one that two of them have, nobody could take from one alone.
func TestAgentsShareAnAccountAndNeverAToken(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = desk(t, "account: {id: id, name: name, also: [login, email]}", "account: {id: id, shared: true}")
	s.user("pat-1", "U1", "")
	s.user("pat-2", "U1", "")
	s.seal(bobsToken, "pat-1")
	s.sync(ada, bob)
	s.seal(adasToken, "pat-2")
	s.sync(ada, bob)
	s.want("ada", "ok as U1 ")
	s.want("bob", "ok as U1 ")
	s.seal(adasToken, "pat-1")
	s.sync(ada, bob)
	s.want("ada", "ok as U1 ")
	s.want("bob", "failed: it signs in to Acme Desk as Ada does as U1 ")
}

// A NODE BEHIND THE STORE FORGETS NOTHING: an agent it reads nothing of may have
// been given its token a moment ago, on another node.
func TestANodeBehindTheStoreForgetsNothing(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	in := s.input(s.company(ada))
	reads := in.Open.Reads.(connection.Reads)
	reads.Read = func(name string) (string, bool) {
		if strings.HasSuffix(name, "__ADA") {
			return "", false
		}
		return s.sealed.Held(name)
	}
	in.Open.Reads = reads
	s.run(in)
	if got := s.is("ada"); !strings.Contains(got, "this node has not read MODULE_DESK__") || !strings.HasSuffix(got, " as U1 ") {
		t.Errorf("ada is %q", got)
	}
	if len(s.has(adasToken, adasHook)) != 2 {
		t.Error("what the store holds is deleted")
	}

	// NOR DOES ONE THE STORE DOES NOT ANSWER, also where the engine makes nothing
	// for an agent and so has asked the store for nothing before.
	s.definition, s.sealed.silent = moduletest.Desk, errors.New("the store does not answer")
	in = s.input(s.company(ada))
	in.Open.Reads = reads
	s.run(in)
	if got := s.is("ada"); !strings.Contains(got, "reading "+adasToken+": the store does not answer") || len(s.has(adasToken)) != 1 {
		t.Errorf("ada is %q, and %q is left", got, s.has(adasToken))
	}
}

// A LOOK THAT ONLY LOOKS WRITES NOTHING, for an agent as for the company.
func TestALookAtTheAgentsWritesNothing(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	in := s.input(s.company(ada))
	in.Sink, in.Open.Sink = nil, nil
	if found := s.run(in); len(found) != 0 {
		t.Errorf("it says %+v", found)
	}
	if got := s.has(adasHook, adasMail); len(got) != 0 || len(s.asked) != 1 {
		t.Errorf("it wrote %q and asked %d times", got, len(s.asked))
	}
}

// THE END OF A CREDENTIAL IS SAID IN TIME, of the agent it is for.
func TestAnAgentsCredentialThatEndsSoon(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	ends := time.Now().UTC().AddDate(0, 0, 2)
	s.user("pat-1", "U1", fmt.Sprintf(`, "ends_at": %d`, ends.Unix()))
	s.user("pat-2", "U2", fmt.Sprintf(`, "ends_at": %d`, ends.AddDate(1, 0, 0).Unix()))
	s.seal(adasToken, "pat-1")
	s.seal(bobsToken, "pat-2")
	found := s.sync(ada, bob)
	if len(found) != 1 || found[0].Kind != integration.FindingCredentialExpiring || found[0].Subject != "ada" ||
		!strings.Contains(found[0].Detail, ends.Format(time.DateOnly)) || found[0].Title == "" || found[0].Remedy == "" {
		t.Errorf("it says %+v", found)
	}
	s.want("ada", "ok as U1 ")
}

// AN ANSWER THE DOCUMENT ONLY NAMES is first seen here, and an agent does not
// sign in with a wrong one.
func TestAnAgentsWrongAnswerIsNotSent(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.seal(adasToken, "pat-1")
	s.seal("QUEUE", "Not A Queue")
	s.sync(`Ada, integrations: {desk: {enabled: true, settings: {queue: "${QUEUE}"}}}`)
	if got := s.is("ada"); !strings.HasPrefix(got, "failed: ") || !strings.Contains(got, "small letters") || len(s.asked) != 0 {
		t.Errorf("ada is %q, and the desk was asked %d times", got, len(s.asked))
	}
}

// AN AGENT WAITS WITH THE COMPANY: where its own is there and the company's is
// not, it is the company's setup that is unfinished, which its row says.
func TestAnAgentWaitsForTheCompanysHalf(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	if err := s.sealed.Forget(t.Context(), "DESK"); err != nil {
		t.Fatal(err)
	}
	if found := s.sync(ada); len(found) != 0 {
		t.Errorf("it says %+v", found)
	}
	s.want("ada", "ok as U1 ")
}

// A MODULE WITHOUT A PART FOR AN AGENT still has each of them on or off: it
// signs in as the company for those that are on.
func TestAModuleThatAsksAnAgentNothing(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = unstaffed(t)
	in := s.input(s.company(ada))
	if cat := in.Vendor.Catalog(); len(cat.Credentials) != 0 || !cat.Lanes[0].EngineHeld {
		t.Errorf("its agents have %+v", cat)
	}
	if found := s.run(in); len(found) != 0 || len(s.asked) != 0 {
		t.Errorf("it says %+v and asked %d times", found, len(s.asked))
	}
	s.want("ada", "ok")
	s.sync(adaOff)
	// NOTHING OF ITS OWN IS FORGOTTEN, since the company signed in for it.
	if rec, _ := s.ledger.Record("desk", "ada"); rec.Held() || len(rec.Lanes["desk"].Sync.Steps) != 0 {
		t.Errorf("an agent turned off has %+v, after %+v", rec.Account, rec.Lanes["desk"].Sync)
	}
}

// AN AGENT WITHOUT AN ACCOUNT THERE HAS THE LEVEL THAT WAS CHOSEN, at once and whichever it
// had before: nobody is asked for it, and it waits for nobody.
func TestAnAgentsLevelWhereItWorksAsTheCompany(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	from, to := strings.Index(staffed, "\nagent:\n"), strings.Index(staffed, "\nauth:\n")
	s.definition = desk(t, staffed[from:to], `
agent:
  access:
    levels: [{value: read, label: Read}, {value: answer, label: Answer}]`,
		"  agent: {headers: {Authorization: \"Bearer {agent.token}\"}}\n", "",
		"    about: File a report.\n", "    about: File a report.\n    from: answer\n")
	in := s.input(s.company(ada))
	lane := in.Vendor.Catalog().Lanes[0]
	if !lane.EngineHeld || !lane.Levels || !lane.Identity.Company || lane.Identity.Account {
		t.Errorf("the page is told %+v of its agents", lane)
	}
	seen := seataccess.IdentityOf(in.Vendor, in.Open.Config, seataccess.SeatRef{Handle: "ada"}, "desk", seataccess.Desired{Enabled: true}, seataccess.Observed{})
	if seen == nil || seen.Said != "Acme Desk sees the company's account for every agent." {
		t.Errorf("and says %+v", seen)
	}
	for _, c := range []struct{ role, level string }{{ada, "read"}, {adaAnswers, "answer"}, {ada, "read"}} {
		if found := s.sync(c.role); len(found) != 0 {
			t.Errorf("at %s it says %+v", c.level, found)
		}
		s.want("ada", "ok")
		if rec, _ := s.ledger.Record("desk", "ada"); rec.Lanes["desk"].Observed.Level != c.level || len(rec.Lanes["desk"].Sync.Steps) != 0 {
			t.Errorf("the ledger has it at %q, want %q, after %+v", rec.Lanes["desk"].Observed.Level, c.level, rec.Lanes["desk"].Sync)
		}
	}
	if len(s.asked) != 0 {
		t.Errorf("the desk was asked %d times", len(s.asked))
	}
	// NOR DOES THE PAGE PROMISE to forget what it signs in with, as it turns off: that is the
	// company's, and stays.
	for _, op := range []seataccess.Op{seataccess.OpDisable, seataccess.OpRemove} {
		if steps := in.Vendor.Steps(seataccess.SeatRef{Handle: "ada", Name: "Ada"}, "desk", op, seataccess.Desired{},
			seataccess.Observed{Exists: true, Enabled: true}); len(steps) != 0 {
			t.Errorf("%s has the steps %+v, want none", op, steps)
		}
	}
}

// ONLY WHAT IS CONNECTED HAS AGENTS: a module that is merely installed signs
// nobody in.
func TestAModuleNobodyConnectedHasNoAgents(t *testing.T) {
	t.Parallel()
	if vendor, ok := seataccess.VendorOf(company(t, staffed, "roles: [{name: Ada}]\n"), "desk"); ok {
		t.Errorf("it has %+v", vendor.Catalog())
	}
}

// A CHECK THAT NAMES NOBODY says that the credential works, and leaves open who
// the agent is there.
func TestACheckThatNamesNobody(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = desk(t, "    account: {id: id, name: name, also: [login, email]}\n", "")
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.want("ada", "ok")
	delete(s.users, "pat-1")
	s.sync(ada)
	if got := s.is("ada"); !strings.HasPrefix(got, "waiting: Acme Desk no longer takes its") {
		t.Errorf("ada is %q", got)
	}
}

// WHAT A SAVE WILL ASK FOR IS SAID BEFORE IT, in the form's own words.
func TestTheStepsOfAnAgentTurnedOn(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	for name, tc := range map[string]struct {
		role string
		op   seataccess.Op
		have seataccess.Observed
		want string
	}{
		"turned on":           {ada, seataccess.OpCreate, seataccess.Observed{}, `create you: Fill in its "Personal token"`},
		"half filled in":      {ada, seataccess.OpEnable, seataccess.Observed{Exists: true}, "enable you: Finish its setup"},
		"refused":             {ada, seataccess.OpMint, seataccess.Observed{CredentialGone: true}, `mint you: Paste a new "Personal token"`},
		"nothing to renew":    {ada, seataccess.OpMint, seataccess.Observed{}, ""},
		"turned off":          {ada, seataccess.OpDisable, seataccess.Observed{Exists: true}, "revoke crewlet: Forget what it signs in to Acme Desk with"},
		"removed":             {ada, seataccess.OpRemove, seataccess.Observed{Exists: true}, "revoke crewlet: Forget what it signs in to Acme Desk with"},
		"nothing at the desk": {ada, seataccess.OpRevoke, seataccess.Observed{Exists: true}, ""},
		"a level":             {ada, seataccess.OpLevel, seataccess.Observed{Exists: true}, ""},
	} {
		var got string
		for _, step := range s.input(s.company(tc.role)).Vendor.Steps(
			seataccess.SeatRef{Handle: "ada", Name: "Ada"}, "desk", tc.op, seataccess.Desired{Enabled: true}, tc.have) {
			got += fmt.Sprintf("%s %s: %s", step.Verb, step.By, step.Text)
		}
		if got != tc.want {
			t.Errorf("%s is %q, want %q", name, got, tc.want)
		}
	}
}

// WHAT STAYS AT THE APP IS SAID WHERE AN AGENT IS TURNED OFF, since a person made the
// account and nobody else deletes it. Nothing of it is said while the agent is on.
func TestTurningAnAgentOffSaysWhatItLeaves(t *testing.T) {
	t.Parallel()
	const leaves = "Its account stays at Acme Desk until you delete it there."
	s := newStaff(t)
	s.definition = desk(t, "\nagent:\n", "\nagent:\n  leaves: "+leaves+"\n")
	for op, want := range map[seataccess.Op]string{
		seataccess.OpDisable: leaves, seataccess.OpRemove: leaves, seataccess.OpCreate: "", seataccess.OpEnable: "",
	} {
		steps := s.input(s.company(ada)).Vendor.Steps(
			seataccess.SeatRef{Handle: "ada", Name: "Ada"}, "desk", op, seataccess.Desired{Enabled: true}, seataccess.Observed{Exists: true})
		if len(steps) != 1 || steps[0].Note != want {
			t.Errorf("%s has the steps %+v, want one with the note %q", op, steps, want)
		}
	}
}

// AN AGENT THAT NEEDS NOTHING IS TOLD NOTHING, except where it answered with a
// variable: whether that is set, the pass finds out.
func TestAnAgentThatNeedsNothingIsToldNothing(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = desk(t, "label: Personal token}", "label: Personal token, optional: true}",
		`Authorization: "Bearer {agent.token}"`, `X-Token: "{agent.token}"`)
	for queue, want := range map[string][]string{"billing": nil, `"${QUEUE}"`: {"Finish its setup"}} {
		vendor := s.input(s.company("Ada, integrations: {desk: {enabled: true, settings: {queue: " + queue + "}}}")).Vendor
		var got []string
		for _, step := range vendor.Steps(
			seataccess.SeatRef{Handle: "ada", Name: "Ada"}, "desk", seataccess.OpCreate, seataccess.Desired{Enabled: true}, seataccess.Observed{}) {
			got = append(got, step.Text)
		}
		if !slices.Equal(got, want) {
			t.Errorf("with the queue %s it says %q, want %q", queue, got, want)
		}
	}
}

// A SESSION ASKS WITH THE SENDER IT IS HANDED, which the rest of the engine has
// too: an agent whose account its vendor asked to wait is not asked for by the
// pass either.
func TestASessionAsksWithTheEnginesOwnSender(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.users["pat-1"] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	s.seal(adasToken, "pat-1")
	in := s.input(s.company(ada))
	of, err := connection.Of(in.Open.Config, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := in.Open.Reads.(connection.Reads).Sender.Send(t.Context(), &of.Module.Agent.Check.Request, call.For{Agent: "ada"}); err == nil {
		t.Fatal("a vendor that asks to wait took the request")
	}
	s.run(in)
	if got := s.is("ada"); !strings.HasPrefix(got, "failed: Acme Desk did not say who the agent is") || len(s.asked) != 1 {
		t.Errorf("ada is %q, and the desk was asked %d times", got, len(s.asked))
	}
}

// WHICH ACCOUNTS AGENTS MAY SPEND IN IS ASKED FOR WHOEVER CAPS THEM, and for no agent: a sync
// asks a program nothing more for a module that spends. A module that doesn't is never asked.
func TestTheAccountsToSpendInAreAskedForAlone(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	asked, answer := 0, map[string]any{"spend": []any{
		map[string]any{"id": "act_7", "name": "Acme GmbH", "currency": "EUR"}, map[string]any{"id": "act_8"},
	}}
	with := func(definition string) seataccess.SyncInput {
		t.Helper()
		s.definition = definition
		in := s.input(s.company(ada))
		reads := in.Open.Reads.(connection.Reads)
		of, err := connection.Of(in.Open.Config, "desk")
		if err != nil {
			t.Fatal(err)
		}
		if reads.Asker, err = askerOf(asktest.Program{"options": func(context.Context, asktest.Question) (any, error) {
			asked++
			return answer, nil
		}}, of, reads.Sender, of.Stored(s.sealed.Held)); err != nil {
			t.Fatal(err)
		}
		in.Open.Reads = reads
		return in
	}
	in := with(moduletest.Budgets())
	s.run(in)
	if s.want("ada", "ok as U1 "); asked != 0 {
		t.Errorf("the sync asked the program %d times", asked)
	}

	list := func(in seataccess.SyncInput) ([]seataccess.SpendAccount, string, error) {
		t.Helper()
		session, err := in.Vendor.Open(t.Context(), in.Open)
		if err != nil {
			t.Fatal(err)
		}
		return session.(seataccess.Spender).SpendAccounts(t.Context())
	}
	got, why, err := list(in)
	if want := []seataccess.SpendAccount{{ID: "act_7", Name: "Acme GmbH", Currency: "EUR"}, {ID: "act_8"}}; err != nil || why != "" || !slices.Equal(got, want) {
		t.Errorf("whoever sets the caps chooses from %+v, %q, %v", got, why, err)
	}
	answer = map[string]any{"refused": map[string]any{"said": "The key reads no accounts.", "remedy": "Paste an owner's."}}
	got, why, err = list(in)
	if no, ok := seataccess.RefusalOf(err); !ok || no.Said != "The key reads no accounts" || no.Remedy != "Paste an owner's" || got != nil || why != "" {
		t.Errorf("a program that is refused itself lists %+v, %q, %v", got, why, err)
	}

	// WHERE ONLY THE AGENTS CAN LOOK, the program is not asked before one of them is on.
	asked = 0
	asThem := strings.Replace(moduletest.Budgets(), "program: {protocol: 1}", "program: {protocol: 1, looks_as: agents}", 1)
	got, why, err = list(with(asThem))
	if got != nil || err != nil || asked != 0 || why != "Once an agent is on here, this lists the accounts Acme Desk shows it." {
		t.Errorf("with nobody on it lists %+v, %q, %v, and the program was asked %d times", got, why, err, asked)
	}

	s.definition = moduletest.Moves()
	if got, why, err = list(s.input(s.company(ada))); got != nil || why != "" || err != nil {
		t.Errorf("a desk that spends nothing lists %+v, %q, %v", got, why, err)
	}
}

// A SESSION THAT IS HANDED NOTHING READS FOR ITSELF, and one whose store cannot
// make a secret once is refused rather than left to replace it.
func TestASessionOnItsOwn(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.user("pat-1", "U1", "")
	s.seal(adasToken, "pat-1")
	in := s.input(s.company(ada))
	desk := httptest.NewServer(s.desk)
	t.Cleanup(desk.Close)
	in.Open.Reads = nil
	in.Open.Env = config.NewResolver(config.MapSource{"DESK": desk.URL, "KEY": "k", adasToken: "pat-1", adasHook: "h"})
	s.run(in)
	s.want("ada", "ok as U1 ")

	in.Open.Sink = s.sealed.Sink
	if _, err := seataccess.Sync(t.Context(), in); err == nil || !strings.Contains(err.Error(), "cannot keep") {
		t.Errorf("it answered %v", err)
	}
	in.Open.Sink = s.sealed
	in.Open.Reads = connection.Reads{Connection: "another"}
	if in.Open.Reads.ReadFor() != "another" {
		t.Error("the reads are not told apart")
	}
}

// NOBODY HAS SAID WHO AN AGENT IS until its vendor did.
func TestAnAccountIsWhoTheVendorSaidItIs(t *testing.T) {
	t.Parallel()
	held := &seataccess.Account{ID: "U1", Name: "Ada", Also: []string{"ada"}, State: seataccess.AccountActive}
	ids, name, ok := connection.Account(seataccess.Record{Handle: "ada", Account: held})
	if !ok || name != "Ada" || !slices.Equal(ids, []string{"U1", "ada"}) {
		t.Errorf("it is %q, %q, %v", ids, name, ok)
	}
	closed, unsaid := *held, *held
	closed.State, unsaid.ID = seataccess.AccountClosed, "crewlet/ada"
	for name, account := range map[string]*seataccess.Account{"none": nil, "closed": &closed, "not said": &unsaid} {
		if ids, _, ok := connection.Account(seataccess.Record{Handle: "ada", Account: account}); ok || ids != nil {
			t.Errorf("%s is %q", name, ids)
		}
	}
}

// A STORE THAT DOES NOT ANSWER IS NOT AN EMPTY ONE, for an agent as for the
// company: the agent's sync fails, and the others go on.
func TestNothingIsMadeForAnAgentWhileTheStoreIsSilent(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	fails := errors.New("the store does not answer")
	s.sealed.FailRecord = map[string]error{adasHook: fails}
	s.user("pat-2", "U2", "")
	s.seal(adasToken, "pat-1")
	s.seal(bobsToken, "pat-2")
	s.sync(ada, bob)
	if got := s.is("ada"); !strings.Contains(got, fails.Error()) || slices.Contains(s.asked, "pat-1") {
		t.Errorf("ada is %q, and the desk was asked as %q", got, s.asked)
	}
	s.want("bob", "ok as U2 ")
}

// deskLevels gives the desk's agents levels, which it calls roles.
func deskLevels(t *testing.T) string {
	t.Helper()
	return desk(t, "    account: {id: id, name: name, also: [login, email]}\n",
		"    account: {id: id, name: name, also: [login, email]}\n    level: roles[]\n",
		"\nauth:\n", `
  access:
    levels:
      - {value: read, label: Read, is: viewer}
      - {value: answer, label: Answer, is: [agent, lead]}
      - {value: run, label: Run the desk, is: OWNER, administers: true}
auth:
`)
}

const (
	adaAnswers = "Ada, integrations: {desk: {enabled: true, level: answer}}"
	noLevel    = `waiting: Its account has no level that Crewlet knows at Acme Desk, and you chose Answer. Change it there, or choose its level here.`
)

// AN AGENT'S LEVEL IS WHAT THE VENDOR SAYS ITS ACCOUNT HAS, never what somebody
// chose: more than that waits for a person as less does, and so does one that
// nobody here knows.
func TestAnAgentsLevelIsWhatItsAccountHas(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ role, roles, want, level string }{
		"what was chosen":        {adaAnswers, `["agent"]`, "ok as U1 ", "answer"},
		"the most it has":        {adaAnswers, `["viewer", "lead"]`, "ok as U1 ", "answer"},
		"the first where unsaid": {ada, `["viewer"]`, "ok as U1 ", "read"},
		"more than chosen": {adaAnswers, `["OWNER"]`,
			"waiting: Its account has the level Run the desk at Acme Desk, and you chose Answer. Change it there, or choose its level here. as U1 ", "run"},
		"less than chosen": {adaAnswers, `["viewer"]`,
			"waiting: Its account has the level Read at Acme Desk, and you chose Answer. Change it there, or choose its level here. as U1 ", "read"},
		"more than the first": {ada, `["agent"]`,
			"waiting: Its account has the level Answer at Acme Desk, and you chose Read. Change it there, or choose its level here. as U1 ", "answer"},
		"one nobody knows": {adaAnswers, `["auditor"]`, noLevel + " as U1 ", ""},
		"none at all":      {adaAnswers, `[]`, noLevel + " as U1 ", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStaff(t)
			s.definition = deskLevels(t)
			s.user("pat-1", "U1", `, "roles": `+c.roles)
			s.seal(adasToken, "pat-1")
			s.sync(c.role)
			s.want("ada", c.want)
			if rec, _ := s.ledger.Record("desk", "ada"); rec.Lanes["desk"].Observed.Level != c.level {
				t.Errorf("the ledger has it at %q, want %q", rec.Lanes["desk"].Observed.Level, c.level)
			}
		})
	}
}

// THE FILE SAYS HOW A PERSON CHANGES A LEVEL where that is not a switch there: a token is
// often made anew.
func TestAPersonIsToldHowToChangeALevel(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = strings.Replace(deskLevels(t), "\nauth:\n", "\n    changes: {level: [\"Make a token for {level}, and paste it for {agent}\"]}\nauth:\n", 1)
	s.user("pat-1", "U1", `, "roles": ["viewer"]`)
	s.seal(adasToken, "pat-1")
	s.sync(adaAnswers)
	s.want("ada", "waiting: Its account has the level Read at Acme Desk, and you chose Answer. "+
		"Make a token for Answer, and paste it for Ada, or choose its level here. as U1 ")
}

// A LEVEL AN UPDATE TOOK OUT OF THE MODULE IS NO LEVEL, and the agent waits for
// another to be chosen.
func TestALevelTheModuleHasNoMore(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = deskLevels(t)
	s.user("pat-1", "U1", `, "roles": ["agent"]`)
	s.seal(adasToken, "pat-1")
	s.sync("Ada, integrations: {desk: {enabled: true, level: triage}}")
	if got := s.is("ada"); !strings.Contains(got, `does not offer the access "triage" any more`) {
		t.Errorf("Ada is %q", got)
	}
}

// A CREDENTIAL THE VENDOR REFUSES SAYS NOTHING OF THE LEVEL: the person is asked
// for a new one, and not to change a level nobody read. What stands is what the account
// was last seen to have, which is not the level that was chosen.
func TestARefusedCredentialSaysNoLevel(t *testing.T) {
	t.Parallel()
	s := newStaff(t)
	s.definition = deskLevels(t)
	s.user("pat-1", "U1", `, "roles": ["agent"]`)
	s.seal(adasToken, "pat-1")
	s.sync(ada)
	s.mu.Lock()
	s.users = map[string]http.HandlerFunc{}
	s.mu.Unlock()
	s.sync(ada)
	if got := s.is("ada"); !strings.Contains(got, `no longer takes its "Personal token"`) || strings.Contains(got, "level") {
		t.Errorf("Ada is %q", got)
	}
	if rec, _ := s.ledger.Record("desk", "ada"); rec.Lanes["desk"].Observed.Level != "answer" {
		t.Errorf("the ledger has it at %q, want what it was", rec.Lanes["desk"].Observed.Level)
	}
}
