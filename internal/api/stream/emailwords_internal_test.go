package stream

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/tokens"
)

const janesThread executorkeep.EmailHeld = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"

// throughAssistant is p as Ask Crewlet asks for them.
func throughAssistant(p iam.Principal) iam.Principal {
	p.Via, p.AssistScope = iam.AssistName(uuid.New()), iam.AssistScopeRead
	return p
}

// WHOSE EMAILS A READER READS IS THE AUTHORITY TABLE'S `email.read` TO SAY, agent by agent, and never the trail's: an
// administrator every agent's, a lead their agents', and Ask Crewlet nobody's, though it reads the trail of whoever asks
// it. Whoever sits in an agent's seat got it after the agent, so what came to it before is an administrator's to read. A
// chart that can't answer shows none.
//
// A question put to somebody is theirs, an email's words in it included, and not Ask Crewlet's to read for them.
//
// Mutations, each red: take the body for the emails, ask nothing for an administrator, let a seat read its own, or let
// whoever asks for somebody read what is put to them.
func TestWhoseEmailsAReaderReadsIsTheTablesToSay(t *testing.T) {
	t.Parallel()
	seats := tokens.Seats{"agent-eng": {Handle: "eng-bot"}, "agent-ops": {Handle: "ops-bot"}}
	leading := leadsAgent{seats: map[string]bool{"eng-bot": true}}
	lead := iam.Principal{Kind: iam.KindPerson, Login: "lee.lead", Stage: iam.StageActive, Seat: "lead"}
	admin := adminPrincipal
	admin.Kind = iam.KindPerson
	seated := iam.Principal{Kind: iam.KindPerson, Login: "sam.lee", Stage: iam.StageActive, Seat: "eng-bot"}
	other := iam.Principal{Kind: iam.KindPerson, Login: "pat.ops", Stage: iam.StageActive, Seat: "pat"}
	for name, tc := range map[string]struct {
		chart                authz.Chart
		p                    iam.Principal
		eng, ops, trail, own bool // whether they read eng's emails, ops's, eng's trail, and what is put to them
	}{
		"an administrator":                 {leading, admin, true, true, true, true},
		"the assistant for one":            {leading, throughAssistant(admin), false, false, true, false},
		"eng's lead":                       {leading, lead, true, false, true, true},
		"the assistant for the lead":       {leading, throughAssistant(lead), false, false, true, false},
		"a lead the chart can't tell of":   {authz.NoChart{}, lead, false, false, false, true},
		"who sits in the agent's own seat": {leading, seated, false, false, true, true},
		"anybody else":                     {leading, other, false, false, false, true},
		"whoever has no record":            {leading, workletPrincipal, false, false, false, false},
	} {
		a := newServiceWithSeats(t, tc.chart, seats).AudienceFor(t.Context(), tc.p)
		if a.Emails("agent-eng") != tc.eng || a.Emails("agent-ops") != tc.ops || a.Body("agent-eng") != tc.trail {
			t.Errorf("%s reads eng's emails %v, ops's %v and eng's trail %v, want %v, %v and %v", name, a.Emails("agent-eng"),
				a.Emails("agent-ops"), a.Body("agent-eng"), tc.eng, tc.ops, tc.trail)
		}
		if reach := a.Reach("agent-eng"); reach.Emails != tc.eng || reach.OwnEmails != tc.own ||
			a.Emails("") != a.emails.Every {
			t.Errorf("%s: the live state of eng is masked by %+v, and an event of no seat's is read %v", name, reach, a.Emails(""))
		}
	}
	if (Audience{}).WithEmails(EmailRights{Every: true}).Emails("agent-eng") {
		t.Error("nobody at all reads an agent's emails")
	}
}

// TWO READERS OF WHOM ONE MAY READ AN AGENT'S EMAILS are two audiences, with two encodings of everything that is shaped
// by it: sharing one would hand the first one's words to the other, and comparing equal would keep a socket's rooms and
// words after the right went.
//
// Mutation: leave the emails, or whether what is put to them is theirs, out of Equal, or out of the variant of an
// administrator or of anybody else.
func TestReadersOfDifferentEmailsShareNoEncoding(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]Audience{"an administrator": NewAudience(adminPrincipal, nil),
		"a lead": NewAudience(workletPrincipal, []string{"agent-eng", "agent-ops"})} {
		all := []Audience{a, a.WithEmails(EmailRights{Every: true}), a.WithEmails(EmailRights{Seats: []string{"agent-eng"}}),
			a.WithEmails(EmailRights{Seats: []string{"agent-ops"}})}
		for i, one := range all {
			for j, other := range all {
				if same := i == j; one.Equal(other) != same || (one.variant(false) == other.variant(false)) != same {
					t.Errorf("%s: audiences %d and %d are equal %v with the variants %q and %q", name, i, j, one.Equal(other),
						one.variant(false), other.variant(false))
				}
			}
		}
		twin := a.WithEmails(EmailRights{Seats: []string{"agent-eng", "agent-eng"}})
		if one := all[2]; !one.Equal(twin) || one.variant(true) != twin.variant(true) {
			t.Errorf("%s: two readers of the same agent's emails share no encoding", name)
		}
		// AND WHO READS WHAT IS PUT TO SOMEBODY IN THEIR PLACE shares none of what shows them a question.
		own := a.WithEmails(EmailRights{Own: true})
		if own.Equal(a) || own.variant(true) == a.variant(true) {
			t.Errorf("%s: whoever is asked shares the encoding of what reads for them, %q", name, own.variant(true))
		}
	}
}

// AN EVENT OF A TURN THAT HELD EMAILS IS PUSHED, AND LISTED IN THE SNAPSHOT, WITHOUT ITS WORDS to a reader of the feed who
// may not read those emails, beside others that they are sent whole; and whole to who may.
//
// Mutation: push the event, or list the snapshot's rows, as they are.
func TestAnEventOfEmailsIsPushedByTheRightToThem(t *testing.T) {
	t.Parallel()
	svc := newDecidingService(t, authz.NoChart{})
	admin := adminPrincipal
	admin.Kind = iam.KindPerson
	person, assistant := NewClient(svc.AudienceFor(t.Context(), admin)), NewClient(svc.AudienceFor(t.Context(), throughAssistant(admin)))
	for _, c := range []*Client{person, assistant} { // the person first, whose encoding a shared one would be
		svc.hub.Register(c)
	}
	now := time.Now().UTC()
	for id, held := range map[string]executorkeep.EmailHeld{"plain": executorkeep.EmailNone, "of an email": janesThread} {
		env := livestate.Envelope{ID: id, Type: "agent_phase_completed", Category: "lifecycle", Summary: "zebra", Actor: "zebra",
			AgentID: "agent-eng", Emails: held, Timestamp: now.Format(time.RFC3339Nano),
			Payload: map[string]any{"turn_id": "t1", "phase": "execute", "response": "zebra"}}
		svc.state.Apply(&env)
		svc.hub.Broadcast(Push(KindEvent, FeedEvent(env), now))
	}
	for name, tc := range map[string]struct {
		client *Client
		whole  bool
	}{"an administrator": {person, true}, "the assistant": {assistant, false}} {
		frames := drainClient(tc.client)
		if len(frames) != 2 {
			t.Fatalf("%s was sent %d events, want both", name, len(frames))
		}
		for _, f := range frames {
			sent := string(f.Raw())
			if want := tc.whole || strings.Contains(sent, `"id":"plain"`); strings.Contains(sent, "zebra") != want {
				t.Errorf("%s was sent %s, want its words %v", name, sent, want)
			}
		}
		_, rows := FeedRows(svc.state.RecentEvents(10)).For(tc.client.Audience())
		for _, row := range rows.([]livestate.FeedRow) {
			if want := tc.whole || row.ID == "plain"; (row.Summary == "zebra") != want {
				t.Errorf("%s has the row %+v in the snapshot, want its words %v", name, row, want)
			}
		}
	}
}
