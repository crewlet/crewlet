package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/period"
)

// emailNode is a node with the engine's own routes of the stop and the engine's own answer
// to `GET /email/status`, so that no fixture agrees with the command alone.
type emailNode struct {
	url    string
	store  *coordmemory.Fleet
	status queries.EmailStatus
	calls  []string
	// shelf is the emails that the node's own questions and routes answer from.
	shelf *booktest.Shelf
	// unread has the node answer the stop as one it can't read: its version alone.
	unread bool
	// before runs as a write comes in, for what happens in between.
	before func()
	// settings are the company's, where a case changes them.
	settings *companySettings
}

type noAudit struct{}

func (noAudit) Publish(context.Context, string, *events.Event) error { return nil }

func newEmailNode(t *testing.T) *emailNode {
	t.Helper()
	n := &emailNode{store: coordmemory.NewFleet(), shelf: booktest.NewShelf(t)}
	sources := queries.Sources{EmailBook: n.shelf, Chart: authz.NoChart{}, FleetTime: fleettime.New(nil, nil)}
	questions := queries.NewRegistry()
	queries.Register(questions, sources)
	routes, err := emailapi.New(emailapi.Options{Store: n.store, Audit: noAudit{}, Clock: fleettime.New(nil, nil),
		Book: n.shelf, Off: n.isOff, Readable: sources.ReadableEmail, Failed: noQuestion,
		Now: func() time.Time { return time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := routes.Routes(mux); err != nil {
		t.Fatal(err)
	}
	ask := func(w http.ResponseWriter, r *http.Request, what string, params map[string]any) {
		answer, err := questions.Answer(r.Context(), what, params)
		if err != nil {
			noQuestion(w, r, what, err)
			return
		}
		httpjson.Write(w, http.StatusOK, answer)
	}
	mux.HandleFunc("POST /email/messages/search", func(w http.ResponseWriter, r *http.Request) {
		var params map[string]any
		if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
			t.Error(err)
		}
		ask(w, r, "email_messages", params)
	})
	mux.HandleFunc("GET /email/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		ask(w, r, "email_message", map[string]any{"id": r.PathValue("id")})
	})
	mux.HandleFunc("/config", func(w http.ResponseWriter, r *http.Request) { n.settings.serve(w, r) })
	mux.HandleFunc("GET /email/status", func(w http.ResponseWriter, r *http.Request) {
		answer := n.status
		stop, found, err := n.store.EmailStop(r.Context())
		if err != nil {
			t.Error(err)
		}
		if found {
			if n.unread {
				stop = coord.EmailStop{Version: stop.Version}
			}
			said := queries.NewEmailStop(stop)
			answer.Stop = &said
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.calls = append(n.calls, r.Method+" "+r.URL.Path)
		w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue) // as every node's answers have
		if n.before != nil && r.Method != http.MethodGet {
			n.before()
		}
		admin := iam.Principal{ID: uuid.New(), Login: "jane.founder", Kind: iam.KindPerson, Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantAdmin}, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)}
		mux.ServeHTTP(w, r.WithContext(iam.WithPrincipal(r.Context(), admin)))
	}))
	t.Cleanup(server.Close)
	n.url = server.URL
	return n
}

// isOff has email off once somebody stopped it.
func (n *emailNode) isOff(ctx context.Context) (bool, error) {
	_, stands, err := n.store.EmailStop(ctx)
	return stands, err
}

// noQuestion answers a question's error as the API does.
func noQuestion(w http.ResponseWriter, _ *http.Request, _ string, err error) {
	switch {
	case errors.Is(err, queries.ErrBadParams):
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams, map[string]string{"detail": queries.RefusalDetail(err)})
	case errors.Is(err, queries.ErrNotFound):
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
	default:
		httpjson.Unavailable(w, httpjson.CodeUnavailable, 1)
	}
}

// run is one `crewlet email` with said on its input.
func (n *emailNode) run(t *testing.T, said string, args ...string) (string, error) {
	t.Helper()
	var out, errs strings.Builder
	err := runEmail(tokenEnviron(cliFixtureToken), append(args, "-api", n.url), strings.NewReader(said), &out, &errs)
	return out.String(), err
}

// THE STATUS SAYS WHETHER THERE IS EMAIL, EVERY REASON WHY NOT, WHO STOPPED IT, AND WHAT EACH
// SERVER'S TESTS FOUND, with a server that says nothing told apart from one that is off. Where most
// tests wait for `address` it says so, and of a server that the name has left that it needs no mending.
// What somebody wrote as the reason moves no terminal's cursor.
//
// Mutation: print the first reason only, or the reason as it came, or count every open door; say of
// a node that is no mail server, of one that is asked everything, or of one that the name leads past, that more
// tests follow; leave out that agents still get what was taken, or say what they write leaves where it waits; leave
// the reader to mend what the server lacks that the name leads past, or say that of the one it leads to.
func TestEmailStatusSaysWhyThereIsNoneAndWhatEachServerFound(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	n.status = queries.EmailStatus{Enabled: true, Off: []engine.EmailOff{
		{Why: engine.EmailOffStopped, Said: "Email is stopped.", Do: "Lift the stop."},
		{Why: engine.EmailOffHeld, Said: "The company is on hold (billing)."}},
		Nodes: []queries.EmailNode{
			{Node: "node-a", Server: true, Said: true, State: coord.MailShut, Since: time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC),
				Address: "203.0.113.7", Tests: []coord.MailTest{{Name: "dns", Answer: coord.MailNo, Said: "Add the MX entry."},
					{Name: "lock", Answer: coord.MailCantTell}}},
			{Node: "node-b", Server: true, State: coord.MailOff, Tests: []coord.MailTest{}},
			{Node: "node-c", Said: true, State: coord.MailOff, Tests: []coord.MailTest{{Name: "boxes_25", Answer: coord.MailYes}}},
			{Node: "node-d", Server: true, Said: true, State: coord.MailShut, Tests: []coord.MailTest{
				{Name: "address", Answer: coord.MailNo, Said: "Add the A entry."}, {Name: "boxes_25", Answer: coord.MailYes}}}}}
	if _, _, err := n.store.CreateEmailStop(t.Context(), coord.EmailStop{By: "omar.ali", ByKind: iam.ActorOperator,
		Reason: "wrong\ncustomer \x1b[2Jtold", At: time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	out, err := n.run(t, "", "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Your agents have no email.", "Email is stopped. Lift the stop.",
		"The company is on hold (billing).", "omar.ali stopped email on 2026-12-27T07:00:00Z: wrong customer [2Jtold",
		"node-a", "shut", "2026-12-27T08:00:00Z", "203.0.113.7", "(says nothing of email)", "(no mail server)",
		"no          dns: Add the MX entry.", "can't tell  lock\n\nnode-c\n  yes         boxes_25\n\nnode-d\n",
		"no          address: Add the A entry.\n  yes         boxes_25\n  The other tests follow once `address` says yes.\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the status does not say %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, '\x1b') {
		t.Errorf("the status prints a character that moves a terminal's cursor:\n%q", out)
	}
	out, err = n.run(t, "", "status", "-json")
	var answer queries.EmailStatus
	if err != nil || json.Unmarshal([]byte(out), &answer) != nil || len(answer.Off) != 2 || len(answer.Nodes) != 4 {
		t.Errorf("-json printed %q (%v), want the node's whole answer", out, err)
	}

	n.status = queries.EmailStatus{Enabled: true, On: true, Nodes: []queries.EmailNode{
		{Node: "node-a", Server: true, Said: true, State: coord.MailOpen}, {Node: "node-b", Said: true, State: coord.MailShut}}}
	n.store = coordmemory.NewFleet()
	// A door can be open while a checking model is down, and then nobody's email is taken.
	for takes, want := range map[bool]string{true: "Email is on, and 1 server takes it.",
		false: "Email is on, and no server takes any now"} {
		n.status.Nodes[0].Takes = takes
		if out, err := n.run(t, "", "status"); err != nil || !strings.Contains(out, want) {
			t.Errorf("with an open door, and that it takes email %t, the status says %q (%v), want %q", takes, out, err, want)
		}
	}
	n.status.Nodes[0].Takes = false
	const still = "What was taken before still reaches your agents, and what they write "
	for _, c := range []struct {
		works, leaves bool
		says          string
	}{{true, true, still + "leaves all the same.\n"}, {true, false, still + "waits until the tests below let it leave.\n"}, {false, false, ""}} {
		n.status.Nodes[0].Works, n.status.Leaves = c.works, c.leaves
		if out, err := n.run(t, "", "status"); err != nil || !strings.Contains(out, c.says) || strings.Contains(out, still) != c.works {
			t.Errorf("with a server that takes none, works on emails %t, and what agents write leaves %t, the status says %q (%v)", c.works, c.leaves, out, err)
		}
	}
	n.status.NoServer = engine.EmailNoServer
	if out, err := n.run(t, "", "status"); err != nil || !strings.Contains(out, "no server takes any now. "+engine.EmailNoServer+"\n") {
		t.Errorf("with no node that can be a mail server the status says %q (%v)", out, err)
	}
	n.status.Nodes = []queries.EmailNode{
		{Node: "node-a", Server: true, Said: true, State: coord.MailOpen, Tests: []coord.MailTest{
			{Name: "address", Answer: coord.MailNo, Said: "Change the A entry."}, {Name: "lock", Answer: coord.MailYes}}},
		{Node: "node-b", Server: true, Said: true, State: coord.MailOpen, Takes: true, Tests: []coord.MailTest{{Name: "address", Answer: coord.MailYes}}},
		{Node: "node-c", Server: true, Said: true, State: coord.MailShut, Tests: []coord.MailTest{
			{Name: "address", Answer: coord.MailNo, Said: "Change it so."}, {Name: "boxes_25", Answer: coord.MailYes}}}}
	// Of one that nobody chose no other test follows either: they do where the name leads to none.
	const leads = "  The mail server's name leads to \"node-b\", so nothing has to be mended here but a no of `boxes_25` or `lock`.\n"
	out, err = n.run(t, "", "status")
	for _, want := range []string{"Change the A entry.\n  yes         lock\n" + leads + "\nnode-b\n", "Change it so.\n  yes         boxes_25\n" + leads} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("of the servers that the name leads past the status doesn't say %q (%v):\n%s", want, err, out)
		}
	}
	if strings.Count(out, "leads to") != 2 || strings.Contains(out, "The other tests follow") {
		t.Errorf("beside a server that the name leads to the status says\n%s", out)
	}
}

// THE STATUS SAYS WHETHER ANYBODY GETS IN, AND WHAT IS LEFT: the way in with when it was seen last,
// or how to try it, and each budget with its limit, what is kept for answers and when it starts
// anew. That a mail domain is young is said where it is what holds the company back. A node that
// can't read them says so, and one with email off nothing at all.
//
// Mutation: print the budgets that nobody could read as none, or the limit of a young domain as one
// that somebody can raise.
func TestEmailStatusSaysWhatIsLeftAndWhetherAnybodyGetsIn(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	seen := &engine.EmailWayIn{Answer: coord.MailYes, Last: at.Add(-time.Hour), Said: "Others get in."}
	n.status = queries.EmailStatus{Enabled: true, On: true, WayIn: seen, Budgets: []engine.EmailBudget{
		{Counts: "sent", Period: period.Day, ResetsAt: at, EmailRoom: engine.EmailRoom{Used: 40, Held: 4, Limit: 50, Left: 6},
			Shares: []engine.EmailShare{{Of: "outsiders", Percent: 75, EmailRoom: engine.EmailRoom{Limit: 38, Left: 5}}, {Of: "new", Percent: 50, EmailRoom: engine.EmailRoom{Limit: 25, Left: 3}}},
			Low:    "It is low, and rises by itself."},
		{Agent: "maya", Counts: "received", Period: period.Month, ResetsAt: at, EmailRoom: engine.EmailRoom{Used: 9, Limit: 1000, Left: 991},
			Shares:  []engine.EmailShare{{Of: "outsiders", Percent: 75, EmailRoom: engine.EmailRoom{Limit: 750, Left: 741}}, {Of: "new", Percent: 50, EmailRoom: engine.EmailRoom{Limit: 500, Left: 491}}},
			Setting: "email_budget.received.month"}}}
	out, err := n.run(t, "", "status")
	const want = `
FROM OUTSIDE
  yes         Others get in.
              The last one came on 2026-12-28T23:00:00Z.

BUDGET                   USED  KEPT  LIMIT  LEFT  FOR OUTSIDERS  FOR NEW WRITERS  STARTS ANEW
the company, sent a day  40    4     50     6     5              3                2026-12-29T00:00:00Z
maya, received a month   9     0     1000   991   741            491              2026-12-29T00:00:00Z
KEPT is for answers still to come. Outsiders have 75% of each budget together, and those of them whom no agent has answered yet 50%.
It is low, and rises by itself.
`
	if err != nil || !strings.HasSuffix(out, want) {
		t.Errorf("the status ends with\n%s\n(%v), want\n%s", out, err, want)
	}
	n.status.WayIn, n.status.Budgets = &engine.EmailWayIn{Answer: coord.MailCantTell, Said: "Nobody was seen.", Do: "Write to an agent."}, nil
	if out, err := n.run(t, "", "status"); err != nil || !strings.Contains(out, "  can't tell  Nobody was seen. Write to an agent.\n") ||
		!strings.HasSuffix(out, "\nThe email budgets can't be read at the moment.\n") {
		t.Errorf("with nothing out of the book the status is\n%s\n(%v)", out, err)
	}
	n.status = queries.EmailStatus{Budgets: []engine.EmailBudget{}}
	if out, err := n.run(t, "", "status"); err != nil || strings.Contains(out, "OUTSIDE") || strings.Contains(out, "udget") {
		t.Errorf("with email off the status is\n%s\n(%v)", out, err)
	}
}

// EACH SYSTEM'S ADDRESS IS PRINTED TO BE ENTERED THERE, alone on its line and with email off too,
// under what tells one system from another. One that isn't there is no empty line, and says what
// brings it: an email.domain, or a minute.
//
// Mutation: print the address beside the name, nothing where there is none, or have somebody wait
// for an address that no settings give.
func TestEmailStatusPrintsTheAddressOfEachSystem(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	n.status = queries.EmailStatus{Off: []engine.EmailOff{{Why: engine.EmailOffSwitch, Said: "Email is off."}}, Domain: "agents.example.com",
		Systems: []engine.EmailSystem{
			{Name: "Bills\x1b[2J", From: "billing.example.net", Agent: "maya", Address: "system.k7f3q9m2ab@agents.example.com"},
			{Name: "Orders", From: "example.net", Agent: "ben"}}}
	out, err := n.run(t, "", "status")
	if err != nil {
		t.Fatal(err)
	}
	const want = `
AT EACH SYSTEM THAT YOU LISTED, as the address its emails go to. Nobody else is to know it: the address starts the system's job.

  Bills[2J, which writes from billing.example.net, for maya
        system.k7f3q9m2ab@agents.example.com

  Orders, which writes from example.net, for ben
        (the server that answered can't say it now: ask again in a minute)
`
	if !strings.Contains(out, want) {
		t.Errorf("the status prints\n%s\nwant in it\n%s", out, want)
	}
	n.status.Domain, n.status.Systems = "", n.status.Systems[1:]
	if out, err = n.run(t, "", "status"); err != nil || strings.Contains(out, "in a minute") ||
		!strings.Contains(out, "\n        (it has one as soon as the settings have an email.domain)\n") {
		t.Errorf("without a mail domain the status prints\n%s(%v)", out, err)
	}
}

// WHAT BELONGS INTO THE DNS IS PRINTED TO BE PASTED, with email off too: its type, its name and its
// value apart, each value alone on its line, the key in pieces as well, and behind the entries of
// a kind whether they stand and what to do. The reverse name stands apart, as a name and with the
// address it belongs to. In the place of a value that nobody knows here stands where to find it. While
// there is no key yet to sign with nothing can be printed, and it says that the entries come.
//
// Mutation: print a value beside its name, the answer behind each entry of a kind, or the reverse
// name among the domain's own; print nothing before there is a key.
func TestEmailStatusPrintsWhatBelongsIntoTheDNS(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	entry := func(test, kind, name, value string, answer coord.MailAnswer, split ...string) engine.EmailEntry {
		find := ""
		if value == "" {
			find = "Where it is found for " + test + "."
		}
		return engine.EmailEntry{Entry: mailready.Entry{Test: test, Type: kind, Name: name, Value: value, Find: find, Split: split},
			Answer: answer, Said: "What is said of " + test + "."}
	}
	n.status = queries.EmailStatus{Off: []engine.EmailOff{{Why: engine.EmailOffSwitch, Said: "Email is off."}}, Entries: []engine.EmailEntry{
		entry("mx", "MX", "agents.example.com", "10 mx.agents.example.com.", coord.MailNo),
		entry("a", "A", "mx.agents.example.com", "203.0.113.7", coord.MailYes),
		entry("a", "A", "mx.agents.example.com", "", coord.MailYes),
		entry("spf", "TXT", "agents.example.com", "", coord.MailNo),
		entry("dkim", "TXT", "k1._domainkey.agents.example.com", "v=DKIM1; p=AAAABBBB", coord.MailCantTell, "v=DKIM1; p=AAAA", "BBBB"),
		entry("reverse_name", "PTR", "203.0.113.7", "mx.agents.example.com.", coord.MailNo),
	}}
	out, err := n.run(t, "", "status")
	if err != nil {
		t.Fatal(err)
	}
	const want = `
IN THE DNS OF YOUR DOMAIN. Some providers put the domain behind each name by themselves.
A new entry can take an hour or longer to be seen.

  MX    agents.example.com
        10 mx.agents.example.com.
        no: What is said of mx.

  A     mx.agents.example.com
        203.0.113.7

  A     mx.agents.example.com
        (Where it is found for a.)
        yes: What is said of a.

  TXT   agents.example.com
        (Where it is found for spf.)
        no: What is said of spf.

  TXT   k1._domainkey.agents.example.com
        v=DKIM1; p=AAAABBBB
        or in 2 pieces, where the form takes no more than 255 characters:
        v=DKIM1; p=AAAA
        BBBB
        can't tell: What is said of dkim.

WHERE YOU RENT THE SERVER, as the reverse name of its address (reverse DNS, rDNS or PTR)

  PTR   203.0.113.7
        mx.agents.example.com
        no: What is said of reverse_name.
`
	if !strings.HasSuffix(out, want) || strings.Contains(out, "within a minute") {
		t.Errorf("the entries are printed as\n%s\nwant\n%s", out, want)
	}
	n.status.Entries = nil
	for domain, comes := range map[string]bool{"agents.example.com": true, "": false} {
		n.status.Domain = domain
		if out, err := n.run(t, "", "status"); err != nil || strings.Contains(out, "What to enter in the DNS comes within a minute") != comes {
			t.Errorf("without an entry, and with the mail domain %q, the status is\n%s\n(%v)", domain, out, err)
		}
	}
}

// A STOP ASKS FOR ITS REASON, and stops nothing without one: given as a flag or typed, it is
// what the next administrator reads. A company that is stopped already is told by whom.
//
// Mutation: send a stop nobody gave a reason for.
func TestEmailStopAsksWhy(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	for _, said := range []string{"", "\n", "   \n"} {
		if out, err := n.run(t, said, "stop"); !errors.Is(err, errNotAgreed) || !strings.Contains(out, "Why is email stopped?") {
			t.Errorf("a stop answered %q printed %q and ended with %v, want it asked and nothing done", said, out, err)
		}
	}
	if len(n.calls) != 0 {
		t.Fatalf("a stop without a reason was sent: %v", n.calls)
	}
	if out, err := n.run(t, "a customer complained\n", "stop"); err != nil || !strings.Contains(out, "Email is stopped on every server") {
		t.Fatalf("a stop with a typed reason printed %q (%v)", out, err)
	}
	stop, _, _ := n.store.EmailStop(t.Context())
	if stop.Reason != "a customer complained" || stop.By != "jane.founder" {
		t.Errorf("the stop on record is %+v", stop)
	}
	out, err := n.run(t, "", "stop", "-reason", "the bill")
	if err != nil || !strings.Contains(out, "stopped already") || !strings.Contains(out, "a customer complained") {
		t.Errorf("a second stop printed %q (%v), want who stopped email first and why", out, err)
	}
}

// A LIFT SHOWS THE STOP AND LIFTS THAT ONE ALONE: who stopped email and why comes before the
// question, a no or no answer lifts nothing, and a stop set while somebody thinks about the
// first is left standing.
//
// Mutation: lift without the question, or whichever stop stands.
func TestEmailResumeLiftsTheStopItShowed(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	if out, err := n.run(t, "", "resume"); err != nil || !strings.Contains(out, "isn't stopped") || slices.Contains(n.calls, "DELETE /email/stop") {
		t.Errorf("a lift with no stop printed %q (%v) after %v", out, err, n.calls)
	}
	stand := func(reason string) coord.EmailStop {
		t.Helper()
		stop, ok, err := n.store.CreateEmailStop(t.Context(), coord.EmailStop{By: "omar.ali", ByKind: iam.ActorOperator,
			Reason: reason, At: time.Now()})
		if err != nil || !ok {
			t.Fatalf("CreateEmailStop = (%v, %v)", ok, err)
		}
		return stop
	}
	// A stop this version can't read is shown for what it is, and lifted all the same.
	n.unread = true
	stand("a reason in another shape")
	if out, err := n.run(t, "y\n", "resume"); err != nil || !strings.Contains(out, "Somebody stopped email. The Crewlet that answers can't read why") ||
		!strings.Contains(out, "The stop is lifted.") {
		t.Errorf("a lift of a stop the node can't read printed %q (%v)", out, err)
	}
	n.unread = false
	first := stand("the bill")
	for _, said := range []string{"", "n\n"} {
		out, err := n.run(t, said, "resume")
		if !errors.Is(err, errNotAgreed) || !strings.Contains(out, "omar.ali stopped email on") || !strings.Contains(out, "the bill") {
			t.Errorf("a lift answered %q printed %q and ended with %v, want the stop shown and nothing done", said, out, err)
		}
	}
	n.before = func() {
		n.before = nil
		if ok, err := n.store.DeleteEmailStop(t.Context(), first.Version); err != nil || !ok {
			t.Errorf("DeleteEmailStop = (%v, %v)", ok, err)
		}
		stand("another customer complained")
	}
	if _, err := n.run(t, "y\n", "resume"); err == nil || !strings.Contains(err.Error(), "stopped email again") {
		t.Errorf("a lift of a stop somebody replaced ended with %v, want it refused", err)
	}
	if stop, found, _ := n.store.EmailStop(t.Context()); !found || stop.Reason != "another customer complained" {
		t.Errorf("after it %+v stands (%t), want the later stop", stop, found)
	}
	if out, err := n.run(t, "", "resume", "-yes"); err != nil || !strings.Contains(out, "The stop is lifted.") {
		t.Errorf("a lift with -yes printed %q (%v)", out, err)
	}
	if _, found, _ := n.store.EmailStop(t.Context()); found {
		t.Error("the stop still stands")
	}
}

// emailAt is `crewlet email` against the node at base: email runs one that has to work, and once waits until
// the node's status is as holds says, off being why it has no email. ONCE ASKS A NODE AGAIN THAT GAVE NO ANSWER,
// or refused for now, as one on a busy machine does: its minute is the test's patience, and no single answer's.
func emailAt(t *testing.T, base string) (email func(args ...string) string,
	once func(what string, holds func(s queries.EmailStatus, off []engine.EmailOffWhy) bool),
) {
	email = func(args ...string) string {
		t.Helper()
		out, errs, err := cli(t, append(append([]string{"email"}, args...), "-api", base)...)
		if err != nil {
			t.Fatalf("crewlet email %s: %v\n%s", strings.Join(args, " "), err, errs)
		}
		return out
	}
	return email, func(what string, holds func(s queries.EmailStatus, off []engine.EmailOffWhy) bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := awaitUntil(ctx, "never "+what, func(context.Context) (bool, string) {
			//nolint:contextcheck // A command is a process of its own, and so is its context.
			out, errs, err := cli(t, "email", "status", "-json", "-api", base)
			if comesBack(err) {
				return false, err.Error()
			} else if err != nil {
				t.Fatalf("crewlet email status: %v\n%s", err, errs)
			}
			var s queries.EmailStatus
			if err := json.Unmarshal([]byte(out), &s); err != nil {
				t.Fatalf("the status is %q: %v", out, err)
			}
			var off []engine.EmailOffWhy
			for _, o := range s.Off {
				off = append(off, o.Why)
			}
			return holds(s, off), out
		}, func() string { return "nothing" }); err != nil {
			t.Fatal(err)
		}
	}
}

// A TEST'S WAIT FOR A NODE GOES ON AFTER A QUESTION WITHOUT AN ANSWER, and after one that the node refuses for now:
// both are what a busy machine makes of it, and neither says that what is waited for won't come.
//
// Mutation: ask for the status as a command that has to work.
func TestAWaitForANodesEmailGoesOnWhileTheNodeIsBusy(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch asked.Add(1) {
		case 1:
			panic(http.ErrAbortHandler) // and no answer
		case 2:
			httpjson.Unavailable(w, httpjson.CodeUnavailable, 1)
		default:
			httpjson.Write(w, http.StatusOK, queries.EmailStatus{On: true})
		}
	}))
	t.Cleanup(node.Close)
	_, once := emailAt(t, node.URL)
	once("had email", func(s queries.EmailStatus, off []engine.EmailOffWhy) bool { return s.On && len(off) == 0 })
	if got := asked.Load(); got != 3 {
		t.Errorf("the node was asked %d times, want until it answered, 3", got)
	}
}

// THE COMMAND WAITS PAST THE NODE'S OWN END OF A QUESTION ABOUT EMAIL: a node ends one after
// [queries.EmailAnsweredWithin] and says what it waited for, and a command that gave up first would say no more than
// that the node is busy.
func TestTheCommandWaitsPastANodesEndOfAQuestionAboutEmail(t *testing.T) {
	t.Parallel()
	if nodeRequestTimeout <= queries.EmailAnsweredWithin {
		t.Errorf("the command waits %s, and a node may look for the answer for %s", nodeRequestTimeout, queries.EmailAnsweredWithin)
	}
}

// THE STOP OF EMAIL ON A REAL NODE, as `crewlet run` wires it, each command against the node
// itself: a stop made through its API is one the node hears by its own watch and holds
// email back for, until it is lifted. The node says on its record that it can take on the work an
// email starts, since another server opens its door by that.
//
// Mutation: start no watch of the stop, carry nothing, or leave the question or the routes off the
// node.
func TestEmailIsStoppedAndResumedOnARealNode(t *testing.T) {
	t.Parallel()
	boot := bootstrapFor(t, reservePort(t))
	e := testEngineWith(t, engine.Options{Bootstrap: boot})
	surface, err := serveNode(t, boot, e)
	if err != nil {
		t.Fatalf("serve: %v", err)
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	if err := e.Start(t.Context()); err != nil {
		t.Fatalf("start the node: %v", err)
	}
	email, once := emailAt(t, boot.API.ExternalURL)
	switched := []engine.EmailOffWhy{engine.EmailOffSwitch}
	once("said that email is switched off, and what it carries of it", func(s queries.EmailStatus, off []engine.EmailOffWhy) bool {
		return slices.Equal(off, switched) && s.Stop == nil && len(s.Nodes) == 1 && s.Nodes[0].Said &&
			s.Nodes[0].Carries > 0 && s.Nodes[0].State == coord.MailOff
	})
	if out := email("resume"); !strings.Contains(out, "isn't stopped") {
		t.Errorf("a lift with no stop printed %q", out)
	}
	email("stop", "-reason", "a customer complained")
	once("heard of the stop", func(s queries.EmailStatus, off []engine.EmailOffWhy) bool {
		return slices.Equal(off, append(switched, engine.EmailOffStopped)) && s.Stop != nil && s.Stop.Reason == "a customer complained"
	})
	// ITS BOOK OF EMAILS ANSWERS, although the company never had one: an empty one, which an
	// administrator lists and erases from like any other.
	if out := email("list", "-largest"); !strings.Contains(out, "There is no email here.") {
		t.Errorf("a list on a node without an email printed %q", out)
	}
	if out := email("erase", "-all", "-yes"); !strings.Contains(out, "nothing was erased") {
		t.Errorf("an erase of nothing printed %q", out)
	}
	if _, errs, err := cli(t, "email", "show", uuid.NewString(), "-api", boot.API.ExternalURL); err == nil {
		t.Errorf("an email that isn't there is shown: %s", errs)
	}
	email("resume", "-yes")
	once("heard of the lift", func(s queries.EmailStatus, off []engine.EmailOffWhy) bool {
		return slices.Equal(off, switched) && s.Stop == nil
	})
}

// THE SWITCH ON A REAL NODE, as `crewlet run` wires it: `on` is a change of the settings that the node runs.
// They refuse it for what they lack, and with all of it there the node has email until it is off again.
// Neither checking model has a program here, so none is asked.
//
// Mutation: have the settings say that email is off.
func TestEmailIsSwitchedOnARealNode(t *testing.T) {
	t.Parallel()
	// Made before the node, so that it's removed after it: the two models' logins are written there until the node ends.
	dir := t.TempDir()
	n := bootUnconfigured(t, cliFixtureToken)
	if err := n.e.Start(t.Context()); err != nil {
		t.Fatalf("start the node: %v", err)
	}
	n.reconcile()
	email, once := emailAt(t, n.base)
	if err := n.settle(n.put(companyYAML)); err != nil {
		t.Fatal(err)
	}
	if out, _, err := cli(t, "email", "on", "-api", n.base); err == nil || !strings.Contains(err.Error(), "email.domain") {
		t.Errorf("turning email on without a mail domain printed %q (%v)", out, err)
	}
	entries := "  llm:\n"
	for _, name := range []string{"big", "other"} {
		entries += fmt.Sprintf("    %s: {harness: claude-code, model: sonnet, state_dir: %s, overrides: {binary: %s}}\n",
			name, filepath.Join(dir, name), filepath.Join(dir, "no-such-program"))
	}
	if err := n.settle(n.put(strings.Replace(companyYAML, "  llm:\n", entries, 1) + `email:
  domain: agents.example.com
  server_name: mx.agents.example.com
  contact: https://example.com/contact
  postmaster: ceo
  checks: {model: big, second_model: other}
`)); err != nil {
		t.Fatal(err)
	}
	if out := email("on"); !strings.Contains(out, "Email is on in the company's settings.") {
		t.Errorf("turning email on printed %q", out)
	}
	once("had email", func(s queries.EmailStatus, off []engine.EmailOffWhy) bool { return s.Enabled && s.On && len(off) == 0 })
	email("off")
	once("heard that it is off", func(s queries.EmailStatus, off []engine.EmailOffWhy) bool {
		return !s.Enabled && slices.Equal(off, []engine.EmailOffWhy{engine.EmailOffSwitch})
	})
}

// A WRITE THE NODE NEVER ANSWERED MAY HAVE BEEN DONE, and the command says so.
//
// Mutation: report a lost answer as a refusal.
func TestAnEmailWriteWithoutAnAnswerSaysItMayBeDone(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	var out, errs strings.Builder
	err := runEmail(tokenEnviron(cliFixtureToken), []string{"stop", "-reason", "x", "-api", server.URL}, strings.NewReader(""), &out, &errs)
	if err == nil || !strings.Contains(err.Error(), "may be stopped or not") {
		t.Errorf("a stop whose answer was lost ended with %v", err)
	}
}
