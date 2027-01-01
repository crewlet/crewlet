package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// emailSources are the sources over a book, in a company where cto leads maya and nobody else.
func emailSources(b queries.EmailBook) queries.Sources {
	return queries.Sources{EmailBook: b, Chart: leadsChart{lead: "cto", report: "maya"}, FleetTime: fleettime.New(nil, nil)}
}

var (
	tom = booktest.Outsider("tom@customer.example", "Tom")
	eve = booktest.Outsider("eve@stranger.example", "Your bank")
)

// emailReaders is everybody who may ask, and what a lead of maya's is let read.
func emailReaders(t *testing.T) map[string]struct {
	ctx           context.Context
	mayas, others bool
	reason        authz.Reason
} {
	t.Helper()
	agent := func(seat string) context.Context {
		return iam.WithPrincipal(t.Context(), iam.Principal{ID: uuid.New(), Login: "seat:" + seat, Kind: iam.KindSeat, Seat: seat,
			Stage: iam.StageActive, Grants: iam.AllGrants})
	}
	admin := iam.Principal{ID: uuid.New(), Login: "jane.founder", Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}}
	lead := iam.Principal{ID: uuid.New(), Login: "cora.lead", Kind: iam.KindPerson, Seat: "cto", Stage: iam.StageActive}
	return map[string]struct {
		ctx           context.Context
		mayas, others bool
		reason        authz.Reason
	}{
		"an administrator":                     {iam.WithPrincipal(t.Context(), admin), true, true, ""},
		"an administrator's token":             {everyGrant(t), true, true, ""},
		"the agent's lead":                     {iam.WithPrincipal(t.Context(), lead), true, false, authz.ReasonNotSelf},
		"a colleague with every app":           {asSeat(t, "omar", iam.Apps...), false, false, authz.ReasonNotSelf},
		"the agent itself":                     {agent("maya"), false, false, authz.ReasonSeatRefused},
		"an agent that leads it":               {agent("cto"), false, false, authz.ReasonSeatRefused},
		"Ask Crewlet for an administrator":     {through(admin), false, false, authz.ReasonAssistRefused},
		"Ask Crewlet for the agent's own lead": {through(lead), false, false, authz.ReasonAssistRefused},
	}
}

// ONLY THE PEOPLE WHO LEAD AN AGENT AND ADMINISTRATORS READ ITS EMAIL, whether as a list, as one
// email or through the refusal somebody names. No agent does, its own included: what the checks
// refused or held is in there. Nor does Ask Crewlet, whoever it works for. A list of everybody's
// is an administrator's. Whoever leads one agent hears of another's email what they hear of one that
// was erased and of one that never was: it is not there.
//
// Mutation: decide a list without an agent on the caller's own record, or one email before its
// agent is known; tell a lead that they may not read an email, or whose it is.
func TestOnlyLeadsAndAdminsReadAnAgentsEmail(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	mayas := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	bens := shelf.Bring(booktest.Letter{From: tom, To: []string{"ben"}, Subject: "A bill", Text: "It is wrong."})
	erased := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "A mistake", Text: "Forget it."})
	if n, err := shelf.Delete(t.Context(), email.Filter{ID: erased.ID}); err != nil || n != 1 {
		t.Fatalf("premise: %d emails were erased: %v", n, err)
	}
	r := registryOver(t, emailSources(shelf))
	for name, who := range emailReaders(t) {
		for what, tc := range map[string]struct {
			params map[string]any
			may    bool
		}{
			"a list of maya's":   {map[string]any{"agent": "maya"}, who.mayas},
			"a list of ben's":    {map[string]any{"agent": "ben"}, who.others},
			"everybody's":        {nil, who.others},
			"a thread of maya's": {map[string]any{"thread": mayas.Thread.String()}, who.others},
		} {
			got, err := r.Answer(who.ctx, "email_messages", tc.params)
			mayAsk(t, name+", "+what, err, tc.may, who.reason)
			if tc.may && len(got.(queries.EmailsAnswer).Emails) == 0 {
				t.Errorf("%s, %s: nothing is shown", name, what)
			}
		}
		_, none := r.Answer(who.ctx, "email_message", map[string]any{"id": uuid.NewString()})
		for what, one := range map[string]struct {
			id  uuid.UUID
			may bool
		}{
			"one of maya's":            {mayas.ID, who.mayas},
			"one of ben's":             {bens.ID, who.others},
			"one of maya's, erased":    {erased.ID, false},
			"one that never was":       {uuid.New(), false},
			"one of nothing but zeros": {uuid.Nil, false}, // which names none, and isn't the newest one
		} {
			got, err := r.Answer(who.ctx, "email_message", map[string]any{"id": one.id.String()})
			switch {
			case one.may:
				if err != nil || got.(queries.EmailAnswer).Text == "" {
					t.Errorf("%s reads nothing of %s: %v", name, what, err)
				}
			case !who.mayas:
				mayAsk(t, name+", "+what, err, false, who.reason)
			case !errors.Is(err, queries.ErrNotFound) || err.Error() != none.Error():
				t.Errorf("%s hears of %s %v, and of one that is not there %v", name, what, err, none)
			}
		}
	}
}

// WHOEVER GETS AN AGENT'S SEAT DOES NOT GET ITS EMAIL. No agent reads its own this way, so somebody
// who sits there is a person, and what the agent got and sent before is an administrator's to read,
// whomever that person leads.
//
// Mutation: decide by whose record it is, as everything else about a seat is decided.
func TestAPersonInTheSeatOfAnAgentReadsNoneOfItsEmail(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	mayas := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	sources := emailSources(shelf)
	sources.Chart = leadsChart{lead: "maya", report: "ben"}
	r := registryOver(t, sources)
	for name, who := range map[string]iam.Principal{
		"sits in its seat":      {ID: uuid.New(), Login: "max.moved", Kind: iam.KindPerson, Seat: "maya", Stage: iam.StageActive},
		"has its name to login": {ID: uuid.New(), Login: "maya", Kind: iam.KindPerson, Stage: iam.StageActive},
	} {
		ctx := iam.WithPrincipal(t.Context(), who)
		_, err := r.Answer(ctx, "email_messages", map[string]any{"agent": "maya"})
		mayAsk(t, "a person who "+name, err, false, authz.ReasonNotSelf)
		if _, err := r.Answer(ctx, "email_message", map[string]any{"id": mayas.ID.String()}); !errors.Is(err, queries.ErrNotFound) {
			t.Errorf("a person who %s asks for one of its emails and hears %v, want that it is not there", name, err)
		}
	}
}

// mayAsk holds an answer to whether it may be given, and a refusal to its reason.
func mayAsk(t *testing.T, what string, err error, may bool, reason authz.Reason) {
	t.Helper()
	var refusal *queries.Refusal
	switch {
	case may && err != nil:
		t.Errorf("%s is refused: %v", what, err)
	case !may && (!errors.As(err, &refusal) || refusal.Reason != reason):
		t.Errorf("%s: %v, want it refused as %s", what, err, reason)
	}
}

// AN AGENT THAT HAS GONE LEAVES ITS EMAIL TO ADMINISTRATORS. Another one may have its handle by
// now, and whoever leads that one has nothing to do with what was written before.
//
// Mutation: decide one email on the name it carries alone.
func TestTheEmailOfAnAgentThatHasGoneIsNobodysToLead(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	waits := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	if _, err := shelf.Delete(t.Context(), email.Filter{Agent: "maya"}); err != nil {
		t.Fatal(err)
	}
	if m := shelf.Find(waits.ID); m.Agent != "maya" {
		t.Fatalf("the email of an agent that has gone is %+v", m)
	}
	r, all := registryOver(t, emailSources(shelf)), emailReaders(t)
	if _, err := r.Answer(all["the agent's lead"].ctx, "email_message", map[string]any{"id": waits.ID.String()}); !errors.Is(err, queries.ErrNotFound) {
		t.Errorf("the lead of whoever has the handle now hears %v, want that it is not there", err)
	}
	if _, err := r.Answer(all["an administrator"].ctx, "email_message", map[string]any{"id": waits.ID.String()}); err != nil {
		t.Errorf("an administrator is refused it: %v", err)
	}
}

// listEmails asks an administrator's question for a page of emails.
func listEmails(t *testing.T, r *queries.Registry, p queries.Params) queries.EmailsAnswer {
	t.Helper()
	got, err := r.AnswerWith(everyGrant(t), "email_messages", p)
	if err != nil {
		t.Fatalf("list emails: %v", err)
	}
	return got.(queries.EmailsAnswer)
}

func emailIDs(rows []queries.EmailRow) (ids []uuid.UUID) {
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	return ids
}

// WHOEVER WAS REFUSED NAMES A FEW SIGNS, and by them the company finds the email, who wrote it and
// what the checks said, however the signs were typed. A refusal by a rule says itself what is
// wrong, so it ends in none.
//
// Mutation: look for the signs as they were typed, or show them on every row.
func TestARefFindsItsRefusedEmail(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	refused := shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "Your account", Text: "Send the key.", Word: email.WordAttack})
	ruled := shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "A file", Text: "Open it.", Rule: "macros"})
	taken := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	r := registryOver(t, emailSources(shelf))
	ref := email.Ref(refused.ID)
	for _, said := range []string{ref, strings.ToLower(ref), " " + strings.ReplaceAll(ref, "-", " ")} {
		got := listEmails(t, r, queries.FromMap(map[string]any{"ref": said})).Emails
		if !slices.Equal(emailIDs(got), []uuid.UUID{refused.ID}) || got[0].Ref != ref || got[0].Reason != "attack" ||
			got[0].Party.Address != "eve@stranger.example" || got[0].State != email.StateRefused {
			t.Errorf("by %q are found %+v", said, got)
		}
	}
	for _, m := range []email.Message{ruled, taken} {
		if row := queries.NewEmailRow(m); row.Ref != "" {
			t.Errorf("an email that is %s for %q has the signs %s, which nobody was told", m.State, m.Reason, row.Ref)
		}
		if got := listEmails(t, r, queries.FromMap(map[string]any{"ref": email.Ref(m.ID)})).Emails; len(got) != 0 {
			t.Errorf("an email that is %s for %q is found by signs", m.State, m.Reason)
		}
	}
	if _, err := r.Answer(everyGrant(t), "email_messages", map[string]any{"ref": "7K2F"}); !errors.Is(err, queries.ErrBadParams) {
		t.Errorf("half of a ref is answered with %v", err)
	}
}

// AN ADDRESS STANDS IN NO URL. Every proxy on the way writes one down, and so does a browser's
// history. In a body it narrows a list, and neither refusal says it again.
//
// Mutation: take the address wherever it stands.
func TestAnAddressIsTakenFromABodyAlone(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	toms := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya", "ben"}, Subject: "An order", Text: "Where is it?"})
	shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "Hello", Text: "Hello."})
	r := registryOver(t, emailSources(shelf))
	got := listEmails(t, r, queries.FromMap(map[string]any{"address": "Tom@Customer.example", "agent": "maya"})).Emails
	if !slices.Equal(emailIDs(got), []uuid.UUID{toms.ID}) {
		t.Errorf("of maya's emails to and from Tom are found %+v", got)
	}
	for name, p := range map[string]queries.Params{
		"in a URL":                queries.FromQuery(url.Values{"address": {"tom@customer.example"}}),
		"in a URL, beside a path": queries.FromQuery(url.Values{"address": {"tom@customer.example"}}).With("agent", "maya"),
		"that is none":            queries.FromMap(map[string]any{"address": "tom@customer.example, eve"}),
	} {
		_, err := r.AnswerWith(everyGrant(t), "email_messages", p)
		if !errors.Is(err, queries.ErrBadParams) || strings.Contains(err.Error(), "tom") {
			t.Errorf("an address %s is answered with %v, want it refused and not repeated", name, err)
		}
	}
}

// WHOEVER SLIPS IS TOLD, and never answered everybody's emails as if they were one person's: a name
// that a list doesn't know, a list where a text belongs, a time that leaves nothing out. No refusal
// repeats what stood there, where somebody may have put an address.
//
// Mutation: pass over a name or a value, or say what was read in its place.
func TestAListIsAskedForInWordsItKnows(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	came := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	r := registryOver(t, emailSources(shelf))
	const toms = "tom@customer.example"
	for _, params := range []map[string]any{{"addr": toms}, {toms: true}, {"address": []any{toms}}, {"address": map[string]any{"is": toms}},
		{"address": 5.0}, {"agent": []any{"maya"}}, {"agent": true}, {"ref": []any{"7K2F-9XQ1"}}, {"ref": toms}, {"thread": []any{came.Thread.String()}},
		{"thread": toms}, {"older_than": []any{"2026-12-08T00:00:00Z"}}, {"older_than": "0001-01-01T00:00:00Z"}, {"state": 5.0},
		{"state": []any{"refused", 5.0}}, {"before": []any{"x"}}, {"address": toms + ", " + toms}, {"state": toms}, {"older_than": toms},
		{"before": toms}, {"largest": toms}} {
		_, err := r.Answer(everyGrant(t), "email_messages", params)
		if !errors.Is(err, queries.ErrBadParams) || strings.Contains(err.Error(), "customer") {
			t.Errorf("a list by %v is answered with %v, want it refused and nothing repeated", params, err)
		}
	}
	if _, err := r.Answer(everyGrant(t), "email_message", map[string]any{"id": toms}); !errors.Is(err, queries.ErrBadParams) || strings.Contains(err.Error(), "customer") {
		t.Errorf("an email named by an address is answered with %v", err)
	}
	for _, params := range []map[string]any{{"address": nil, "agent": "maya"}, {"state": []any{"accepted", "held"}}, {"state": nil, "limit": 5.0, "largest": true}} {
		if got := listEmails(t, r, queries.FromMap(params)).Emails; !slices.Equal(emailIDs(got), []uuid.UUID{came.ID}) {
			t.Errorf("a list by %v shows %d emails, want the one", params, len(got))
		}
	}
}

// A LIST GOES ON WHERE ITS LAST PAGE ENDED, also among the emails of one moment: one to several
// agents is several. A list of the largest has no next page and says so.
//
// Mutation: page by the time alone.
func TestEveryEmailIsOnOnePageOfAList(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	var want []uuid.UUID
	for i := range 4 {
		shelf.Bring(booktest.Letter{From: tom, To: []string{"maya", "ben", "carl"}, Subject: "An order", Text: strings.Repeat("Where is it? ", i+1)})
		shelf.Pass(time.Minute)
	}
	r := registryOver(t, emailSources(shelf))
	all := listEmails(t, r, queries.FromMap(nil))
	if want = emailIDs(all.Emails); len(want) != 12 || all.More || all.Next != "" {
		t.Fatalf("%d emails are listed, more %v, next %q", len(want), all.More, all.Next)
	}
	var got []uuid.UUID
	params := map[string]any{"limit": 5}
	for pages := 1; ; pages++ {
		page := listEmails(t, r, queries.FromMap(params))
		got = append(got, emailIDs(page.Emails)...)
		if page.More != (page.Next != "") || pages > 3 {
			t.Fatalf("page %d says more %v and next %q", pages, page.More, page.Next)
		}
		if !page.More {
			break
		}
		params["before"] = page.Next
	}
	if !slices.Equal(got, want) {
		t.Errorf("page by page there are %d emails, want the same %d", len(got), len(want))
	}
	large := listEmails(t, r, queries.FromMap(map[string]any{"largest": "true", "limit": 5}))
	if !large.More || large.Next != "" || large.Emails[0].Size < large.Emails[4].Size || large.Emails[0].Size == 0 {
		t.Errorf("the largest are %+v", large)
	}
	older := listEmails(t, r, queries.FromMap(map[string]any{"older_than": all.Emails[2].At.Format(time.RFC3339)})).Emails
	if !slices.Equal(emailIDs(older), want[3:]) {
		t.Errorf("older than the last three are %d emails, want %d", len(older), len(want)-3)
	}
	// A DATE HOLDS ON EVERY PAGE: a place behind it goes on there, and one before it goes no way back.
	than := all.Emails[2].At.Format(time.RFC3339)
	place := listEmails(t, r, queries.FromMap(map[string]any{"older_than": than, "limit": 4})).Next
	if got := listEmails(t, r, queries.FromMap(map[string]any{"older_than": than, "before": place})).Emails; !slices.Equal(emailIDs(got), want[7:]) {
		t.Errorf("the second page of what is older has %d emails, want %d", len(got), len(want)-7)
	}
	place = listEmails(t, r, queries.FromMap(map[string]any{"limit": 1})).Next
	if got := listEmails(t, r, queries.FromMap(map[string]any{"older_than": than, "before": place})).Emails; !slices.Equal(emailIDs(got), want[3:]) {
		t.Errorf("from a place among the younger ones there are %d emails, want %d", len(got), len(want)-3)
	}
	for name, p := range map[string]map[string]any{
		"a cursor nobody gave":  {"before": "yesterday"},
		"the next largest":      {"before": listEmails(t, r, queries.FromMap(map[string]any{"limit": 1})).Next, "largest": "true"},
		"a state that is none":  {"state": "refused,lost"},
		"a thread that is none": {"thread": "the first"},
		"a date that is none":   {"older_than": "1 June"},
		"a flag that is none":   {"largest": "very"},
	} {
		if _, err := r.Answer(everyGrant(t), "email_messages", p); !errors.Is(err, queries.ErrBadParams) {
			t.Errorf("%s is answered with %v, want it refused", name, err)
		}
	}
}

// THE LIST SAYS WHOM CREWLET TOOK A WRITER FOR AND WHY, and what became of the email in a sentence.
// Of a refused one nothing is kept but that, so there is no text to show and nothing to download;
// of every other one there are the words its agent read, or wrote, who asked for them, and the turn
// in which it wrote them. WHAT WAS TAKEN OUT OF THEM IS SAID TOO: it can be all that the check
// stopped an email for.
//
// Mutation: show the text of a refused email's subject as its text, or say that it has an original;
// or say nothing of the signs that nobody sees, or not what they say.
func TestAnEmailIsShownWithWhoWroteItAndWhy(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	came := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	sent := shelf.Checked(shelf.Reply(came, "It left on Monday."), email.WordSend)
	stopped := shelf.Checked(shelf.Reply(came, "It left on Mon\u200bday.\U000e0045\U000e0076\U000e0065"), email.WordStop) // Eve, in letters that nobody sees
	refused := shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "Your account", Text: "Send the key.", Word: email.WordSpam})
	ruled := shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "A file", Text: "Open it.", Rule: "macros"})
	r := registryOver(t, emailSources(shelf))
	for _, tc := range []struct {
		m                       email.Message
		text, order, turn, said string
		original                bool
		unseen                  int
		unseenText              string
	}{
		{shelf.Find(came.ID), "Where is it?", "", "", "", true, 0, ""},
		{sent, "It left on Monday.", "Jane asked for it.", booktest.ReplyTurn, "", true, 0, ""},
		{stopped, "It left on Monday.", "Jane asked for it.", booktest.ReplyTurn, "The check doesn't let it leave.", true, 4, "Eve"},
		{refused, "", "", "", "The checks took it for spam.", false, 0, ""},
		{ruled, "", "", "", "It carries an Office file with macros.", false, 0, ""},
	} {
		got := askRaw(t, r, "email_message", map[string]any{"id": tc.m.ID.String()}).(queries.EmailAnswer)
		if got.Text != tc.text || got.Order != tc.order || got.Turn != tc.turn || got.Original != tc.original || got.Email.Said != tc.said ||
			got.Unseen != tc.unseen || got.UnseenText != tc.unseenText || got.Email.State != tc.m.State || got.Email.Subject != tc.m.Subject {
			t.Errorf("an email that is %s is shown as %+v", tc.m.State, got)
		}
		party := got.Email.Party
		if want := tc.m.Party; party.Who != email.WhoOutsider || party.Address != want.Address.String() || party.Name != want.Name ||
			party.Proof != "SPF and DKIM" {
			t.Errorf("the other side of an email that is %s is %+v", tc.m.State, party)
		}
	}
	var wire map[string]any
	if err := json.Unmarshal(mustJSON(t, listEmails(t, r, queries.FromMap(nil))), &wire); err != nil {
		t.Fatal(err)
	}
	if text := string(mustJSON(t, wire)); strings.Contains(text, "Where is it") || strings.Contains(text, "Send the key") {
		t.Errorf("a list holds what emails say: %s", text)
	}
}

// WHOEVER READS AN EMAIL OF THE AGENT'S SEES HOW IT LEFT, by itself and in a list, and that it went in the clear
// is said too. Of one that no mail server has taken yet nothing is, and of one that came in nothing ever.
//
// Mutation: leave out that there was none; or answer for one that still waits.
func TestAnEmailThatLeftSaysWhetherItWasEncrypted(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	r := registryOver(t, emailSources(shelf))
	type row struct{ Encryption any }
	read := func(question string, params map[string]any, answer any) {
		t.Helper()
		if err := json.Unmarshal(mustJSON(t, askRaw(t, r, question, params)), answer); err != nil {
			t.Fatal(err)
		}
	}
	says := func(m email.Message, want any) { // nil for nothing
		t.Helper()
		var one struct{ Email row }
		var list struct{ Emails []row }
		read("email_message", map[string]any{"id": m.ID.String()}, &one)
		read("email_messages", map[string]any{"thread": m.Thread.String(), "state": string(m.State)}, &list)
		if got := append([]row{one.Email}, list.Emails...); !slices.Equal(got, []row{{want}, {want}}) {
			t.Errorf("an email that is %s is said to have left with %v, by itself and in a list, want %v", m.State, got, want)
		}
	}
	for _, how := range email.Encryptions {
		came := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
		sent := shelf.Checked(shelf.Reply(came, "It left on Monday."), email.WordSend)
		sent = shelf.Tried(sent, email.Outcome{Reason: "451 4.7.1 come again later", Encryption: how})
		says(sent, nil)
		shelf.Pass(time.Hour)
		says(shelf.Tried(sent, email.Outcome{State: email.StateDelivered, Encryption: how}), string(how))
		says(shelf.Find(came.ID), nil)
	}
}

// EVERY REASON AN EMAIL CAN HAVE IS SAID IN A SENTENCE, since a person reads it: each rule of the
// door that says no for good, each word of the checks, and what the book and the mail servers did.
// What another mail server said is marked as its own words, and nothing else is. A reason of a newer
// version stays what it is.
//
// Mutation: drop a rule's sentence, show another server's line as Crewlet's, or Crewlet's words as a
// server's.
func TestEveryReasonIsSaidInASentence(t *testing.T) {
	t.Parallel()
	outcomes := door.Outcomes()
	noes := outcomes[slices.Index(outcomes, door.Broken):]
	if len(noes) < 15 {
		t.Fatalf("the door says no for %v, so its list has moved", noes)
	}
	in := append([]string{"spam", "attack"}, book.Reasons(false)...)
	for _, no := range noes {
		if no != door.Stopped { // whose reason is the word
			in = append(in, string(no))
		}
	}
	out := book.Reasons(true)
	for _, w := range email.Rewrites {
		out = append(out, string(w))
	}
	said := func(m email.Message) string { return queries.NewEmailRow(m).Said }
	for _, reason := range in {
		if s := said(email.Message{State: email.StateRefused, Kind: email.KindMail, Reason: reason}); !strings.HasSuffix(s, ".") ||
			strings.Contains(s, "a system") && !strings.Contains(s, "or a site") { // which have the same ones
			t.Errorf("an email that came in and has the reason %q is told as %q", reason, s)
		}
	}
	for _, reason := range out {
		if s := said(email.Message{Out: true, State: email.StateUndelivered, Reason: reason}); !strings.HasSuffix(s, ".") || strings.Contains(s, "server said") {
			t.Errorf("an email of ours with the reason %q is told as %q", reason, s)
		}
	}
	// NOBODY READS THAT AN EMAIL CAME BACK BESIDE THAT IT MAY HAVE ARRIVED: that was one copy of it.
	for _, reason := range []string{book.ReasonFull, book.ReasonSpam, book.ReasonUnsaid} {
		back, one := said(email.Message{Out: true, State: email.StateUndelivered, Reason: reason}), said(email.Message{Out: true, State: email.StateUnsure, Reason: reason})
		if rest, is := strings.CutPrefix(back, "It came back: "); !is || one != "One copy of it came back: "+rest {
			t.Errorf("%s: of one that came back it says %q, and where another copy may have arrived %q", reason, back, one)
		}
	}
	for _, line := range []string{"550 no such user", "451 4.7.1 come again later", "421", "550-no such user"} {
		if s := said(email.Message{Out: true, State: email.StateWaiting, Reason: line}); s != "The other mail server said: "+line {
			t.Errorf("their line %q is told as %q", line, s)
		}
	}
	// WHERE NO SERVER SPOKE THE WORDS ARE CREWLET'S, and nobody else's. A word of a server's that is
	// one of Crewlet's reasons can't be taken for it, since a code stands before it.
	for _, own := range []string{"there was no connection", "the domain has no mail server", "of_a_newer_build", "5500 bytes too many", "250ms were too long", "900 tries"} {
		for _, state := range []email.State{email.StateWaiting, email.StateUndelivered, email.StateUnsure, email.StateStopped} {
			if row := queries.NewEmailRow(email.Message{Out: true, State: state, Reason: own}); row.Said != "" || row.Reason != own {
				t.Errorf("Crewlet's words about an email that is %s are told as %+v", state, row)
			}
		}
	}
	if s := said(email.Message{State: email.StateRefused, Reason: "shut_out"}); !strings.Contains(s, "others at the same domain") {
		t.Errorf("whoever is shut out for what others at his domain wrote is told as %q", s)
	}
	for _, kind := range []email.Kind{email.KindAutomatic, email.KindReturned} {
		if s := said(email.Message{State: email.StateClosed, Kind: kind}); s == "" {
			t.Errorf("nothing is said of one that is %s", kind)
		}
	}
	if row := queries.NewEmailRow(email.Message{State: email.StateRefused, Reason: "of_a_newer_build"}); row.Said != "" || row.Reason != "of_a_newer_build" {
		t.Errorf("a reason nobody here knows is told as %+v", row)
	}
}

// A ROW SAYS EVERY NUMBER AND NAME AS IT IS. Each stands beside another that it could be taken for.
//
// Mutation: leave a field out, or put one in the place of its neighbour.
func TestARowOfAListIsTheEmailItself(t *testing.T) {
	t.Parallel()
	at := func(hours int) time.Time { return time.Date(2026, 12, 7, hours, 0, 0, 0, time.UTC) }
	m := email.Message{ID: uuid.UUID{1}, Thread: uuid.UUID{2}, Answers: uuid.UUID{3}, Agent: "maya", Out: true, Kind: email.KindColleague,
		State: email.StateRewrite, Reason: "rewrite_secret", Subject: "The bill", At: at(1), Due: at(2), AnswerBy: at(3), Late: true, Tries: 4,
		Rewrites: 5, Encryption: email.EncryptionToRelay, Size: 6, Party: email.Party{Who: email.WhoPerson, Address: tom.Address, Name: "Tom", Seat: "sales", Proof: "SPF"}}
	want := queries.EmailRow{ID: uuid.UUID{1}, Thread: uuid.UUID{2}, Answers: uuid.UUID{3}, Agent: "maya", Out: true, Kind: email.KindColleague,
		State: email.StateRewrite, Reason: "rewrite_secret", Said: "The check wants something taken out that opens a door, such as a password or a key.",
		Subject: "The bill", At: at(1), Due: at(2), AnswerBy: at(3), Late: true, Tries: 4, Rewrites: 5, Encryption: "to_relay", Size: 6,
		Party: queries.EmailParty{Who: email.WhoPerson, Address: "tom@customer.example", Name: "Tom", Seat: "sales", Proof: "SPF"}}
	if got := queries.NewEmailRow(m); got != want {
		t.Errorf("an email is shown as\n%+v\nwant\n%+v", got, want)
	}
}

// A SUBJECT OF THE OTHER SIDE'S HAS PLAIN BRACKETS FOR PEOPLE TOO, in the row of their email and of what the agent
// answered. What the agent wrote itself is shown as it leaves.
//
// Mutation: show a row's subject as it is kept.
func TestTheirSubjectIsShownWithPlainBrackets(t *testing.T) {
	t.Parallel()
	const subject = "\u3010\u91cd\u8981\u3011 \u301ayes\u301b (a) \u300cb\u300d"
	const plain = "[\u91cd\u8981] [yes] (a) \u300cb\u300d"
	for kind, want := range map[email.Kind]string{email.KindMail: plain, email.KindAnswer: plain, email.KindSentence: plain,
		email.KindFirst: subject, email.KindColleague: subject} {
		if got := queries.NewEmailRow(email.Message{Kind: kind, Out: kind != email.KindMail, Subject: subject}).Subject; got != want {
			t.Errorf("the subject of one that is %s is shown as %q, want %q", kind, got, want)
		}
	}
}

// AN ADMINISTRATOR SEES WHY AN EMAIL FROM A COLLEAGUE'S ADDRESS COUNTS AS AN OUTSIDER'S, in a sentence
// for each reason, and in half of it for one of a newer build's. What the agent wrote there needs no reason.
//
// Mutation: leave the reason out, or say it of an email that the agent wrote.
func TestWhyAColleagueCountsAsAnOutsiderIsSaid(t *testing.T) {
	t.Parallel()
	const begins = "This is the address of one of your people. The email counts as an outsider's, for nothing shows that they sent it to the agent then"
	seen := map[string]bool{}
	for _, doubt := range append(slices.Clone(email.Doubts), "of_a_newer_build", "") {
		m := email.Message{Kind: email.KindMail, State: email.StateHanded, Party: email.Party{Who: email.WhoOutsider, Address: tom.Address, Doubt: doubt}}
		want := ""
		if doubt != "" {
			want = begins + doubt.Because() + "."
		}
		got := queries.NewEmailRow(m).Party.Doubt
		if got != want || seen[got] || strings.Contains(got, "newer_build") {
			t.Errorf("the reason %q is told as %q", doubt, got)
		}
		seen[got] = true
		m.Out, m.Kind = true, email.KindAnswer
		if got := queries.NewEmailRow(m).Party.Doubt; got != "" {
			t.Errorf("of an email to them it is told %q", got)
		}
	}
}

// OF A STRAY THE ROW SAYS WHAT NOTHING SHOWS, and no time by which its writer has to hear something, since
// they were promised nothing. One from a colleague's address says both.
//
// Mutation: show its day as a promise, or leave out what makes it a stray.
func TestAStrayPromisesNobodyAnAnswer(t *testing.T) {
	t.Parallel()
	const says = "Nothing shows that they sent it to the company: it may be a copy that somebody else sent on."
	day := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for _, doubt := range []email.Doubt{"", email.DoubtReturn} {
		m := email.Message{Kind: email.KindMail, State: email.StateHanded, Due: day, AnswerBy: day, Late: true,
			Party: email.Party{Who: email.WhoOutsider, Address: tom.Address, Doubt: doubt}}
		sent := queries.NewEmailRow(m)
		m.Stray = true
		got, want := queries.NewEmailRow(m), sent
		want.AnswerBy, want.Late, want.Party.Doubt = time.Time{}, false, strings.TrimSpace(sent.Party.Doubt+" "+says)
		if got != want || !sent.AnswerBy.Equal(day) || !sent.Late {
			t.Errorf("a stray is shown as\n%+v\nand what was sent here as\n%+v", got, sent)
		}
	}
}

// failingFile is a book whose files can't be read.
type failingFile struct {
	*booktest.Shelf
	err error
}

func (b failingFile) Body(context.Context, uuid.UUID) (email.Body, error) { return email.Body{}, b.err }

// AN EMAIL WHOSE FILE CAN'T BE READ IS NO EMPTY ONE: whoever reads "" would take it for what
// somebody wrote. One that was erased just now is gone, a store that doesn't answer is asked
// again, and a broken file is said to be broken.
//
// Mutation: answer the row alone where its file fails.
func TestAnEmailWhoseFileCantBeReadIsNoEmptyOne(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	came := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"erased just now":         {email.ErrLost, queries.ErrNotFound},
		"in a store that is away": {errors.New("no answer"), queries.ErrUnavailable},
		"broken":                  {emaildomain.ErrUnreadable, emaildomain.ErrUnreadable},
	} {
		r := registryOver(t, emailSources(failingFile{shelf, tc.err}))
		got, err := r.Answer(everyGrant(t), "email_message", map[string]any{"id": came.ID.String()})
		if !errors.Is(err, tc.want) || got != nil {
			t.Errorf("an email whose file is %s is answered with %+v, %v", name, got, err)
		}
	}
}
