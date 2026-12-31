package emailapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
)

// How the company's email stands.
func on(context.Context) (bool, error)     { return false, nil }
func halted(context.Context) (bool, error) { return true, nil }
func unsaid(context.Context) (bool, error) { return false, errAway }

// chart is a company in which cto leads maya and nobody else.
type chart struct{ authz.NoChart }

func (chart) Leads(_ context.Context, actor, subject string) (bool, error) {
	return actor == "cto" && subject == "maya", nil
}
func (chart) LeadsAnyone(_ context.Context, actor string) (bool, error) { return actor == "cto", nil }

// mails serves the routes over a book, in a company whose email stands so.
func mails(t *testing.T, book emailapi.Book, stands func(context.Context) (bool, error), audit *audits) http.Handler {
	t.Helper()
	return within(t, book, stands, audit, time.Minute)
}

// within is [mails] with so much time for one erase.
func within(t *testing.T, book emailapi.Book, stands func(context.Context) (bool, error), audit *audits, erase time.Duration) http.Handler {
	t.Helper()
	clock := fleettime.New(nil, nil)
	sources := queries.Sources{EmailBook: book, Chart: chart{}, FleetTime: clock}
	svc, err := emailapi.New(emailapi.Options{Audit: audit, Clock: clock, Book: book, Off: stands,
		Readable: sources.ReadableEmail, Failed: failed})
	if err != nil {
		t.Fatal(err)
	}
	svc.EraseFor(erase)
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
	if got.status != http.StatusOK || got.body["erased"] != 4.0 || got.body["more"] != false || len(stays) != len(emailapi.Stays) ||
		!strings.Contains(fmt.Sprint(stays...), "so that no agent writes there first any more") {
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

// ONE CONVERSATION IS ERASED WITH EVERY EMAIL OF IT, the answer that waits to go out included, and
// one email by its id: what a rule or the checks refused belongs to no conversation. What else the
// same address wrote stays.
//
// Somebody may still wait for an answer in it, and then gets neither that nor a word that there is
// none. So the look says of how many that is, whether or not an answer is on its way already: one
// that another server put off has not arrived, although the book promises nothing any more, and
// neither has the sentence that there is none. The writer of a stray waits for nothing.
//
// Mutation: erase the emails of the conversation's address, or that one email of it alone; or count
// as waiting whatever is not at rest, or those alone who were promised an answer, or a stray.
func TestAnErasedConversationLeavesTheOthers(t *testing.T) {
	t.Parallel()
	shelf, audit := booktest.NewShelf(t), &audits{}
	first := shelf.Bring(letter(tom, "maya"))
	shelf.Checked(shelf.Reply(first, "It left on Monday."), email.WordSend) // and nobody has tried it yet
	// answered is an email of somebody else's, for whose answer the check had that word.
	answered := func(writer string, word email.Word) (in, answer email.Message) {
		in = shelf.Bring(letter(booktest.Outsider(writer+"@"+writer+".example", writer), "ben"))
		return in, shelf.Checked(shelf.Reply(in, "It left on Monday."), word)
	}
	arrived, answer := answered("anna", email.WordSend)
	shelf.Tried(answer, email.Outcome{State: email.StateDelivered})
	putOff, answer := answered("bert", email.WordSend)
	shelf.Tried(answer, email.Outcome{Reason: "451 4.7.1 try later"})
	stopped, _ := answered("cleo", email.WordStop)
	copied := letter(booktest.Outsider("dora@dora.example", "dora"), "ben")
	copied.Stray = true
	stray := shelf.Bring(copied)
	shelf.Pass(time.Hour)
	other := letter(tom, "maya")
	other.Subject = "Another order"
	second := shelf.Bring(other)
	other.Word = email.WordSpam
	other.Subject = "Cheap orders"
	refused := shelf.Bring(other)
	if first.Thread == second.Thread || refused.Thread != uuid.Nil {
		t.Fatalf("the premise: two conversations and a refused email in none, got %s, %s and %s", first.Thread, second.Thread, refused.Thread)
	}
	h := mails(t, shelf, on, audit)
	thread := func(m email.Message) string { return `{"thread": "` + m.Thread.String() + `"}` }
	for i, tc := range []struct {
		body, verb   string
		of           email.Message // with whatever answers it
		takes, waits int
	}{
		{thread(first), emailapi.AuditEraseThread, first, 2, 1},
		{thread(arrived), emailapi.AuditEraseThread, arrived, 2, 0},
		{thread(putOff), emailapi.AuditEraseThread, putOff, 2, 1},
		{thread(stopped), emailapi.AuditEraseThread, stopped, 3, 1},
		{thread(stray), emailapi.AuditEraseThread, stray, 1, 0},
		{`{"id": "` + refused.ID.String() + `"}`, emailapi.AuditEraseOne, refused, 1, 0},
	} {
		want := slices.DeleteFunc(left(t, shelf), func(id uuid.UUID) bool {
			return id == tc.of.ID || shelf.Find(id).Answers == tc.of.ID
		})
		if look := erase(t, h, "?dry_run=true", tc.body); look.status != http.StatusOK || look.body["emails"] != float64(tc.takes) ||
			look.body["unanswered"] != float64(tc.waits) {
			t.Errorf("look %d answers %+v, want %d emails, and %d for which somebody waits", i+1, look, tc.takes, tc.waits)
		}
		if got := erase(t, h, "?confirm="+strconv.Itoa(tc.takes), tc.body); got.status != http.StatusOK || got.body["erased"] != float64(tc.takes) {
			t.Errorf("erase %d is answered %+v", i+1, got)
		}
		if ids := left(t, shelf); !slices.Equal(ids, want) {
			t.Errorf("after erase %d %v are left, want %v", i+1, ids, want)
		}
		if acts := audit.last(t, i+1); acts.Tool != tc.verb || acts.Count != tc.takes {
			t.Errorf("erase %d is audited as %+v", i+1, acts)
		}
	}
	if ids := left(t, shelf); !slices.Equal(ids, []uuid.UUID{second.ID}) {
		t.Errorf("%v are left at last, want Tom's other conversation alone", ids)
	}
}

// stands is every email there is, and how far each of them got.
func stands(t *testing.T, shelf *booktest.Shelf) map[uuid.UUID]email.State {
	t.Helper()
	shown, _, err := shelf.List(t.Context(), email.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	all := map[uuid.UUID]email.State{}
	for _, m := range shown {
		all[m.ID] = m.State
	}
	return all
}

// AN ERASE TAKES WHAT IT NAMES AND NOTHING ELSE. By a date, only what rests: how old an email is says
// nothing of who waits, and after a stop of a week its writer still does, and the answer that was on
// its way goes on. Of what waits to go out, every step before the last. And while email is on, a
// writer who was promised an answer hears nothing if everything goes, so that and what waits go only
// while it is off. Where nobody can tell, it isn't.
//
// Mutation: take any state by a date, or leave one of the three out of what waits; take an error for
// a yes; or ask for nothing where everything goes.
func TestAllEmailGoesOnlyWhileEmailIsOff(t *testing.T) {
	t.Parallel()
	promised := []email.State{email.StateAccepted, email.StateHanded}
	going := []email.State{email.StateChecking, email.StateRewrite, email.StateWaiting}
	young := monday.Add(24 * time.Hour)
	for what, tc := range map[string]struct {
		body, verb string
		onlyOff    bool
		takes      func(m email.State, young bool) bool
	}{
		"what is old": {`{"older_than": "` + young.Format(time.RFC3339) + `"}`, emailapi.AuditEraseOlder, false,
			func(s email.State, young bool) bool { return !young && !slices.Contains(append(promised, going...), s) }},
		"what waits": {`{"waiting": true}`, emailapi.AuditEraseWaiting, true,
			func(s email.State, _ bool) bool { return slices.Contains(going, s) }},
		"everything": {`{"all": true}`, emailapi.AuditEraseAll, true, func(email.State, bool) bool { return true }},
	} {
		for name, company := range map[string]struct {
			email  func(context.Context) (bool, error)
			status int
		}{"on": {on, http.StatusConflict}, "off": {halted, http.StatusOK}, "in a state nobody can say": {unsaid, http.StatusServiceUnavailable}} {
			shelf, audit := booktest.NewShelf(t), &audits{}
			reply := func(writer string) email.Message { // each to another one, whom nobody holds to a limit yet
				return shelf.Reply(shelf.Bring(letter(booktest.Outsider(writer+"@"+writer+".example", writer), "maya")), "It left on Monday.")
			}
			spam := letter(eve, "maya")
			spam.Word = email.WordSpam
			shelf.Bring(letter(tom, "maya"))
			shelf.Bring(spam)
			reply("anna")
			shelf.Checked(reply("bert"), email.WordRewriteSecret)
			shelf.Checked(reply("cleo"), email.WordStop)
			shelf.Checked(reply("dora"), email.WordSend)
			shelf.Tried(shelf.Checked(reply("emil"), email.WordSend), email.Outcome{State: email.StateDelivered})
			shelf.Pass(24 * time.Hour)
			last := shelf.Bring(spam)
			left, there := stands(t, shelf), map[email.State]bool{}
			for _, s := range left {
				there[s] = true
			}
			if len(there) != 10 {
				t.Fatalf("the premise: there are emails in %d states: %v", len(there), there)
			}
			takes, status := 0, http.StatusOK
			if tc.onlyOff {
				status = company.status
			}
			for id, s := range left {
				if tc.takes(s, id == last.ID) {
					if takes++; status == http.StatusOK {
						delete(left, id)
					}
				}
			}
			h := mails(t, shelf, company.email, audit)
			if look := erase(t, h, "?dry_run=true", tc.body); look.status != status || status == http.StatusOK && look.body["emails"] != float64(takes) {
				t.Errorf("with email %s, a look at %s is answered %+v, want %d emails", name, what, look, takes)
			}
			got := erase(t, h, "?confirm="+strconv.Itoa(takes), tc.body)
			if after := stands(t, shelf); got.status != status || !maps.Equal(after, left) {
				t.Errorf("with email %s, an erase of %s is answered %d and leaves %v, want %d and %v", name, what, got.status, after, status, left)
			}
			if acts := audit.last(t, 1); acts.Tool != tc.verb || status == http.StatusOK && acts.Count != takes {
				t.Errorf("with email %s, an erase of %s is audited as %+v", name, what, acts)
			}
		}
	}
}

// meanwhile is a book in which something happens between the count and the deletion, which is asked
// twice where the answer to the first was lost, and whose lists miss what a list has to ask for.
type meanwhile struct {
	*booktest.Shelf
	happens func()
	twice   bool
	asked   *int
}

func (b meanwhile) List(ctx context.Context, f email.Filter) ([]email.Message, bool, error) {
	if !f.UpToDate {
		return nil, false, nil
	}
	return b.Shelf.List(ctx, f)
}

func (b meanwhile) Delete(ctx context.Context, f email.Filter) (int, error) {
	*b.asked++
	b.happens()
	n, err := b.Shelf.Delete(ctx, f)
	if b.twice {
		return b.Shelf.Delete(ctx, f)
	}
	return n, err
}

// AN ERASE COUNTS EVERY EMAIL THERE IS BY NOW, AND TAKES THOSE. On a server whose rows are behind
// somebody who asks to be forgotten would hear that there is no email of his. What comes after the
// count stays: nobody agreed to it, and its writer may have been promised an answer. And emails that
// are gone were erased, though the book counts none of them once it is asked again: the audit says
// how many that is.
//
// Mutation: count the rows as they stand, delete without a bound, or audit what the book counted.
func TestAnEraseTakesWhatItCounted(t *testing.T) {
	t.Parallel()
	for _, twice := range []bool{false, true} {
		for _, body := range []string{`{"address": "tom@customer.example"}`, `{"all": true}`} {
			shelf, audit := booktest.NewShelf(t), &audits{}
			shelf.Bring(letter(tom, "maya"))
			shelf.Pass(time.Second)
			shelf.Bring(letter(tom, "maya", "ben"))
			var since []uuid.UUID
			over := meanwhile{Shelf: shelf, twice: twice, asked: new(int), happens: func() {
				shelf.Pass(time.Second)
				since = append(since, shelf.Bring(letter(tom, "maya")).ID)
			}}
			h := mails(t, over, halted, audit)
			if look := erase(t, h, "?dry_run=true", body); look.body["emails"] != 3.0 {
				t.Errorf("a look at %s answers %+v", body, look)
			}
			got := erase(t, h, "?confirm=3", body)
			if want := map[bool]float64{false: 3, true: 0}[twice]; got.status != http.StatusOK || got.body["erased"] != want || got.body["more"] != false {
				t.Errorf("an erase of %s, asked twice %v, is answered %+v", body, twice, got)
			}
			if ids := left(t, shelf); !slices.Equal(ids, since) {
				t.Errorf("after an erase of %s %d emails are left, want the one that came since", body, len(ids))
			}
			if acts := audit.last(t, 1); acts.Count != 3 || acts.Outcome != types.AuditApplied {
				t.Errorf("an erase of %s, asked twice %v, is audited as %+v", body, twice, acts)
			}
			// Of nothing there is nothing to delete, and nothing to have counted.
			if got := erase(t, h, "?confirm=0", `{"address": "nobody@customer.example"}`); got.status != http.StatusOK || got.body["erased"] != 0.0 || *over.asked != 1 {
				t.Errorf("an erase of nothing is answered %+v, and the book was asked %d times to delete", got, *over.asked)
			}
			if acts := audit.last(t, 2); acts.Count != 0 {
				t.Errorf("an erase of nothing is audited as %+v", acts)
			}
		}
	}
}

// AN ERASE NAMES ONE THING. One that names nothing would take everything, and two together what
// nobody meant. A name nobody knows is refused: passed over, a wrong word for the address would
// leave the date beside it, and every email that is older would go. And an id of nothing but zeros is
// one that a script forgot to fill in, which a book would take for no id at all.
//
// Mutation: take the first thing of a body and leave the rest, or an id of zeros.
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
		`{"older_than": "0001-01-01T00:00:00Z"}`, `{"older_than": "0001-01-01T00:00:00+01:00"}`,
		`{"thread": "` + uuid.Nil.String() + `"}`, `{"id": "` + uuid.Nil.String() + `"}`, `{"thread": ""}`, `{"id": "tom@customer.example"}`,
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
// is refused. A look is no act, and leaves no record that says somebody tried to erase.
//
// Mutation: mount the route on the right to read, or record a look that is refused.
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
		shelf, audit := booktest.NewShelf(t), &audits{}
		shelf.Bring(letter(tom, "maya"))
		h := mails(t, shelf, on, audit)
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
		audit.last(t, 1) // who only looks has done nothing, also where he isn't let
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
		h := within(t, tc.over, halted, &audits{}, time.Millisecond)
		if look := erase(t, h, "?dry_run=true", `{"all": true}`); look.body["emails"] != float64(tc.emails) || look.body["more"] != tc.more {
			t.Errorf("a look before a round %s answers %+v, want %d", name, look, tc.emails)
		}
		asked := erase(t, h, "", `{"all": true}`)
		if said, _ := asked.body["detail"].(string); strings.Contains(said, "ore than "+strconv.Itoa(tc.emails)+" emails would go") != tc.more {
			t.Errorf("a round %s that repeats no number is answered %q", name, said)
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
	for _, id := range []uuid.UUID{uuid.New(), uuid.Nil} { // by the second a list would leave no email out
		if got := original(t, h, admin(), id.String()); got.Code != http.StatusNotFound {
			t.Errorf("the original of %s, which is no email, is answered %d", id, got.Code)
		}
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

// A SURFACE IS BUILT WHOLE OR NOT AT ALL: one that can't say who may read an email, or whether email
// is off, would find out at the first request.
//
// Mutation: ask for the book alone.
func TestASurfaceThatLacksAnAnswerIsNotBuilt(t *testing.T) {
	t.Parallel()
	whole := emailapi.Options{Audit: &audits{}, Clock: fleettime.New(nil, nil), Book: booktest.NewShelf(t), Off: on,
		Readable: queries.Sources{}.ReadableEmail, Failed: failed}
	if _, err := emailapi.New(whole); err != nil {
		t.Fatal(err)
	}
	for name, without := range map[string]func(o *emailapi.Options){
		"the book": func(o *emailapi.Options) { o.Book = nil }, "whether email is off": func(o *emailapi.Options) { o.Off = nil },
		"who may read": func(o *emailapi.Options) { o.Readable = nil }, "how a refusal is answered": func(o *emailapi.Options) { o.Failed = nil },
	} {
		o := whole
		without(&o)
		if _, err := emailapi.New(o); err == nil {
			t.Errorf("a surface without %s is built", name)
		}
	}
}
