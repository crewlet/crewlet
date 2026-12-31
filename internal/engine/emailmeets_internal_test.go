package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// workedFor is whom a turn worked for, and whose words came with that.
func workedFor(kind executorkeep.WorkedForKind, name, words string) *executorkeep.WorkedFor {
	return &executorkeep.WorkedFor{Kind: kind, Name: name, WordsOf: words}
}

// Turns that worked for lead, with nobody's words and with an outsider's, and one that worked for that outsider.
var (
	forLead         = workedFor(executorkeep.WorkedForSeat, "lead", "")
	forLeadWithHers = workedFor(executorkeep.WorkedForSeat, "lead", hersThread)
	forHer          = workedFor(executorkeep.WorkedForOutsider, "", hersThread)
)

// keptApartLine is in what a call is told that names a session which is over and which its work may not go on in.
const keptApartLine = "is over, and your work may not go on in it"

// lastSession is a session swe ended in conversation on the Worklet task item, which worked for whom says and holds
// emails.
func lastSession(conversation, item string, whom *executorkeep.WorkedFor, emails executorkeep.EmailHeld) executordomain.Session {
	return keptOf("old", conversation, item, whom, emails)
}

// keptOf is [lastSession] of the turn turn.
func keptOf(turn, conversation, item string, whom *executorkeep.WorkedFor, emails executorkeep.EmailHeld) executordomain.Session {
	s := sessionOn(turn, conversation, item, executorkeep.WorkedForSeat)
	s.WorkedFor, s.Emails = whom, emails
	return s
}

// A MEET GOES ON ONLY IN A SESSION WHOSE EVERY WORD ITS WORK MAY HAVE, since the turn that takes it up has them all:
// one with the same outsider's words, or with none as the meet's work has none, in no email's conversation, that holds
// no email this work may not see but those the colleague wrote for the very same. Else they join in a session of their
// own, and a call that names it is told why, or, for its emails, what it is told of a turn that was never theirs. WHAT
// THE WORK MAY SEE is judged for a turn of the colleague's, never for the run that calls, which here sees all of its own.
//
// Mutations, each red: ask of a session that is over only whether the two may talk; leave the outsider's words off what
// it says of its work, or take an end that could not say for one with none; leave out its conversation, its emails or
// whom it wrote them for; answer one that holds emails by another sentence; keep an outsider from their own; judge a
// stranger's run as its seat's own work; or judge by the ceiling of the call.
func TestAMeetGoesOnOnlyInASessionItsWorkMayHaveAllOf(t *testing.T) {
	t.Parallel()
	const chat, unknown = "chat:a", "swe has no session by the turn id"
	forQA, wrote := workedFor(executorkeep.WorkedForSeat, "qa", ""), executorkeep.EmailWritten
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	i := 0
	for name, tc := range map[string]struct {
		// whom is whom lead's run works for, nil for its own work, and stranger that nobody knows who woke it.
		whom     *types.WorkingFor
		stranger bool
		kept     executordomain.Session
		// refuses is what the call that names the session is told, "" where the meet goes on in it.
		refuses string
	}{
		"a colleague's":                               {kept: lastSession(chat, "1", forQA, "")},
		"one with an outsider's words":                {kept: lastSession(chat, "1", forLeadWithHers, ""), refuses: keptApartLine},
		"an outsider's":                               {kept: lastSession(chat, "1", forHer, ""), refuses: keptApartLine},
		"one whose end could not say whom it was for": {kept: lastSession(chat, "1", nil, ""), refuses: keptApartLine},
		"one in an email's conversation":              {kept: lastSession(hersThread, "1", forLead, hersThread), refuses: unknown},
		"one in their own email's conversation": {whom: asOutsider(hersThread), kept: lastSession(hersThread, "1", forHer, hersThread),
			refuses: keptApartLine},
		"one that read an email":                {kept: lastSession(chat, "1", forLead, hersThread), refuses: unknown},
		"one that wrote an email for the same":  {kept: lastSession(chat, "1", forLead, wrote)},
		"one that wrote an email for another":   {kept: lastSession(chat, "1", forQA, wrote), refuses: unknown},
		"one that wrote, for a stranger's work": {stranger: true, kept: lastSession(chat, "1", forLead, wrote), refuses: unknown},
		"a colleague's, for a stranger's work":  {stranger: true, kept: lastSession(chat, "1", forQA, "")},
		"an outsider's, for the same":           {whom: asOutsider(hersThread), kept: lastSession(chat, "1", forHer, hersThread)},
		"an outsider's, for another":            {whom: asOutsider(hisThread), kept: lastSession(chat, "1", forHer, ""), refuses: keptApartLine},
		"a colleague's, for an outsider":        {whom: asOutsider(hersThread), kept: lastSession(chat, "1", forLead, ""), refuses: keptApartLine},
		"one with the same outsider's words": {whom: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "qa", WordsOf: hersThread},
			kept: lastSession(chat, "1", forLeadWithHers, "")},
		"one without the words this work has": {whom: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "qa", WordsOf: hersThread},
			kept: lastSession(chat, "1", forLead, ""), refuses: keptApartLine},
		"one that wrote an email for the same, whose work has an outsider's words": {
			whom: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lead", WordsOf: hersThread},
			kept: lastSession(chat, "1", forLeadWithHers, wrote), refuses: unknown},
	} {
		i++
		turn := "lead-" + strconv.Itoa(i)
		tc.kept.Turn = "old-" + strconv.Itoa(i)
		r.e.executorSessions = keptSessions{kept: []executordomain.Session{tc.kept}}
		run := sandbox.PendingRun{TurnID: turn, AgentHandle: "lead", ConversationKey: worklet.ItemConversation("1"),
			WorkItem: taskItem("1"), WorkingFor: tc.whom}
		if tc.stranger {
			run.CeilingKind = authz.CeilingStranger
		}
		lead := r.atWork(t, run)

		want := meetSeatAnswer{Seat: "swe", State: meet.StateCalled}
		if tc.refuses == "" {
			want.Session = tc.kept.Turn
		}
		got := r.answered(t, lead, meetInvite{Seat: "swe"})
		r.e.releaseMeetClaims([]uuid.UUID{got.Claim})
		if got.Claim, got.Epoch = uuid.Nil, 0; got != want {
			t.Errorf("%s: swe answers %+v, want %+v", name, got, want)
		}

		var said string
		err := r.e.checkMeetSessions(builtin.OutsideAnyTurn(t.Context()), lead,
			[]meetInvite{{Seat: "swe", Session: tc.kept.Turn}}, map[string]meetSeatAnswer{}, false)
		if refused, ok := errors.AsType[*meetRunRefused](err); ok {
			said = refused.said
		}
		if (err != nil) != (tc.refuses != "") || !strings.Contains(said, tc.refuses) {
			t.Errorf("%s: the call that names it is told %q (%v), want %q", name, said, err, tc.refuses)
		}
		r.ends(t, turn)
	}
}

// WHETHER A TURN THAT A MEET STARTS ELSEWHERE GOES ON FROM A SESSION IS WHETHER TWO RUNS FOR THE SAME MAY MEET, over
// every two that work can be for: the log weighs what an end says ([goesOnElsewhere]) as the engine weighs a run's row
// ([mayMeet]), and an end that could not say whom it was for is gone on from by nothing.
//
// Mutation: weigh the words alone in one of the two, or take an end that says nothing for one with none, and a pair differs.
func TestATurnStartedElsewhereGoesOnWhereTwoRunsMayMeet(t *testing.T) {
	t.Parallel()
	with := func(w types.WorkingFor, of string) types.WorkingFor { w.WordsOf = of; return w }
	own, lead := types.WorkingFor{Kind: types.WorkingForSeat, Seat: "swe"}, *asSeat("lead")
	credential := types.WorkingFor{Kind: types.WorkingForCredential, Login: "ci", Apps: []iam.Grant{iam.GrantWorklet}}
	whoms := []types.WorkingFor{own, with(own, hersThread), lead, with(lead, hersThread), with(lead, hisThread),
		with(lead, types.WordsUntold), credential, with(credential, hersThread), {Kind: types.WorkingForStranger},
		{Kind: types.WorkingForStranger, WordsOf: types.WordsUntold}, {Kind: types.WorkingForNobody}, *asOutsider(hersThread), *asOutsider(hisThread)}
	all := executordomain.HeadSight{Emails: executorkeep.EmailSight{Scope: executorkeep.EmailsAll}}
	for _, a := range whoms {
		seen := goesOnElsewhere(all, sandbox.PendingRun{AgentHandle: "swe", WorkingFor: &a})
		for _, b := range whoms {
			_, worked := sandbox.WorkedOn(sandbox.PendingRun{AgentHandle: "swe", WorkingFor: &b})
			if got, want := seen.Shows("old", "", worked), mayMeet(a, b); worked == nil || got != want {
				t.Errorf("work for %+v goes on after a turn for %+v (%+v): %v, and two such runs may meet: %v", a, b, worked, got, want)
			}
		}
		if seen.Shows("old", "", nil) {
			t.Errorf("work for %+v goes on after a turn that could not say whom it was for", a)
		}
	}
}

// OF SEVERAL SESSIONS ON THE WORK A MEET GOES ON IN THE NEWEST THAT ITS WORK MAY HAVE ALL OF, AND THE TURN IT STARTS GOES
// ON IN THAT ONE: a newer one with other words is passed over by both, in the same conversation as in another, and one
// that fits elsewhere goes before one that doesn't in the meet's own. There a turn starts as any does, and goes on with
// what that conversation has.
//
// Mutations, each red: stop at the newest that doesn't fit; look in the meet's own conversation for any session at all;
// have the message not say that its work is elsewhere, or the turn's row that it was started there; or let the started turn
// read that conversation as its own turns do.
func TestAMeetAndTheTurnItStartsGoOnInTheSameSession(t *testing.T) {
	t.Parallel()
	own := worklet.ItemConversation("1")
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	i := 0
	for name, tc := range map[string]struct {
		whom *types.WorkingFor
		kept []executordomain.Session // newest first
		// session is the turn whose session the seat is met in, "" for the meet's own conversation, and from what the
		// turn started there goes on from.
		session string
		from    []string
	}{
		"a newer one there has an outsider's words": {kept: []executordomain.Session{keptOf("newer", "chat:a", "1", forLeadWithHers, ""),
			keptOf("older", "chat:a", "1", forLead, "")}, session: "older", from: []string{"older"}},
		"a newer one there has none, and the work is hers": {whom: asOutsider(hersThread), kept: []executordomain.Session{
			keptOf("newer", "chat:a", "1", forLead, ""), keptOf("older", "chat:a", "1", forHer, "")}, session: "older", from: []string{"older"}},
		"a newer one elsewhere has an outsider's words": {kept: []executordomain.Session{keptOf("newer", "chat:b", "1", forHer, ""),
			keptOf("older", "chat:a", "1", forLead, "")}, session: "older", from: []string{"older"}},
		"a newer one there holds an email": {kept: []executordomain.Session{keptOf("newer", "chat:a", "1", forLead, hersThread),
			keptOf("older", "chat:a", "1", forLead, "")}, session: "older", from: []string{"older"}},
		"one in the meet's own doesn't fit": {kept: []executordomain.Session{keptOf("newer", own, "1", forLeadWithHers, ""),
			keptOf("older", "chat:a", "1", forLead, "")}, session: "older", from: []string{"older"}},
		"one in the meet's own fits": {kept: []executordomain.Session{keptOf("newer", "chat:a", "1", forLead, ""),
			keptOf("older", own, "1", forLead, "")}, from: []string{"older"}},
		"one in the meet's own is all there is": {kept: []executordomain.Session{keptOf("newer", own, "1", forLeadWithHers, "")},
			from: []string{"newer"}},
		"none fits": {kept: []executordomain.Session{keptOf("newer", "chat:a", "1", forLeadWithHers, "")}},
	} {
		i++
		kept := keptSessions{kept: tc.kept}
		r.e.executorSessions, r.e.executorHeads = kept, kept
		lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-" + strconv.Itoa(i), AgentHandle: "lead", ConversationKey: own,
			WorkItem: taskItem("1"), WorkingFor: tc.whom})
		got := r.answered(t, lead, meetInvite{Seat: "swe"})
		r.e.releaseMeetClaims([]uuid.UUID{got.Claim})
		if got.Session != tc.session {
			t.Errorf("%s: swe is met in %+v, want in the session of %q", name, got, tc.session)
		}
		m := meetWith(t, lead, meet.Participant{Seat: "swe", State: meet.StateCalled, Session: tc.session})
		p, _ := m.Participant("swe")
		msg := r.e.aboutWork(t.Context(), m, p, types.MeetMessage{})
		if msg.Elsewhere != (tc.session != "") {
			t.Errorf("%s: a message about %s says elsewhere %v", name, msg.Conversation, msg.Elsewhere)
		}
		read, err := r.startedRead(whomOf(m.WorkingFor), msg)
		if err != nil || !slices.Equal(read.told, tc.from) {
			t.Errorf("%s: the turn it starts goes on from %q (%v), want %q", name, read.told, err, tc.from)
		}
		if base := read.frozen(); base != nil && base.Elsewhere != msg.Elsewhere || base == nil && len(tc.from) > 0 {
			t.Errorf("%s: its run's row has %+v, want it started elsewhere %v", name, base, msg.Elsewhere)
		}
		r.ends(t, lead.TurnID)
	}
}

// startedRead is what a turn of swe's for whom, which msg starts, reads of its conversation, and why it may not start.
func (r *meetRig) startedRead(whom types.WorkingFor, msg types.MeetMessage) (*conversationRead, error) {
	company := r.e.Company()
	req := Request{RunID: "next", Handle: "swe", ConversationKey: msg.Conversation,
		Events: []*events.Event{events.New(msg, events.TraceContext{})}}
	read := r.e.readConversation(context.Background(), company, req, &turnctx.Turn{RunID: req.RunID, Org: company.Org,
		Seat: company.Org.AgentSeatByHandle(req.Handle), ConversationKey: req.ConversationKey, WorkingFor: &whom}, provenance.NewBoundary())
	return read, read.goesOnFromNothing(req)
}

// meetWith is a meet that caller's run opened with p, on the run's work and for whom that is.
func meetWith(t *testing.T, caller sandbox.PendingRun, p meet.Participant) meet.Meet {
	t.Helper()
	id := uuid.New()
	m, _, err := meet.Open(id, meetCallOf(caller, id, "the release plan"), []meet.Participant{p}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m.WorkItem, m.WorkingFor = caller.WorkItem, sandbox.CarrierOf(caller) // as openMeet has them
	return m
}

// A TURN THAT A MEET STARTS IN ANOTHER CONVERSATION HAS SOMETHING THERE TO GO ON FROM, OR IT DOES NOT START: it would
// begin a session there that the conversation's next turn takes up. So where the session it was to go on in was taken up
// since by work with an outsider's words, where it can't be read, and where the company keeps none. The meet's own
// conversation begins one, whatever is there.
//
// Mutations, each red: start it all the same; or take a read that failed for one that found nothing.
func TestATurnStartedElsewhereHasSomethingToGoOnFrom(t *testing.T) {
	t.Parallel()
	unread := errors.New("no answer")
	r := newMeetRig(t)
	for name, tc := range map[string]struct {
		log       headReader
		elsewhere bool
		want      error
	}{
		"a session that fits":                    {log: keptSessions{kept: []executordomain.Session{lastSession("chat:a", "1", forLead, "")}}, elsewhere: true},
		"one with an outsider's words":           {log: keptSessions{kept: []executordomain.Session{lastSession("chat:a", "1", forHer, "")}}, elsewhere: true, want: errSessionApart},
		"nothing":                                {log: keptSessions{}, elsewhere: true, want: errSessionApart},
		"a log that can't be read":               {log: keptSessions{fails: unread}, elsewhere: true, want: unread},
		"nothing, in the meet's own":             {log: keptSessions{}},
		"an unreadable log, in the meet's own":   {log: keptSessions{fails: unread}},
		"no log at all, on a node without reads": {elsewhere: true, want: errSessionApart},
	} {
		r.e.executorHeads = tc.log
		if tc.log == nil {
			r.e.executorHeads = nil
		}
		_, err := r.startedRead(*asSeat("lead"), types.MeetMessage{Conversation: "chat:a", Elsewhere: tc.elsewhere})
		if !errors.Is(err, tc.want) || err != nil && tc.want == nil {
			t.Errorf("%s: a turn started there is told %v, want %v", name, err, tc.want)
		}
	}
}

// WHERE THAT WAS TAKEN UP SINCE THE CALL THE SEAT LEAVES, as one whose run ended: its start is spent, and whoever called it
// would wait for it.
//
// Mutations, each red: start its turn all the same, and swe stays; or have it leave as after a turn that failed.
func TestASeatWhoseSessionWasTakenUpSinceItsCallLeaves(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{lastSession("chat:a", "2", forLead, "")}}
	r.e.executorHeads = keptSessions{kept: []executordomain.Session{keptOf("since", "chat:a", "2", forHer, "")}}
	lead, job := r.deskTurn(t, "lead-turn")
	got, err := newMeetDesk(r.e).Call(t.Context(), lead, job, builtin.MeetCall{Summary: "the release plan",
		Message: "Can we ship on Friday?", Colleagues: []builtin.MeetColleague{{Seat: "swe", Session: "old", Needed: true}}})
	if err != nil || got.Meet == uuid.Nil {
		t.Fatalf("the call opened nothing: %+v, %v", got.Seats, err)
	}
	var swe meet.Participant
	eventually(t, "swe to leave the meet", func() bool {
		swe = r.participant(t, got.Meet, "swe")
		return swe.State == meet.StateLeft
	})
	if swe.Reason != meet.ReasonEnded {
		t.Errorf("swe has left for %q, want %q", swe.Reason, meet.ReasonEnded)
	}
}

// A COMPANY THAT KEEPS NO SESSIONS HAS ITS SEATS MET IN THE MEET'S OWN CONVERSATION, whatever its log still names of one:
// none is found for a call, and none can be named.
//
// Mutations, each red: look for one whatever the company keeps, and swe's slot is claimed for a session that no turn can
// go on in; or find the one that the call names.
func TestACompanyThatKeepsNoSessionsMeetsInTheMeetsOwnConversation(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{lastSession("chat:a", "1", forLead, "")}}
	company := *r.e.Company()
	doc := *company.Config
	doc.TurnEngine.ConversationSession.Enabled = org.Off()
	company.Config = &doc
	r.e.epoch.current.Store(&company)
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: worklet.ItemConversation("1"),
		WorkItem: taskItem("1")})
	got := r.answered(t, lead, meetInvite{Seat: "swe"})
	r.e.releaseMeetClaims([]uuid.UUID{got.Claim})
	if got.State != meet.StateCalled || got.Session != "" {
		t.Errorf("swe answers %+v, want called in the meet's own conversation", got)
	}
	err := r.e.checkMeetSessions(t.Context(), lead, []meetInvite{{Seat: "swe", Session: "old"}}, map[string]meetSeatAnswer{}, false)
	if refused, ok := errors.AsType[*meetRunRefused](err); !ok || !strings.Contains(refused.said, "swe has no session by the turn id") {
		t.Errorf("the call that names one is told %v, want that swe has none", err)
	}
}

// A SESSION THAT CAME TO HOLD AN EMAIL AFTER THE CALL HAD LOOKED KEEPS ITS SEAT OUT, once its run is over: the turn
// would go on in it. A run at work is met whatever it holds, and in the meet's own conversation a turn starts as any
// does there, which goes on with what it may see ([Engine.goesOnWith]). Work for somebody whose seat the company has
// given up sees no email, and that is certain.
//
// Mutations, each red: start the seat in the session named, or say it is met there; keep out a run at work for its
// emails; judge the meet's own conversation as another; or take a seat that is gone for one that can't be looked up.
func TestASeatStartsInNoSessionThatCameToHoldAnEmail(t *testing.T) {
	t.Parallel()
	own := worklet.ItemConversation("1")
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: own, WorkItem: taskItem("1")})
	forGone := lead
	forGone.WorkingFor = asSeat("gone")
	r.atWork(t, sandbox.PendingRun{TurnID: "reads", AgentHandle: "swe", ConversationKey: "chat:b", WorkItem: taskItem("2"),
		Emails: hersThread})
	joined := meetSeatAnswer{Seat: "swe", State: meet.StateJoined, How: meet.HowRun, TurnID: "reads", Session: "reads", On: "ENG-2"}
	for name, tc := range map[string]struct {
		caller    sandbox.PendingRun
		named, in string
		settled   bool
		want      meetSeatAnswer
	}{
		"in another conversation":         {caller: lead, named: "old", in: "chat:a", settled: true, want: declined("swe", meet.ReasonEnded)},
		"in the meet's own conversation":  {caller: lead, named: "old", in: own},
		"at work in another conversation": {caller: lead, named: "reads", in: "chat:a", settled: true, want: joined},
		"for somebody who has left":       {caller: forGone, named: "old", in: "chat:a", settled: true, want: declined("swe", meet.ReasonEnded)},
	} {
		r.e.executorSessions = keptSessions{kept: []executordomain.Session{lastSession(tc.in, "1", forLead, hersThread)}}
		topic, got, settled := r.e.meetHolder(uuid.New(), tc.caller, map[string]string{"swe": tc.named}).standing(t.Context(), "swe", "")
		got.LaunchID = ""
		if got != tc.want || settled != tc.settled || !settled && topic.conversation != own {
			t.Errorf("%s: swe stands as %+v, settled %v, in %s; want %+v", name, got, settled, topic.conversation, tc.want)
		}
	}
}

// WHERE IT CAN'T BE TOLD WHICH EMAILS THE WORK MAY SEE, NOTHING IS SAID OF A SESSION THAT HOLDS ONE: whoever a call that
// names it is about is unavailable for now, not told of as if that turn had never been theirs or as if it were over, and
// neither a call that names none nor a list finds it. EVERY OTHER SESSION IS NAMED, FOUND AND LISTED AS EVER, and so is a run
// at work: none of that is in question in a company without email, whoever can't be looked up. Whose seat the company has
// given up is no such case, and sees none for certain.
//
// Mutations, each red: read a sight that can't be told as one of no emails, and the call is refused; have it fail the call,
// the search or the list whatever a session holds; or take a seat that is gone for one that can't be looked up.
func TestACallIsToldNothingOfASessionThatCantBeJudged(t *testing.T) {
	t.Parallel()
	r, _ := sessionsRig(t)
	mail, plain := qaEnded("mail", "chat:a", "1", "cto"), qaEnded("plain", "chat:b", "1", "cto")
	mail.Emails = hersThread
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{mail, plain}}
	r.launchOn(t, "at-work", "qa", "cto", "3", "chat:c")
	names := func(caller sandbox.PendingRun, turn string) (meetSeatAnswer, error) {
		answers := map[string]meetSeatAnswer{}
		err := r.e.checkMeetSessions(t.Context(), caller, []meetInvite{{Seat: "qa", Session: turn}}, answers, false)
		return answers["qa"], err
	}
	for whom, tc := range map[string]struct {
		mail    meetSeatAnswer // what the call that names the one with an email has of qa
		refused bool           // or that the call is refused
		apart   meet.Reason    // why no turn of qa's starts in it, where the call was made before
	}{
		"ada":  {mail: declined("qa", meet.ReasonUnavailable), apart: meet.ReasonUnavailable}, // whom this node can't look up
		"gone": {refused: true, apart: meet.ReasonEnded},
	} {
		turn := "for-" + whom
		r.begin(t, sandbox.PendingRun{TurnID: turn, AgentHandle: "swe", Role: "SWE", Harness: "claude-code", Requester: whom,
			WorkingFor: asSeat(whom), WorkItem: taskItem("1"), ConversationKey: "chat:" + whom, CreatedAt: time.Now().UTC()})
		caller := mustRow(t, r.store, turn)
		got, err := names(caller, "mail")
		if refused, ok := errors.AsType[*meetRunRefused](err); got != tc.mail || ok != tc.refused || err != nil && !ok ||
			ok && !strings.Contains(refused.said, "qa has no session by the turn id") {
			t.Errorf("for %s: the call that names the session with an email has %+v (%v), want %+v, refused %v", whom, got, err, tc.mail, tc.refused)
		}
		if got, err := names(caller, "plain"); err != nil || got != (meetSeatAnswer{}) {
			t.Errorf("for %s: the call that names the one without has %+v (%v), want nothing against it", whom, got, err)
		}
		h := r.e.meetHolder(uuid.New(), caller, nil)
		for _, s := range []executordomain.Session{mail, plain} {
			named, want := sessionKept(s, taskItem("1")), meet.Reason("")
			if s.Turn == "mail" {
				want = tc.apart
			}
			if why := h.keptApart(t.Context(), "qa", meetTopic{conversation: s.ConversationKey, named: &named}); why != want {
				t.Errorf("for %s: a turn is kept from starting in %s for %q, want %q", whom, s.Turn, why, want)
			}
		}
		if on := h.resumed(t.Context(), "qa", topicOfCall(caller, h.conversation), nil); on.session != "plain" {
			t.Errorf("for %s: a call that names none finds %q, want the newest that holds no email", whom, on.session)
		}
		chart := r.e.Company().Org
		listed, err := r.desk.Sessions(builtin.OutsideAnyTurn(t.Context()),
			&turnctx.Turn{RunID: turn, Seat: chart.SeatByHandle("swe"), Org: chart, Requester: whom}, "qa")
		if err != nil {
			t.Fatal(err)
		}
		var turns []string
		for _, s := range listed {
			turns = append(turns, s.Turn)
		}
		if want := []string{"at-work", "plain"}; !slices.Equal(turns, want) {
			t.Errorf("for %s: the list has %q, want %q", whom, turns, want)
		}
	}
}

// WHAT IS SAID LATER IS ABOUT THE WORK OF THE RUN THAT THE SEAT IS MET IN WHILE THAT IS AT WORK, whatever it holds: so it
// finds the run, and the run reads none as a message of the meet's own conversation, whose next turn would take its
// session up. ONCE IT IS OVER it is about the meet's own work where the session holds by then what this work may not go
// on with, and a seat whose place was claimed for such a session is started nowhere.
//
// Mutations, each red: judge a run at work as a session that is over; send the message, or start the seat, as about the
// session's work whatever it holds once it is over; or never.
func TestWhatIsSaidLaterGoesOnInNoSessionThatCameToHoldAnEmail(t *testing.T) {
	t.Parallel()
	own := worklet.ItemConversation("1")
	r := newMeetRig(t)
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: own, WorkItem: taskItem("1")})
	working := func(turn, conversation string, emails executorkeep.EmailHeld) {
		r.atWork(t, sandbox.PendingRun{TurnID: turn, AgentHandle: "swe", ConversationKey: conversation, WorkItem: taskItem("2"),
			WorkingFor: asSeat("lead"), Emails: emails})
	}
	working("reads", "chat:b", hersThread)
	working("in-an-email", hersThread, "")
	working("ending", "chat:a", hersThread)
	if _, decided, err := r.rt.pending.DecideEnding(t.Context(), "ending", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
		t.Fatalf("decide the ending: %v, %v", decided, err)
	}
	for name, tc := range map[string]struct {
		met   string
		in    string
		whom  *executorkeep.WorkedFor
		held  executorkeep.EmailHeld
		apart bool
	}{
		"nothing":                              {whom: forLead},
		"an email written for the same":        {whom: forLead, held: executorkeep.EmailWritten},
		"an email read":                        {whom: forLead, held: hersThread, apart: true},
		"an outsider's words":                  {whom: forLeadWithHers, apart: true},
		"an email, its run at work":            {met: "reads", in: "chat:b"},
		"an email's conversation, run at work": {met: "in-an-email", in: hersThread},
		"an email, its run's end decided":      {met: "ending", apart: true},
	} {
		r.e.executorSessions = keptSessions{kept: []executordomain.Session{lastSession("chat:a", "2", tc.whom, tc.held)}}
		m := meetWith(t, lead, meet.Participant{Seat: "swe", State: meet.StateCalled, Session: cmp.Or(tc.met, "old")})
		p, _ := m.Participant("swe")
		conversation, item := cmp.Or(tc.in, "chat:a"), "2"
		if tc.apart {
			conversation, item = own, "1"
		}
		msg := r.e.aboutWork(t.Context(), m, p, types.MeetMessage{})
		if msg.Conversation != conversation || msg.WorkItem == nil || msg.WorkItem.ID != item || msg.Elsewhere == tc.apart {
			t.Errorf("a session that holds %s: the message is about %s and %+v, elsewhere %v, want %s and task %s", name, msg.Conversation,
				msg.WorkItem, msg.Elsewhere, conversation, item)
		}
		if err := r.e.publishMeetStart(t.Context(), m, lead, types.MeetMessage{}, p, uuid.New()); errors.Is(err, errSessionApart) != tc.apart ||
			!tc.apart && err != nil {
			t.Errorf("a session that holds %s: swe's start answers %v, want refused %v", name, err, tc.apart)
		}
	}
}

// A MESSAGE THAT ITS RUN ENDED WITHOUT READING STARTS A TURN WHERE IT WAS ONLY IF THE MEET'S WORK MAY GO ON THERE BY
// THEN; else its seat has left the meet, since its turn ended. Where that can't be told it is decided again. One about the
// meet's own work starts there whatever the session holds that the seat was met in.
//
// Mutations, each red: start on what the message says alone; leave the seat in the meet with nothing to come; or have it
// leave for a read that failed.
func TestAMessageStartsNoTurnInASessionKeptApart(t *testing.T) {
	t.Parallel()
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: worklet.ItemConversation("1"),
		WorkItem: taskItem("1")})
	m := meetWith(t, lead, meet.Participant{Seat: "swe", State: meet.StateCalled, Session: "old"})
	fits := lastSession("chat:a", "2", forLead, "")
	for name, tc := range map[string]struct {
		log    keptSessions
		inOwn  bool
		act    meetAct
		reason meet.Reason
	}{
		"one that fits":                       {log: keptSessions{kept: []executordomain.Session{fits}}, act: meetStart},
		"one that holds an email":             {log: keptSessions{kept: []executordomain.Session{lastSession("chat:a", "2", forLead, hersThread)}}, act: meetLeave, reason: meet.ReasonEnded},
		"one with an outsider's words":        {log: keptSessions{kept: []executordomain.Session{lastSession("chat:a", "2", forLeadWithHers, "")}}, act: meetLeave, reason: meet.ReasonEnded},
		"one in an email's conversation":      {log: keptSessions{kept: []executordomain.Session{lastSession(hersThread, "2", forLead, hersThread)}}, act: meetLeave, reason: meet.ReasonEnded},
		"one that is gone":                    {act: meetLeave, reason: meet.ReasonEnded},
		"one that can't be read":              {log: keptSessions{fails: errors.New("no answer")}, act: meetSilent},
		"an email, about the meet's own work": {log: keptSessions{kept: []executordomain.Session{lastSession("chat:a", "2", forLead, hersThread)}}, inOwn: true, act: meetStart},
	} {
		r.e.executorSessions = tc.log
		msg := &types.MeetMessage{Conversation: "chat:a", Elsewhere: true}
		if tc.inOwn {
			msg = &types.MeetMessage{Conversation: m.Conversation}
		}
		v := r.e.meetRoom(t.Context(), m, meetSeat{handle: "swe", key: "swe", conversation: msg.Conversation, c: r.e.conditionsFor(nil)("swe")}, msg)
		v.room.Release()
		if v.act != tc.act || v.why != tc.reason {
			t.Errorf("%s: the message is decided %v for %q, want %v for %q", name, v.act, v.why, tc.act, tc.reason)
		}
	}
}

// A RUN IS LISTED ONLY THE ENDED SESSIONS OF A COLLEAGUE'S THAT A MEET FOR ITS WORK MAY GO ON IN, in each conversation the
// newest of those: none that read an email it may not see, or wrote one for somebody else, none in an email's
// conversation, and none with an outsider's words that its own work came without, BUT IN ITS OWN CONVERSATION, where the
// meet goes on with what any turn there does. A RUN AT WORK IS LISTED WHATEVER IT HOLDS, until its end is decided. Of one
// that holds emails it is told where it stands and nothing that was asked.
//
// Mutations, each red: list what [meetSight.opens] refuses, or by what the asking run may see itself; judge the run's own
// conversation as another; pass a conversation by for its newest session; judge a run at work by its emails, or one whose
// end is decided as at work; or title a session that holds an email.
func TestARunIsListedNoSessionThatItsMeetMayNotGoOnIn(t *testing.T) {
	t.Parallel()
	r, turn := sessionsRig(t)
	holding := func(s executordomain.Session, words string, held executorkeep.EmailHeld) executordomain.Session {
		s.WorkedFor.WordsOf, s.Emails = words, held
		return s
	}
	working := func(turn, conversation, item string) {
		r.begin(t, sandbox.PendingRun{TurnID: turn, AgentHandle: "qa", Role: "qa", Harness: "claude-code", Requester: "cto",
			TaskDescription: "work of " + turn, ConversationKey: conversation, WorkItem: taskItem(item), Emails: hersThread,
			CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor(turn, "qa", "qa")}})
	}
	working("reads", "chat:r", "3")
	working("ends", "chat:s", "11")
	if _, decided, err := r.store.DecideEnding(t.Context(), "ends", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !decided {
		t.Fatalf("decide the ending: %v, %v", decided, err)
	}
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{
		holding(qaEnded("plain", "chat:a", "4", "cto"), "", ""),
		holding(qaEnded("wrote", "chat:b", "5", "cto"), "", executorkeep.EmailWritten),
		holding(qaEnded("wrote-adas", "chat:c", "6", "ada"), "", executorkeep.EmailWritten),
		holding(qaEnded("read", "chat:d", "7", "cto"), "", hersThread),
		holding(qaEnded("mail", hersThread, "8", "cto"), "", executorkeep.EmailWritten),
		holding(qaEnded("hers", "chat:e", "9", "cto"), hersThread, ""),
		holding(qaEnded("hers-here", "chatlet:c1", "12", "cto"), hersThread, ""),
		holding(qaEnded("hers-newer", "chat:f", "10", "cto"), hersThread, ""),
		holding(qaEnded("older", "chat:f", "10", "cto"), "", "")}}
	got, err := r.desk.Sessions(builtin.OutsideAnyTurn(t.Context()), turn, "qa")
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, s := range got {
		said = append(said, s.Turn+" on "+s.Item+": "+s.Title)
	}
	if want := []string{"reads on ENG-3: ", "plain on ENG-4: the words of plain", "wrote on ENG-5: ",
		"hers-here on ENG-12: the words of hers-here", "older on ENG-10: the words of older"}; !slices.Equal(said, want) {
		t.Errorf("run-a is shown %q of qa's, want %q", said, want)
	}
}
