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
// is an administrator's.
//
// Mutation: decide a list without an agent on the caller's own record, or one email before its
// agent is known.
func TestOnlyLeadsAndAdminsReadAnAgentsEmail(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	mayas := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	bens := shelf.Bring(booktest.Letter{From: tom, To: []string{"ben"}, Subject: "A bill", Text: "It is wrong."})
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
		for _, one := range []struct {
			m   email.Message
			may bool
		}{{mayas, who.mayas}, {bens, who.others}} {
			got, err := r.Answer(who.ctx, "email_message", map[string]any{"id": one.m.ID.String()})
			mayAsk(t, name+", one of "+one.m.Agent+"'s", err, one.may, who.reason)
			if one.may && got.(queries.EmailAnswer).Text == "" {
				t.Errorf("%s reads nothing of one of %s's", name, one.m.Agent)
			}
		}
		// One that isn't there is told only to whoever could read it.
		_, err := r.Answer(who.ctx, "email_message", map[string]any{"id": uuid.NewString()})
		if who.mayas != errors.Is(err, queries.ErrNotFound) {
			t.Errorf("%s asks for an email that isn't there and hears %v", name, err)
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
	_, err := r.Answer(all["the agent's lead"].ctx, "email_message", map[string]any{"id": waits.ID.String()})
	mayAsk(t, "the lead of whoever has the handle now", err, false, authz.ReasonNotSelf)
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
// of every other one there are the words its agent read, or wrote, and who asked for them.
//
// Mutation: show the text of a refused email's subject as its text, or say that it has an original.
func TestAnEmailIsShownWithWhoWroteItAndWhy(t *testing.T) {
	t.Parallel()
	shelf := booktest.NewShelf(t)
	came := shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	sent := shelf.Checked(shelf.Reply(came, "It left on Monday."), email.WordSend)
	refused := shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "Your account", Text: "Send the key.", Word: email.WordSpam})
	ruled := shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "A file", Text: "Open it.", Rule: "macros"})
	r := registryOver(t, emailSources(shelf))
	for _, tc := range []struct {
		m                 email.Message
		text, order, said string
		original          bool
	}{
		{shelf.Find(came.ID), "Where is it?", "", "", true},
		{sent, "It left on Monday.", "Jane asked for it.", "", true},
		{refused, "", "", "The checks took it for spam.", false},
		{ruled, "", "", "It carries an Office file with macros.", false},
	} {
		got := askRaw(t, r, "email_message", map[string]any{"id": tc.m.ID.String()}).(queries.EmailAnswer)
		if got.Text != tc.text || got.Order != tc.order || got.Original != tc.original || got.Email.Said != tc.said ||
			got.Email.State != tc.m.State || got.Email.Subject != tc.m.Subject {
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

// EVERY REASON AN EMAIL CAN HAVE IS SAID IN A SENTENCE, since a person reads it: each rule of the
// door that says no for good, each word of the checks, and what the book and the mail servers did.
// What another mail server said is marked as its own words, and a reason of a newer version stays
// what it is.
//
// Mutation: drop a rule's sentence, or show another server's line as Crewlet's.
func TestEveryReasonIsSaidInASentence(t *testing.T) {
	t.Parallel()
	outcomes := door.Outcomes()
	noes := outcomes[slices.Index(outcomes, door.Broken):]
	if len(noes) < 15 {
		t.Fatalf("the door says no for %v, so its list has moved", noes)
	}
	in := []string{"spam", "attack", book.ReasonCopy, book.ReasonSystem, book.ReasonNoAnswer, book.ReasonSentence}
	for _, no := range noes {
		if no != door.Stopped { // whose reason is the word
			in = append(in, string(no))
		}
	}
	out := []string{book.ReasonStopped, book.ReasonSilent, book.ReasonBroken, book.ReasonNotRewritten, book.ReasonTries, book.ReasonDomain,
		book.ReasonGone, book.ReasonSentence, book.ReasonNoAnswer}
	for _, w := range email.Rewrites {
		out = append(out, string(w))
	}
	said := func(m email.Message) string { return queries.NewEmailRow(m).Said }
	for _, reason := range in {
		if s := said(email.Message{State: email.StateRefused, Kind: email.KindMail, Reason: reason}); !strings.HasSuffix(s, ".") {
			t.Errorf("an email that came in and has the reason %q is told as %q", reason, s)
		}
	}
	for _, reason := range out {
		if s := said(email.Message{Out: true, State: email.StateUndelivered, Reason: reason}); !strings.HasSuffix(s, ".") || strings.Contains(s, "server said") {
			t.Errorf("an email of ours with the reason %q is told as %q", reason, s)
		}
	}
	for _, state := range []email.State{email.StateWaiting, email.StateUndelivered, email.StateUnsure} {
		if s := said(email.Message{Out: true, State: state, Reason: "550 no such user"}); s != "The other mail server said: 550 no such user" {
			t.Errorf("their words about an email that is %s are told as %q", state, s)
		}
	}
	for _, kind := range []email.Kind{email.KindAutomatic, email.KindReturned} {
		if s := said(email.Message{State: email.StateClosed, Kind: kind}); s == "" {
			t.Errorf("nothing is said of one that is %s", kind)
		}
	}
	for _, m := range []email.Message{{State: email.StateRefused, Reason: "of_a_newer_build"}, {Out: true, State: email.StateStopped, Reason: "of_a_newer_build"}} {
		if row := queries.NewEmailRow(m); row.Said != "" || row.Reason != "of_a_newer_build" {
			t.Errorf("a reason nobody here knows is told as %+v", row)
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
