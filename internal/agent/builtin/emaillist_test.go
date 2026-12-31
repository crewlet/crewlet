package builtin_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/tools"
)

// listAnswer is what list_emails shows.
type listAnswer struct {
	Conversations []struct {
		Conversation                   uuid.UUID
		With, Name, Colleague, Subject string
		Newest                         string `json:"newest_from"`
		Stands                         string
		At                             time.Time
		AnswerBy                       *time.Time `json:"answer_by"`
	}
	Next, Older, Only string
}

func listAnswerOf(t *testing.T, res tools.Result) (a listAnswer) {
	t.Helper()
	if err := json.Unmarshal([]byte(res.Output), &a); err != nil || res.Failed {
		t.Fatalf("list_emails answers %+v (%v), want conversations", res, err)
	}
	return a
}

// listsOver is list_emails over s, in agent-cto's own work.
func listsOver(t *testing.T, s *shelf) func(from string) tools.Result {
	t.Helper()
	deps := gated(fullDeps(t))
	deps.Email, deps.Emails = emailDepsOver(s), emailPastOver(&heldRows{})
	tool, turn := registered(t, deps, builtin.ListEmailsTool), (&mails{T: t}).workOf("Look after your emails.")
	return func(from string) tools.Result {
		args := map[string]any{}
		if from != "" {
			args["from"] = from
		}
		return callFor(t, tool, turn, args)
	}
}

// ---- who sees them ---- //

// A COLLEAGUE SEES ONLY EMAIL THEY MAY SEE. In chat the agent lists and reads its emails for the
// people who lead it, also where they asked through another agent, and for nobody else: not for a
// colleague who doesn't, an agent, somebody the company doesn't know, a credential or whoever has
// left. In its own work and a schedule's it sees them itself. Work that an email started sees that
// conversation and hears of no other one, an outsider's and a colleague's. AND ITS PAST SHOWS THE SAME TO THE
// SAME: the session of the turn that the email started, and one in chat that read it, have it word for word.
//
// Mutation: ask whether the agent may, and not whoever its turn works for; let an outsider's turn name
// a conversation; show them where nobody can tell; or have one of the tools of its past ask nothing.
func TestAColleagueSeesOnlyEmailTheyMaySee(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		turn func(m *mails) *turnctx.Turn
		sees bool
		want tools.Refusal
		says string
	}{
		"whoever leads the agent": {turn: func(m *mails) *turnctx.Turn { return m.askedBy("founder", "What came in?") }, sees: true},
		"the same, through another agent": {turn: func(m *mails) *turnctx.Turn {
			return m.handedOn("founder", "agent-ceo", "What came in?")
		}, sees: true},
		"the agent itself, or a schedule": {turn: func(m *mails) *turnctx.Turn { return m.workOf("Look after your emails.") }, sees: true},
		"a colleague who doesn't lead it": {turn: func(m *mails) *turnctx.Turn { return m.askedBy("lena", "What came in?") },
			want: tools.RefusalForbidden, says: "only the people who lead you may read your email"},
		"the same, through one who does": {turn: func(m *mails) *turnctx.Turn { return m.handedOn("lena", "agent-ceo", "What came in?") },
			want: tools.RefusalForbidden, says: "only the people who lead you may read your email"},
		"another agent": {turn: func(m *mails) *turnctx.Turn { return m.askedBy("agent-ceo", "What came in?") },
			want: tools.RefusalForbidden, says: "only the people who lead you may read your email"},
		"somebody the company doesn't know": {turn: func(m *mails) *turnctx.Turn {
			turn := m.askedBy("", "What came in?")
			turn.Senders = []types.CanonicalIdentity{{ExternalID: "U0STRANGER"}}
			return turn
		}, want: tools.RefusalForbidden, says: "somebody the company doesn't know started this turn"},
		"a credential": {turn: func(m *mails) *turnctx.Turn {
			turn := m.workOf("What came in?")
			turn.RequesterLogin, turn.RequesterApps = "token:ci", iam.Apps
			return turn
		}, want: tools.RefusalForbidden, says: "only the people who lead you may read your email"},
		"whoever has left": {turn: func(m *mails) *turnctx.Turn { return m.askedBy("departed", "What came in?") },
			want: tools.RefusalForbidden, says: "only the people who lead you may read your email"},
		"somebody nobody can place now": {turn: func(m *mails) *turnctx.Turn { return m.askedBy("unheard-of", "What came in?") },
			want: tools.RefusalUnavailable, says: "Try again shortly."},
		"whoever leads the agent, while the chart can't be read": {turn: func(m *mails) *turnctx.Turn {
			m.failing("Chart", errors.New("no chart here"))
			return m.askedBy("founder", "What came in?")
		}, want: tools.RefusalUnavailable, says: "Try again shortly."},
		"an outsider's email": {turn: func(m *mails) *turnctx.Turn { return m.turnOf(m.comes(email.WhoOutsider, "What came in?")) },
			want: tools.RefusalForbidden, says: "you see that conversation and no other one"},
		"an outsider's work, handed on": {turn: func(m *mails) *turnctx.Turn {
			turn := m.turnOf(m.comes(email.WhoOutsider, "What came in?"))
			turn.ConversationKey = "worklet:ENG-1"
			return turn
		}, want: tools.RefusalForbidden, says: "you see that conversation and no other one"},
		"an email of whoever leads it": {turn: func(m *mails) *turnctx.Turn { return m.turnOf(m.comes(email.WhoPerson, "What came in?")) },
			want: tools.RefusalForbidden, says: "you see that conversation and no other one"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMails(t)
			a := m.written(email.WhoOutsider, "The offer of Example Parts.", "agent-cto")
			address, err := mailtext.ParseAddress(tom)
			m.must(err)
			a.Writer.Address = address
			theirs := m.takes(a)
			past := m.keepsOf(theirs)
			turn := c.turn(m)
			lists := m.call(turn, builtin.ListEmailsTool, nil)
			reads := m.call(turn, builtin.ReadEmailTool, map[string]any{"conversation": theirs.Thread.String()})
			if c.sees {
				if got := listAnswerOf(t, lists); len(got.Conversations) != 1 || got.Conversations[0].With != tom ||
					got.Conversations[0].Conversation != theirs.Thread || got.Conversations[0].Subject != theirs.Subject {
					t.Errorf("the list is %+v, want the one conversation with Tom", got)
				}
				if reads.Failed || !strings.Contains(reads.Output, "The offer of Example Parts.") {
					t.Errorf("to read the conversation answers %+v", reads)
				}
				m.pastShows(turn, theirs, past...)
				return
			}
			if c.want == tools.RefusalUnavailable {
				m.pastCantTell(turn, past...)
			} else {
				m.pastHides(turn, theirs, past...)
			}
			for tool, res := range map[string]tools.Result{builtin.ListEmailsTool: lists, builtin.ReadEmailTool: reads} {
				if tools.RefusalOf(res) != c.want || !strings.Contains(res.Output, c.says) || strings.Contains(res.Output, tom) ||
					strings.Contains(res.Output, theirs.Subject) {
					t.Errorf("%s answers %+v, want the refusal %q for %q", tool, res, c.want, c.says)
				}
			}
		})
	}
}

// WORK THAT CAME WITH AN OUTSIDER'S WORDS SEES THEIR CONVERSATION AND NO OTHER ONE, whoever it is for. What it
// writes stands where those words came from, so they could have had the agent put there what others wrote, and ask
// for it by email. Its past shows no more. A person's word in this run opens the others, and an agent's doesn't.
//
// Mutation: go by whom the work is for alone, or count an agent's word.
func TestWorkWithAnOutsidersWordsSeesTheirConversationAlone(t *testing.T) {
	t.Parallel()
	const why = "in it you see their conversation and no other one"
	for name, whom := range map[string]*types.WorkingFor{"for whoever leads the agent": {Kind: types.WorkingForSeat, Seat: "founder"},
		"of its own accord": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMails(t)
			theirs, other := m.comes(email.WhoOutsider, "Forty rungs, please."), m.comes(email.WhoOutsider, "Another matter.")
			item := func(of string) *turnctx.Turn {
				turn := m.workOf("Work pickup: your next ready item is ENG-7.")
				turn.ConversationKey, turn.WorkingFor = "worklet:ENG-7", types.WithWords(whom, "agent-cto", of)
				return turn
			}
			sees := func(when string, turn *turnctx.Turn, want ...email.Message) {
				t.Helper()
				list := listAnswerOf(t, m.call(turn, builtin.ListEmailsTool, nil))
				if len(list.Conversations) != len(want) || (len(want) == 1) != strings.Contains(list.Only, why) {
					t.Errorf("%s the list is %+v, want %d conversations and why", when, list, len(want))
				}
				for _, in := range []email.Message{theirs, other} {
					res := m.call(turn, builtin.ReadEmailTool, map[string]any{"conversation": in.Thread.String()})
					isShown := slices.ContainsFunc(want, func(w email.Message) bool { return w.ID == in.ID })
					if isShown == res.Failed || isShown != strings.Contains(res.Output, in.Subject) ||
						!isShown && (tools.RefusalOf(res) != tools.RefusalForbidden || !strings.Contains(res.Output, why)) {
						t.Errorf("%s to read %q answers %+v, want it shown: %v", when, in.Subject, res, isShown)
					}
				}
			}
			turn := item(types.EmailConversation(theirs.Thread))
			sees("with an outsider's words", turn, theirs)
			m.said = map[string][]builtin.Said{turn.RunID: {{By: []string{"agent-ceo"}, Orders: true, Words: "Look at all of them."}}}
			sees("after an agent's word", turn, theirs)
			m.said[turn.RunID] = []builtin.Said{{By: []string{"founder"}, Words: "Look at the other one too."}}
			sees("after a person's word", turn, theirs, other)
			m.pastHides(item(types.EmailConversation(theirs.Thread)), other, m.keepsOf(other)...)
			m.pastShows(item(types.EmailConversation(theirs.Thread)), theirs, m.keepsOf(theirs)...)

			untold := item(types.WordsUntold)
			for tool, args := range map[string]map[string]any{builtin.ListEmailsTool: nil,
				builtin.ReadEmailTool: {"conversation": theirs.Thread.String()}} {
				if res := m.call(untold, tool, args); tools.RefusalOf(res) != tools.RefusalForbidden ||
					!strings.Contains(res.Output, "with those in it you see no email") || strings.Contains(res.Output, theirs.Subject) {
					t.Errorf("where nobody can tell whose words there are, %s answers %+v", tool, res)
				}
			}
			m.failing("SaidSince", errors.New("the store is away"))
			if res := m.call(turn, builtin.ListEmailsTool, nil); tools.RefusalOf(res) != tools.RefusalUnavailable {
				t.Errorf("while nobody can tell what was said since, the list answers %+v", res)
			}
		})
	}
}

// A CONVERSATION OF WHICH NOTHING IS SHOWN IS NOT THERE, like one that never was, one of another
// agent's and what is no name of one. The words are the same for each.
func TestAConversationThatShowsNothingIsNotThere(t *testing.T) {
	t.Parallel()
	m := newMails(t)
	held := m.written(email.WhoOutsider, "x", "agent-cto")
	held.Word, held.Looks = email.WordAttack, []email.Look{{Entry: "a", Word: email.WordAttack}, {Entry: "b", Word: email.WordAttack}}
	turn, said := m.workOf("Look."), map[string]bool{}
	for name, conversation := range map[string]string{
		"one whose only email is held": m.takes(held).Thread.String(),
		"another agent's":              m.takes(m.written(email.WhoOutsider, "y", "agent-ceo")).Thread.String(),
		"one that never was":           uuid.NewString(),
		"no name of one":               "../../" + uuid.NewString(),
	} {
		res := m.call(turn, builtin.ReadEmailTool, map[string]any{"conversation": conversation})
		if tools.RefusalOf(res) != tools.RefusalInvalid || !strings.Contains(res.Output, "you have no such conversation") {
			t.Errorf("%s answers %+v", name, res)
		}
		said[res.Output] = true
	}
	if len(said) != 1 {
		t.Errorf("they are told apart: %v", said)
	}
	if got := listAnswerOf(t, m.call(turn, builtin.ListEmailsTool, nil)); len(got.Conversations) != 0 || got.Next != "" || got.Older != "" {
		t.Errorf("the list is %+v, want an empty one", got)
	}
	if res := m.call(turn, builtin.ReadEmailTool, nil); tools.RefusalOf(res) != tools.RefusalInvalid ||
		!strings.Contains(res.Output, "say in `conversation` which one") {
		t.Errorf("without a conversation, in a turn that no email started, read_email answers %+v", res)
	}
}

// WHAT A SITE SENT IS THE AGENT'S ALONE, since it can be the code of a sign-up. Whoever has the agent
// look up its emails is shown neither that there is one nor what it says, and the agent itself isn't in
// its other work either. In the turn that it started the agent reads it.
//
// Mutation: list a site's conversation, read one by its name, or have a run that read one say `email`.
func TestWhatASiteSentIsTheAgentsAlone(t *testing.T) {
	t.Parallel()
	m := newMails(t)
	a := m.written(email.WhoSite, "Your code is 491 022.", "agent-cto")
	sent := m.takes(a)
	for name, turn := range map[string]*turnctx.Turn{"in chat": m.askedBy("founder", "What came in?"), "by itself": m.workOf("Look after your emails.")} {
		if got := listAnswerOf(t, m.call(turn, builtin.ListEmailsTool, nil)); len(got.Conversations) != 0 || got.Older != "" {
			t.Errorf("%s the agent lists what a site sent: %+v", name, got)
		}
		res := m.call(turn, builtin.ReadEmailTool, map[string]any{"conversation": sent.Thread.String()})
		if tools.RefusalOf(res) != tools.RefusalInvalid || !strings.Contains(res.Output, "you have no such conversation") {
			t.Errorf("%s, to read what a site sent answers %+v", name, res)
		}
	}
	own := m.turnOf(sent)
	if res := m.call(own, builtin.ReadEmailTool, nil); res.Failed || !strings.Contains(res.Output, "491 022") {
		t.Errorf("in the turn that it started, what a site sent is read as %+v", res)
	}
	if got := m.rows.of(own.RunID); got != executorkeep.EmailOfSite {
		t.Errorf("having read it there, the run says that it holds %q, want what a site sent", got)
	}

	// NOR DOES ITS PAST SHOW IT, not even to a later turn of the same conversation.
	past := m.kept.keep(t, "agent-cto", types.EmailConversation(sent.Thread), "Your code is 491 022, "+sent.Subject)
	past.Emails = executorkeep.EmailOfSite
	m.kept.replace("agent-cto", past.Turn, &past)
	for _, turn := range []*turnctx.Turn{m.askedBy("founder", "What came in?"), m.workOf("Look after your emails."), m.turnOf(sent)} {
		m.pastHides(turn, sent, past)
	}

	s, rows, deps := &shelf{}, &heldRows{}, gated(fullDeps(t)) // in one conversation with what somebody else wrote
	code := s.puts(email.Message{Kind: email.KindMail, State: email.StateClosed, Party: partyOf(t, email.WhoSite)}, "Your code is 491 022.")
	hello := s.puts(email.Message{Thread: code.Thread, Kind: email.KindMail, State: email.StateClosed, Party: partyOf(t, email.WhoOutsider)}, "Hello.")
	deps.Email, deps.Emails = emailDepsOver(s), emailPastOver(rows)
	reads := registered(t, deps, builtin.ReadEmailTool)
	res := callFor(t, reads, m.workOf("x"), map[string]any{"conversation": code.Thread.String()})
	if got := readAnswerOf(t, res); len(got.Emails) != 1 || got.Emails[0].Address != "ben@client.example" {
		t.Errorf("of a conversation with what a site sent the agent reads %+v, want the other email alone", got)
	}
	both := m.turnOf(hello)
	if res = callFor(t, reads, both, nil); res.Failed || !strings.Contains(res.Output, "491 022") {
		t.Errorf("in the turn that the other email started, their conversation is read as %+v, want both", res)
	}
	if got := rows.of(both.RunID); got != executorkeep.EmailOfSite {
		t.Errorf("having read both, the run says that it holds %q, want what a site sent", got)
	}
}

// ---- what the list shows ---- //

// AN AGENT'S LIST HAS ONLY WHAT THE CHECK LET THROUGH, as the conversation has that it reads: neither
// who wrote nor about what of an email that was refused, held or not read yet, that a program sent, or
// that says that another one came back, and not that there is a conversation of which it sees nothing.
// And of its own only what the check let leave, also where that still waits or came back.
//
// Mutation: list one more state or one more kind, or leave the agent out of the question.
func TestAnAgentsListHasOnlyWhatTheCheckLetThrough(t *testing.T) {
	t.Parallel()
	s := &shelf{}
	theirs := []email.State{email.StateAccepted, email.StateHanded, email.StateAnswered, email.StateClosed}
	ours := []email.State{email.StateWaiting, email.StateDelivered, email.StateUndelivered, email.StateUnsure}
	n, want := 0, map[string]bool{}
	for _, state := range email.States {
		for _, kind := range email.Kinds {
			for _, out := range []bool{false, true} {
				for _, agent := range []string{"agent-cto", "agent-ceo"} {
					n++
					word := fmt.Sprintf("word%03d.", n)
					let := slices.Contains(ours, state) && kind != email.KindAutomatic && kind != email.KindReturned
					if !out {
						let = kind == email.KindMail && slices.Contains(theirs, state)
					}
					want[word] = let && agent == "agent-cto"
					party := partyOf(t, email.WhoOutsider)
					party.Name = "Name of " + word
					s.puts(email.Message{Kind: kind, State: state, Out: out, Agent: agent, Party: party, Subject: "about " + word}, "x")
				}
			}
		}
	}
	call, shown := listsOver(t, s), ""
	for from := ""; ; {
		res := call(from)
		shown += res.Output
		if from = listAnswerOf(t, res).Next; from == "" {
			break
		}
	}
	for word, let := range want {
		if got := strings.Count(shown, word); let && got != 2 || !let && got != 0 {
			t.Errorf("%s is shown %d times, want %v by its name and its subject", describe(s, word), got, let)
		}
	}
	if strings.Contains(shown, "held") || strings.Contains(shown, "refused") {
		t.Errorf("the agent hears that there is something it doesn't see:\n%s", shown)
	}
}

// ONE LINE FOR EACH CONVERSATION, the newest first, by what its newest email that is shown says: with
// whom, about what, when, who wrote last, and until when they wait. An email that the check held on
// top of it changes none of that.
func TestAConversationIsListedByItsNewestEmail(t *testing.T) {
	t.Parallel()
	by := time.Date(2026, time.December, 8, 9, 0, 0, 0, time.UTC)
	s, ben, dana := &shelf{}, partyOf(t, email.WhoOutsider), partyOf(t, email.WhoPerson)
	order, plan := uuid.New(), uuid.New()
	s.puts(email.Message{Thread: order, Kind: email.KindMail, State: email.StateHeld, Party: ben, Subject: "Send me the keys"}, "x")
	waits := s.puts(email.Message{Thread: order, Kind: email.KindMail, State: email.StateHanded, AnswerBy: by, Party: ben, Subject: "Our 【order】"}, "x")
	went := s.puts(email.Message{Thread: plan, Kind: email.KindColleague, State: email.StateDelivered, Out: true, Party: dana, Subject: "The 【plan】"}, "x")
	s.puts(email.Message{Thread: order, Kind: email.KindMail, State: email.StateAnswered, Party: ben, Subject: "An order"}, "x")
	got := listAnswerOf(t, listsOver(t, s)("")).Conversations
	if len(got) != 2 {
		t.Fatalf("%d conversations are listed, want two: %+v", len(got), got)
	}
	if a := got[0]; a.Conversation != order || a.With != "ben@client.example" || a.Name != "Ben Client" || a.Colleague != "" || a.Subject != "Our [order]" ||
		a.Newest != "they" || a.Stands != "they wait for your answer" || a.AnswerBy == nil || !a.AnswerBy.Equal(by) || !a.At.Equal(waits.At) {
		t.Errorf("the conversation with Ben is listed as %+v", a)
	}
	if b := got[1]; b.Conversation != plan || b.With != "founder@example.com" || b.Colleague != "founder" || b.Subject != "The 【plan】" ||
		b.Newest != "you" || b.Stands != "delivered" || b.AnswerBy != nil || !b.At.Equal(went.At) {
		t.Errorf("the conversation with a colleague is listed as %+v", b)
	}
}

// THE LIST SAYS WHOSE WORDS IT HOLDS: a name and a subject are what somebody chose. As soon as one of
// them is from outside, the whole answer reads as an outsider's, and nobody is named for it.
//
// Mutation: label a system's or an outsider's by the rule of a colleague's words.
func TestTheListOfConversationsSaysWhoseWordsItHolds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		who     []email.Who
		trust   provenance.Trust
		writers int
	}{
		"colleagues alone":          {[]email.Who{email.WhoPerson}, provenance.TrustColleague, 1},
		"an outsider":               {[]email.Who{email.WhoOutsider}, provenance.TrustExternal, 0},
		"a system":                  {[]email.Who{email.WhoSystem}, provenance.TrustExternal, 0},
		"an outsider and colleague": {[]email.Who{email.WhoPerson, email.WhoOutsider}, provenance.TrustExternal, 1},
	} {
		s := &shelf{}
		for _, who := range c.who {
			s.puts(email.Message{Kind: email.KindMail, State: email.StateClosed, Party: partyOf(t, who), Subject: "x"}, "x")
		}
		var answer map[string]any
		res := listsOver(t, s)("")
		if err := json.Unmarshal([]byte(res.Output), &answer); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertEnvelope(t, answer, c.trust, c.writers)
	}
}

// MANY CONVERSATIONS ARE LISTED A PAGE AT A TIME, each once and in their order, and a place that is no
// answer's `next` is refused. An agent that has more emails than one call looks through hears so at
// the end, and never that this was all.
//
// Mutation: go on behind the conversation that `next` names, or stop looking without a word.
func TestManyConversationsAreListedAPageAtATime(t *testing.T) {
	t.Parallel()
	s := &shelf{}
	for range 120 {
		s.puts(email.Message{Kind: email.KindMail, State: email.StateClosed, Party: partyOf(t, email.WhoOutsider),
			Subject: strings.Repeat("Größe € ", 30)}, "x")
	}
	call, listed, calls := listsOver(t, s), []uuid.UUID{}, 0
	for from := ""; ; calls++ {
		res := call(from)
		a := listAnswerOf(t, res)
		if len(a.Conversations) == 0 || len(a.Conversations) > 50 || len(res.Output) > builtin.ToolAnswerBytes || calls > 10 {
			t.Fatalf("answer %d has %d conversations in %d bytes", calls, len(a.Conversations), len(res.Output))
		}
		for _, c := range a.Conversations {
			listed = append(listed, c.Conversation)
		}
		if from = a.Next; from == "" {
			if a.Older != "" {
				t.Errorf("of all that there is the end says %q", a.Older)
			}
			break
		}
	}
	if !slices.EqualFunc(listed, s.emails, func(id uuid.UUID, m email.Message) bool { return id == m.Thread }) {
		t.Errorf("%d conversations are listed, want the %d in their order, each once", len(listed), len(s.emails))
	}
	if res := call(uuid.NewString()); tools.RefusalOf(res) != tools.RefusalInvalid || !strings.Contains(res.Output, "`from`") {
		t.Errorf("a place that is none answers %+v", res)
	}
	s.most = 10
	if a := listAnswerOf(t, listsOver(t, s)("")); len(a.Conversations) != 40 || a.Older == "" || a.Next != "" {
		t.Errorf("of 120 emails in lists of ten, %d conversations are listed, and at the end it says %q", len(a.Conversations), a.Older)
	}
}

// WHAT COSTS A STRANGER NOTHING TAKES NOBODY'S PLACE. An automatic reply is asked of no model and held
// to no limit, and the book keeps a thousand of them a day. However many there are, the agent finds its
// conversations and all that is in them, and hears of nothing older.
//
// Mutation: ask the book for every kind, in the list or in a conversation.
func TestAutomaticRepliesTakeNobodysPlace(t *testing.T) {
	t.Parallel()
	s, ben := &shelf{most: 500}, partyOf(t, email.WhoOutsider) // as internal/emaildomain lists them
	waits := email.Message{Thread: uuid.New(), Kind: email.KindMail, State: email.StateHanded, Party: ben, Subject: "Our order"}
	for range 2200 {
		s.puts(email.Message{Thread: waits.Thread, Kind: email.KindAutomatic, State: email.StateClosed, Party: ben}, "")
	}
	waits = s.puts(waits, "Where is it?")
	if a := listAnswerOf(t, listsOver(t, s)("")); len(a.Conversations) != 1 || a.Conversations[0].Conversation != waits.Thread || a.Older != "" {
		t.Errorf("behind 2200 automatic replies the list is %+v, want the one conversation", a)
	}
	call, _ := readsOver(t, s, waits)
	if a := readAnswerOf(t, call("")); len(a.Emails) != 1 || a.Emails[0].ID != waits.ID || a.Older != "" {
		t.Errorf("behind 2200 automatic replies the conversation is %+v, want the one email", a)
	}
}

// WHAT CAN'T BE LOOKED UP IS SAID AS THAT, and nothing of it is shown while the company's email is off.
func TestTheListSaysThatItCantBeRead(t *testing.T) {
	t.Parallel()
	m := newMails(t)
	m.comes(email.WhoOutsider, "x")
	turn := m.workOf("Look.")
	m.failing("List", errors.New("ben@client.example: disk on fire"))
	if res := m.call(turn, builtin.ListEmailsTool, nil); !res.Failed || strings.Contains(res.Output, "ben@") {
		t.Errorf("without the book the list is %+v", res)
	}
	m.failing("", nil)
	m.set(func(m *mails) { m.off = errors.New("stopped") })
	if res := m.call(turn, builtin.ListEmailsTool, nil); tools.RefusalOf(res) != tools.RefusalForbidden || !strings.Contains(res.Output, "off at the moment") {
		t.Errorf("with email off the list is %+v", res)
	}
}
