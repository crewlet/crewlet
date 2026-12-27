package emailapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
)

// state is how email stands on the node.
type state struct {
	is  engine.EmailState
	err error
}

func (s state) EmailState(context.Context) (engine.EmailState, error) { return s.is, s.err }

var (
	on     = state{is: engine.EmailState{Enabled: true}}
	halted = state{is: engine.EmailState{Enabled: true, Off: []engine.EmailOff{{Why: engine.EmailOffStopped}}}}
)

// chart is a company in which cto leads maya and nobody else.
type chart struct{ authz.NoChart }

func (chart) Leads(_ context.Context, actor, subject string) (bool, error) {
	return actor == "cto" && subject == "maya", nil
}
func (chart) LeadsAnyone(_ context.Context, actor string) (bool, error) { return actor == "cto", nil }

// mails serves the routes over a book, in a company whose email stands so.
func mails(t *testing.T, book emailapi.Book, stands state, audit *audits) http.Handler {
	t.Helper()
	clock := fleettime.New(nil, nil)
	sources := queries.Sources{EmailBook: book, Chart: chart{}, FleetTime: clock}
	svc, err := emailapi.New(emailapi.Options{Audit: audit, Clock: clock, Book: book, State: stands,
		Readable: sources.ReadableEmail, Failed: failed, Now: func() time.Time { return monday.Add(100 * 24 * time.Hour) }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := svc.Routes(mux); err != nil {
		t.Fatal(err)
	}
	return mux
}

// failed answers a question's error with the status that the API gives it.
func failed(w http.ResponseWriter, _ *http.Request, _ string, err error) {
	var refusal *queries.Refusal
	switch {
	case errors.As(err, &refusal):
		status, code, detail := authz.RefusalFields(refusal.Decision)
		httpjson.FailWithFields(w, status, code, detail)
	case errors.Is(err, queries.ErrNotFound):
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
	default:
		httpjson.Unavailable(w, httpjson.CodeUnavailable, 1)
	}
}

// monday is when a [booktest.Shelf] begins.
var monday = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

var tom, eve = booktest.Outsider("tom@customer.example", "Tom"), booktest.Outsider("eve@stranger.example", "Eve")

func letter(from email.Party, to ...string) booktest.Letter {
	return booktest.Letter{From: from, To: to, Subject: "An order", Text: "Where is it?"}
}

// erase sends one erase as an administrator.
func erase(t *testing.T, h http.Handler, query, body string) answered {
	t.Helper()
	return ask(t, h, admin(), query, body)
}

func ask(t *testing.T, h http.Handler, as iam.Principal, query, body string) answered {
	t.Helper()
	req := httptest.NewRequestWithContext(iam.WithPrincipal(t.Context(), as), http.MethodPost, "/email/erase"+query, strings.NewReader(body))
	return send(t, h, req)
}

// left is the ids of all emails that are in the book.
func left(t *testing.T, shelf *booktest.Shelf) (ids []uuid.UUID) {
	t.Helper()
	shown, _, err := shelf.List(t.Context(), email.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range shown {
		ids = append(ids, m.ID)
	}
	return ids
}

// SOMEBODY WHO ASKS TO BE FORGOTTEN IS: one erase takes every email to and from an address, whoever
// of the company has it and however far it got, and nobody else's. What it takes is said before,
// the erase itself has to repeat how many that is, and what it doesn't reach is said after.
//
// Mutation: erase without the number, or with another one.
func TestAnErasedAddressIsNowhere(t *testing.T) {
	t.Parallel()
	shelf, audit := booktest.NewShelf(t), &audits{}
	first := shelf.Bring(letter(tom, "maya", "ben"))
	shelf.Checked(shelf.Reply(first, "It left on Monday."), email.WordSend)
	shelf.Pass(time.Hour)
	refused := letter(tom, "carl")
	refused.Word = email.WordSpam
	last := shelf.Bring(refused)
	other := shelf.Bring(letter(booktest.Outsider("tim@customer.example", "Tim"), "maya"))
	h := mails(t, shelf, on, audit)
	const toms = `{"address": "Tom@Customer.example"}`

	look := erase(t, h, "?dry_run=true", toms)
	if look.status != http.StatusOK || look.body["emails"] != 4.0 || look.body["more"] != false ||
		fmt.Sprint(look.body["agents"]) != "[ben carl maya]" || look.body["oldest"] != first.At.Format(time.RFC3339) ||
		look.body["newest"] != last.At.Format(time.RFC3339) {
		t.Errorf("a look at what goes answers %+v", look)
	}
	for _, query := range []string{"", "?confirm=3", "?confirm=four", "?dry_run=true&confirm=3"} {
		got := erase(t, h, query, toms)
		if said, _ := got.body["detail"].(string); got.status != http.StatusUnprocessableEntity || !strings.Contains(said, "4 emails would go") {
			t.Errorf("an erase with %q is answered %+v, want it refused with the number", query, got)
		}
	}
	if query := "?dry_run=yes&confirm=4"; erase(t, h, query, toms).status != http.StatusBadRequest {
		t.Errorf("%s is taken for something", query)
	}
	if n := len(left(t, shelf)); n != 5 {
		t.Fatalf("before the erase %d emails are left", n)
	}
	got := erase(t, h, "?confirm=4", toms)
	stays, _ := got.body["stays"].([]any)
	if got.status != http.StatusOK || got.body["erased"] != 4.0 || got.body["more"] != false || len(stays) != len(emailapi.Stays) {
		t.Errorf("the erase is answered %+v", got)
	}
	if ids := left(t, shelf); !slices.Equal(ids, []uuid.UUID{other.ID}) {
		t.Errorf("%d emails are left, want Tim's alone", len(ids))
	}
	// Five calls were to erase, and a look is no act.
	acts := audit.last(t, 5)
	if acts.Tool != emailapi.AuditEraseAddress || acts.Outcome != types.AuditApplied || acts.Count != 4 || acts.OperatorID != "jane.founder" {
		t.Errorf("the erase was audited as %+v", acts)
	}
}

// WHAT IS OLDER THAN A DATE GOES, and nothing younger. A date less than a day back is refused, since
// somebody may still wait for an answer to what came since.
//
// Mutation: take any date.
func TestAnEraseByDateLeavesWhatIsYounger(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	shelf.Bring(letter(tom, "maya"))
	shelf.Pass(24 * time.Hour)
	young := shelf.Bring(letter(eve, "maya"))
	h := mails(t, shelf, on, &audits{})
	older := func(than time.Time) string { return `{"older_than": "` + than.Format(time.RFC3339) + `"}` }
	if got := erase(t, h, "?confirm=1", older(young.At)); got.status != http.StatusOK || got.body["erased"] != 1.0 {
		t.Errorf("an erase of what is older is answered %+v", got)
	}
	if ids := left(t, shelf); !slices.Equal(ids, []uuid.UUID{young.ID}) {
		t.Errorf("%d emails are left, want the younger one", len(ids))
	}
	now := monday.Add(100 * 24 * time.Hour) // the clock of the routes
	for _, than := range []time.Time{now, now.Add(-23 * time.Hour), now.Add(365 * 24 * time.Hour)} {
		if got := erase(t, h, "?confirm=1", older(than)); got.status != http.StatusBadRequest {
			t.Errorf("an erase of what is older than %s is answered %+v at %s", than, got, now)
		}
	}
}

// EVERYTHING GOES ONLY WHILE EMAIL IS OFF, and so does what waits to go out: while it is on, a
// writer who was promised an answer would hear nothing. Off has to be sure: a node that hasn't
// read whether somebody stopped email knows no more than one that is on.
//
// Mutation: take any reason why a node has no email for one, or none.
func TestAllEmailGoesOnlyWhileEmailIsOff(t *testing.T) {
	t.Parallel()
	off := func(why ...engine.EmailOffWhy) state {
		var s state
		for _, w := range why {
			s.is.Off = append(s.is.Off, engine.EmailOff{Why: w})
		}
		return s
	}
	for name, tc := range map[string]struct {
		stands state
		status int
	}{
		"on":                                    {on, http.StatusConflict},
		"stopped":                               {halted, http.StatusOK},
		"switched off":                          {off(engine.EmailOffSwitch), http.StatusOK},
		"on hold":                               {off(engine.EmailOffHeld), http.StatusOK},
		"off, with the stop unread":             {off(engine.EmailOffSwitch, engine.EmailOffStopUnread), http.StatusOK},
		"perhaps stopped":                       {off(engine.EmailOffStopUnread), http.StatusConflict},
		"perhaps on hold":                       {off(engine.EmailOffHoldUnread), http.StatusConflict},
		"unknown to a node without a company":   {off(engine.EmailOffNoCompany), http.StatusConflict},
		"unknown to a node without its answers": {state{err: errAway}, http.StatusServiceUnavailable},
	} {
		for _, what := range []struct {
			body  string
			takes int
			verb  string
		}{{`{"waiting": true}`, 1, emailapi.AuditEraseWaiting}, {`{"all": true}`, 3, emailapi.AuditEraseAll}} {
			shelf, audit := booktest.NewShelf(t), &audits{}
			shelf.Checked(shelf.Reply(shelf.Bring(letter(tom, "maya")), "It left on Monday."), email.WordSend)
			shelf.Bring(letter(eve, "ben"))
			h := mails(t, shelf, tc.stands, audit)
			got := erase(t, h, "?confirm="+strconv.Itoa(what.takes), what.body)
			took := 3 - len(left(t, shelf))
			if want := map[bool]int{true: what.takes}[tc.status == http.StatusOK]; got.status != tc.status || took != want {
				t.Errorf("with email %s, %s is answered %d and takes %d, want %d and %d", name, what.body, got.status, took, tc.status, want)
			}
			if acts := audit.last(t, 1); acts.Tool != what.verb || acts.Count != took {
				t.Errorf("with email %s, %s is audited as %+v", name, what.body, acts)
			}
			if look := erase(t, h, "?dry_run=true", what.body); look.status != tc.status {
				t.Errorf("with email %s, a look at %s is answered %d, want %d", name, what.body, look.status, tc.status)
			}
		}
	}
}

// AN ERASE NAMES ONE THING. One that names nothing would take everything, and two together what
// nobody meant. A name nobody knows is refused: passed over, a wrong word for the address would
// leave the date beside it, and every email that is older would go.
//
// Mutation: take the first thing of a body and leave the rest.
func TestAnEraseNamesOneThing(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	shelf.Bring(letter(tom, "maya"))
	h := mails(t, shelf, halted, &audits{})
	older := `"older_than": "` + monday.Format(time.RFC3339) + `"`
	if got := erase(t, h, "?dry_run=true", "{"+older+"}"); got.status != http.StatusOK {
		t.Fatalf("the premise: a look at what is older is answered %+v", got)
	}
	for _, body := range []string{"", "{}", `{"address": ""}`, `{"address": "tom"}`, `{"address": "tom@customer.example, eve@stranger.example"}`,
		`{"address": "tom@customer.example", "all": true}`, `{"address": "tom@customer.example", ` + older + `}`,
		`{"mail": "tom@customer.example", ` + older + `}`, `{"older_than": "yesterday"}`, `{"older_than": ""}`, `{"waiting": true, "all": true}`,
		`{"all": false}`, `{"all": "yes"}`, `{"all": true} {"all": true}`, `["all"]`} {
		for _, query := range []string{"?confirm=1", "?dry_run=true"} {
			got := erase(t, h, query, body)
			if said := fmt.Sprint(got.body); got.status != http.StatusBadRequest || strings.Contains(said, "tom@") {
				t.Errorf("%s with %s is answered %+v, want it refused and nothing repeated", body, query, got)
			}
		}
	}
	if len(left(t, shelf)) != 1 {
		t.Error("an erase that names nothing took something")
	}
}

// ERASING IS AN ADMINISTRATOR'S, with a proof that is fresh, as erasing messages of the chat is.
// The agent's lead reads its email and erases none, and no agent does. Looking at what would go
// asks for no fresh proof, since it changes nothing. Ask Crewlet may bring a request that a
// person approved; what it checks before that has to be whole, or the person approves one that
// is refused.
//
// Mutation: mount the route on the right to read.
func TestOnlyAdministratorsErase(t *testing.T) {
	t.Parallel()
	stale, lead := admin(), person("cora.lead")
	stale.ReauthAt, lead.Seat = fleettime.Lapse{}, "cto"
	agent := person("maya", iam.AllGrants...)
	agent.Kind, agent.Seat = iam.KindSeat, "maya"
	assistant := func(scope iam.AssistScope) iam.Principal {
		p := admin()
		p.Via, p.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), scope
		return p
	}
	const toms = `{"address": "tom@customer.example"}`
	for name, tc := range map[string]struct {
		as          iam.Principal
		look, erase int
	}{
		"an administrator":                        {admin(), http.StatusOK, http.StatusOK},
		"an administrator with an old proof":      {stale, http.StatusOK, http.StatusForbidden},
		"the agent's lead":                        {lead, http.StatusForbidden, http.StatusForbidden},
		"an agent":                                {agent, http.StatusForbidden, http.StatusForbidden},
		"Ask Crewlet with an approved request":    {assistant(iam.AssistScopeExec), http.StatusOK, http.StatusOK},
		"Ask Crewlet while it reads for somebody": {assistant(iam.AssistScopeRead), http.StatusOK, http.StatusForbidden},
	} {
		shelf := booktest.NewShelf(t)
		shelf.Bring(letter(tom, "maya"))
		h := mails(t, shelf, on, &audits{})
		if got := ask(t, h, tc.as, "?dry_run=true&confirm=1", toms); got.status != tc.look {
			t.Errorf("%s looks and is answered %+v, want %d", name, got, tc.look)
		}
		// Whoever asks how many go doesn't know it yet. A request that a person is to approve has
		// to say it, or it is refused after that.
		_, _, assisted := strings.Cut(name, "Ask Crewlet")
		want := tc.look
		if assisted {
			want = http.StatusUnprocessableEntity
		}
		if got := ask(t, h, tc.as, "?dry_run=true", toms); got.status != want {
			t.Errorf("%s asks how many go and is answered %+v, want %d", name, got, want)
		}
		if got := ask(t, h, tc.as, "?confirm=1", toms); got.status != tc.erase {
			t.Errorf("%s erases and is answered %+v, want %d", name, got, tc.erase)
		}
		if gone := len(left(t, shelf)) == 0; gone != (tc.erase == http.StatusOK) {
			t.Errorf("after %s the email is gone: %v", name, gone)
		}
	}
}

// broken is a book whose deletion or list breaks off.
type broken struct {
	*booktest.Shelf
	gone      int
	list, del error
}

func (b broken) List(ctx context.Context, f email.Filter) ([]email.Message, bool, error) {
	if b.list != nil {
		return nil, false, b.list
	}
	return b.Shelf.List(ctx, f)
}

func (b broken) Delete(ctx context.Context, f email.Filter) (int, error) {
	if b.del != nil {
		return b.gone, b.del
	}
	return b.Shelf.Delete(ctx, f)
}

// AN ERASE THAT BROKE OFF SAYS WHAT WENT, and never that nothing did or all of it: whoever asked
// goes home otherwise with the rest still there. It is audited as one that may have been made.
//
// Mutation: answer a deletion that failed half-way as failed.
func TestAnEraseThatBreaksOffSaysWhatWent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		over    broken
		says    string
		outcome types.AuditOutcome
	}{
		"half-way":                   {broken{gone: 200, del: errAway}, "200 emails went", types.AuditUnknown},
		"at the start":               {broken{del: errAway}, "nothing was", types.AuditFailed},
		"with nobody able to say":    {broken{del: emaildomain.ErrUnsure}, "can say whether", types.AuditUnknown},
		"before it was even counted": {broken{list: errAway}, "nothing was", types.AuditFailed},
	} {
		shelf, audit := booktest.NewShelf(t), &audits{}
		shelf.Bring(letter(tom, "maya"))
		tc.over.Shelf = shelf
		got := erase(t, mails(t, tc.over, on, audit), "?confirm=1", `{"address": "tom@customer.example"}`)
		if said, _ := got.body["detail"].(string); got.status != http.StatusServiceUnavailable || !strings.Contains(said, tc.says) ||
			got.body["erased"] != float64(tc.over.gone) {
			t.Errorf("an erase that breaks off %s is answered %+v", name, got)
		}
		if acts := audit.last(t, 1); acts.Outcome != tc.outcome || acts.Count != tc.over.gone {
			t.Errorf("one that breaks off %s is audited as %+v, want %s", name, acts, tc.outcome)
		}
	}
}

// slow is a book whose deletion takes until its time is over, by when some emails have gone, and
// that lists as many emails as somebody says.
type slow struct {
	*booktest.Shelf
	gone, holds int
}

func (b slow) Delete(ctx context.Context, _ email.Filter) (int, error) {
	<-ctx.Done()
	return b.gone, ctx.Err()
}

func (b slow) List(_ context.Context, f email.Filter) ([]email.Message, bool, error) {
	from := 0
	if f.BeforeID != uuid.Nil {
		from = int(f.BeforeID[15]) | int(f.BeforeID[14])<<8 | int(f.BeforeID[13])<<16
	}
	const page = 499
	var shown []email.Message
	for i := from + 1; i <= b.holds && len(shown) < page; i++ {
		shown = append(shown, email.Message{ID: uuid.UUID{13: byte(i >> 16), 14: byte(i >> 8), 15: byte(i)}, Agent: "maya", At: monday})
	}
	return shown, from+len(shown) < b.holds, nil
}

// A LARGE ERASE GOES IN ROUNDS. One whose time is over says how many went and that there are more, so
// whoever asked goes on; one that got nowhere has failed, or he would go on for ever. Emails are
// counted up to a number that is the same on every node, however long its pages are.
//
// Mutation: say that there are more after a round that took none.
func TestAnEraseThatRunsOutOfTimeGoesOnInRounds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		over   slow
		status int
		emails int
		more   bool
	}{
		"that got somewhere":   {slow{gone: 4000, holds: 9000}, http.StatusOK, 9000, false},
		"that got nowhere":     {slow{holds: 9000}, http.StatusServiceUnavailable, 9000, false},
		"of more than counted": {slow{gone: 4000, holds: 12_000}, http.StatusOK, emailapi.Counted, true},
	} {
		clock := fleettime.New(nil, nil)
		svc, err := emailapi.New(emailapi.Options{Audit: &audits{}, Clock: clock, Book: tc.over, State: halted, Readable: queries.Sources{}.ReadableEmail,
			Failed: failed})
		if err != nil {
			t.Fatal(err)
		}
		svc.EraseFor(time.Millisecond)
		h := http.NewServeMux()
		if err := svc.Routes(h); err != nil {
			t.Fatal(err)
		}
		if look := erase(t, h, "?dry_run=true", `{"all": true}`); look.body["emails"] != float64(tc.emails) || look.body["more"] != tc.more {
			t.Errorf("a look before a round %s answers %+v, want %d", name, look, tc.emails)
		}
		got := erase(t, h, "?confirm="+strconv.Itoa(tc.emails), `{"all": true}`)
		if got.status != tc.status || got.body["erased"] != float64(tc.over.gone) || tc.status == http.StatusOK && got.body["more"] != true {
			t.Errorf("a round %s is answered %+v, want %d", name, got, tc.status)
		}
	}
}

// AN ADDRESS IS IN NO LINE THAT IS KEPT: not in a log line, an audit record or a refusal, whatever
// became of the erase.
//
// Mutation: log what an erase was asked for.
func TestAnAddressIsInNoPathAndNoLine(t *testing.T) {
	records := logged(t)
	audit := &audits{}
	for _, over := range []broken{{}, {del: errAway}, {gone: 3, del: errAway}, {list: errAway}} {
		shelf := booktest.NewShelf(t)
		shelf.Bring(letter(tom, "maya"))
		over.Shelf = shelf
		h := mails(t, over, on, audit)
		for _, query := range []string{"?confirm=1", "?confirm=7", ""} {
			if got := erase(t, h, query, `{"address": "tom@customer.example"}`); strings.Contains(fmt.Sprint(got.body), "customer.example") {
				t.Errorf("%s is answered with the address: %+v", query, got)
			}
		}
	}
	if lines := records.String(); !strings.Contains(lines, "emails_erased") || strings.Contains(lines, "customer") || strings.Contains(lines, "tom") {
		t.Errorf("the log says:\n%s", lines)
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	if said := fmt.Sprintf("%+v", audit.rows); len(audit.rows) != 12 || strings.Contains(said, "customer") {
		t.Errorf("the audit says %s", said)
	}
}

// logged is what the process logs for the rest of t, which must not run in parallel: the logger
// is the process's.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	logging.Configure(slog.LevelDebug, logging.FormatJSON, &buf)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	return &buf
}

// original asks for an original as somebody.
func original(t *testing.T, h http.Handler, as iam.Principal, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(iam.WithPrincipal(t.Context(), as), http.MethodGet, "/email/messages/"+id+"/original", http.NoBody)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// THE ORIGINAL OPENS FOR PEOPLE ONLY: the agent's lead and administrators, and never an agent or Ask
// Crewlet, which get what the checks let through and nothing else.
//
// Mutation: hand it out on the router's admission alone.
func TestTheOriginalOpensForPeopleOnly(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	mayas, bens := shelf.Bring(letter(tom, "maya")), shelf.Bring(letter(tom, "ben"))
	h := mails(t, shelf, on, &audits{})
	lead := person("cora.lead")
	lead.Seat = "cto"
	agent := func(seat string) iam.Principal {
		p := person(seat, iam.AllGrants...)
		p.Kind, p.Seat = iam.KindSeat, seat
		return p
	}
	assistant := admin()
	assistant.Via, assistant.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), iam.AssistScopeRead
	token := admin()
	token.Via = iam.MachineTokenPrefix + uuid.NewString()
	for name, tc := range map[string]struct {
		as            iam.Principal
		mayas, others int
	}{
		"an administrator":            {admin(), http.StatusOK, http.StatusOK},
		"an administrator's token":    {token, http.StatusOK, http.StatusOK},
		"the agent's lead":            {lead, http.StatusOK, http.StatusForbidden},
		"a colleague with every app":  {person("omar.ali", iam.Apps...), http.StatusForbidden, http.StatusForbidden},
		"the agent itself":            {agent("maya"), http.StatusForbidden, http.StatusForbidden},
		"an agent that leads it":      {agent("cto"), http.StatusForbidden, http.StatusForbidden},
		"Ask Crewlet for whoever may": {assistant, http.StatusForbidden, http.StatusForbidden},
	} {
		for id, want := range map[uuid.UUID]int{mayas.ID: tc.mayas, bens.ID: tc.others} {
			got := original(t, h, tc.as, id.String())
			if got.Code != want || (got.Code == http.StatusOK) != (got.Body.String() == letter(tom).Raw()) {
				t.Errorf("%s gets %d with %q, want %d", name, got.Code, got.Body, want)
			}
		}
	}
	if got := original(t, h, admin(), uuid.NewString()); got.Code != http.StatusNotFound {
		t.Errorf("an email that isn't there is answered %d", got.Code)
	}
	if got := original(t, h, admin(), "last"); got.Code != http.StatusBadRequest {
		t.Errorf("an id that is none is answered %d", got.Code)
	}
}

// A STRANGER'S FILE IS A DOWNLOAD AND NEVER A PAGE, whatever it says that it is: of no kind, to be
// saved, under a name that is ours and holds no word of the email.
//
// Mutation: name its kind, or show it in place.
func TestTheOriginalIsADownloadUnderANameOfOurs(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	page := booktest.Letter{From: eve, To: []string{"maya"}, Subject: `../invoice".html`, Text: "<script>alert(1)</script>"}
	came := shelf.Bring(page)
	sent := shelf.Reply(shelf.Bring(letter(tom, "maya")), "It left on Monday.")
	h := mails(t, shelf, on, &audits{})
	for _, tc := range []struct {
		m    email.Message
		want string
	}{{came, page.Raw()}, {sent, "Finished: It left on Monday."}} {
		got := original(t, h, admin(), tc.m.ID.String())
		if got.Code != http.StatusOK || got.Body.String() != tc.want {
			t.Errorf("the original of an email that is %s is answered %d with %q", tc.m.State, got.Code, got.Body)
		}
		for header, want := range map[string]string{"Content-Type": "application/octet-stream", "X-Content-Type-Options": "nosniff",
			"Content-Disposition": "attachment; filename=email-" + tc.m.ID.String() + ".eml", "Cache-Control": "no-store"} {
			if said := got.Header().Get(header); said != want {
				t.Errorf("%s is %q, want %q", header, said, want)
			}
		}
	}
}

// cut is a book whose originals fail behind some bytes.
type cut struct {
	*booktest.Shelf
	after string
	err   error
}

func (b cut) Original(context.Context, uuid.UUID) (io.ReadCloser, error) {
	if b.after == "" {
		return nil, b.err
	}
	return io.NopCloser(io.MultiReader(strings.NewReader(b.after), failing{b.err})), nil
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// AN ORIGINAL THAT BREAKS OFF IS NEVER TAKEN FOR A WHOLE ONE: near its beginning it is refused, and
// further on the connection ends without the end of the answer. What is broken for good is told
// apart from a store that is away, and an email without a file has nothing to download.
//
// Mutation: take the end of a link for the end of the file.
func TestAnOriginalThatBreaksOffIsNoWholeOne(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	came := shelf.Bring(letter(tom, "maya"))
	refused := letter(tom, "maya")
	refused.Rule = "macros"
	none := shelf.Bring(refused)
	if got := original(t, mails(t, shelf, on, &audits{}), admin(), none.ID.String()); got.Code != http.StatusNotFound {
		t.Errorf("the original of a refused email is answered %d with %q", got.Code, got.Body)
	}
	for name, tc := range map[string]struct {
		over   cut
		status int
	}{
		"a store that is away":                     {cut{err: errAway}, http.StatusServiceUnavailable},
		"a broken file":                            {cut{err: emaildomain.ErrUnreadable}, http.StatusInternalServerError},
		"a link that ends":                         {cut{after: "Subject: An or", err: io.ErrUnexpectedEOF}, http.StatusServiceUnavailable},
		"a file that is broken near its beginning": {cut{after: "Subject", err: emaildomain.ErrUnreadable}, http.StatusInternalServerError},
	} {
		tc.over.Shelf = shelf
		if got := original(t, mails(t, tc.over, on, &audits{}), admin(), came.ID.String()); got.Code != tc.status {
			t.Errorf("%s is answered %d with %q, want %d", name, got.Code, got.Body, tc.status)
		}
	}
	long := cut{Shelf: shelf, after: strings.Repeat("x", 100<<10), err: io.ErrUnexpectedEOF}
	h := mails(t, long, on, &audits{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(iam.WithPrincipal(r.Context(), admin())))
	}))
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/email/messages/"+came.ID.String()+"/original", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got, err := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || err == nil {
		t.Errorf("a file that breaks off is answered %d with %d bytes, and nobody can tell", resp.StatusCode, len(got))
	}
}

// A NODE WITHOUT THE BOOK SENDS ELSEWHERE, and one that has it is not built without saying who may
// read an email and whether email is off.
func TestANodeWithoutTheBookSaysSo(t *testing.T) {
	t.Parallel()
	h := surface(t, nil, &audits{})
	if got := erase(t, h, "?confirm=1", `{"address": "tom@customer.example"}`); got.status != http.StatusServiceUnavailable {
		t.Errorf("an erase on it is answered %+v", got)
	}
	if got := original(t, h, admin(), uuid.NewString()); got.Code != http.StatusServiceUnavailable {
		t.Errorf("an original on it is answered %d", got.Code)
	}
	if _, err := emailapi.New(emailapi.Options{Audit: &audits{}, Clock: fleettime.New(nil, nil), Book: booktest.NewShelf(t)}); err == nil {
		t.Error("a surface that can't say who may read an email is built")
	}
}
