package engine

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/worklet"
)

// workedFor is whom a turn worked for, and whose words came with that.
func workedFor(kind executorkeep.WorkedForKind, name, words string) *executorkeep.WorkedFor {
	return &executorkeep.WorkedFor{Kind: kind, Name: name, WordsOf: words}
}

// forLead is a turn that worked for lead, with nobody's words.
var forLead = workedFor(executorkeep.WorkedForSeat, "lead", "")

// lastSession is a session swe ended in conversation on the Worklet task item, which worked for whom says and holds
// emails.
func lastSession(conversation, item string, whom *executorkeep.WorkedFor, emails executorkeep.EmailHeld) executordomain.Session {
	s := sessionOn("old", conversation, item, executorkeep.WorkedForSeat)
	s.WorkedFor, s.Emails = whom, emails
	return s
}

// A MEET GOES ON ONLY IN A SESSION WHOSE EVERY WORD ITS WORK MAY HAVE, since the turn that takes it up has them all:
// one with the same outsider's words, or with none as the meet's work has none, in no email's conversation, that holds
// no email this work may not see but those the colleague wrote for the very same. Else they join in a session of their
// own, and a call that names it is told why, or, for its emails, what it is told of a turn that was never theirs.
//
// Mutations, each red: ask of a session that is over only whether the two may talk; leave the outsider's words off what
// it says of its work, or take an end that could not say for one with none; leave out its conversation, its emails or
// whom it wrote them for; answer one that holds emails by another sentence; or keep an outsider from their own.
func TestAMeetGoesOnOnlyInASessionItsWorkMayHaveAllOf(t *testing.T) {
	t.Parallel()
	const chat, unknown = "chat:a", "swe has no session by the turn id"
	forQA, wrote := workedFor(executorkeep.WorkedForSeat, "qa", ""), executorkeep.EmailWritten
	hers := workedFor(executorkeep.WorkedForOutsider, "", hersThread)
	withHers := workedFor(executorkeep.WorkedForSeat, "lead", hersThread)
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	i := 0
	for name, tc := range map[string]struct {
		// whom is whom lead's run works for, nil for its own work.
		whom *types.WorkingFor
		kept executordomain.Session
		// refuses is what the call that names the session is told, "" where the meet goes on in it.
		refuses string
	}{
		"a colleague's":                               {kept: lastSession(chat, "1", forQA, "")},
		"one with an outsider's words":                {kept: lastSession(chat, "1", withHers, ""), refuses: apartLine},
		"an outsider's":                               {kept: lastSession(chat, "1", hers, ""), refuses: apartLine},
		"one whose end could not say whom it was for": {kept: lastSession(chat, "1", nil, ""), refuses: apartLine},
		"one in an email's conversation":              {kept: lastSession(hersThread, "1", forLead, ""), refuses: unknown},
		"one that read an email":                      {kept: lastSession(chat, "1", forLead, hersThread), refuses: unknown},
		"one that wrote an email for the same":        {kept: lastSession(chat, "1", forLead, wrote)},
		"one that wrote an email for another":         {kept: lastSession(chat, "1", forQA, wrote), refuses: unknown},
		"an outsider's, for the same":                 {whom: asOutsider(hersThread), kept: lastSession(chat, "1", hers, hersThread)},
		"an outsider's, for another":                  {whom: asOutsider(hisThread), kept: lastSession(chat, "1", hers, ""), refuses: apartLine},
		"a colleague's, for an outsider":              {whom: asOutsider(hersThread), kept: lastSession(chat, "1", forLead, ""), refuses: apartLine},
		"one with the same outsider's words": {whom: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "qa", WordsOf: hersThread},
			kept: lastSession(chat, "1", withHers, "")},
		"one without the words this work has": {whom: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "qa", WordsOf: hersThread},
			kept: lastSession(chat, "1", forLead, ""), refuses: apartLine},
	} {
		i++
		turn := "lead-" + strconv.Itoa(i)
		tc.kept.Turn = "old-" + strconv.Itoa(i)
		r.e.executorSessions = keptSessions{kept: []executordomain.Session{tc.kept}}
		lead := r.atWork(t, sandbox.PendingRun{TurnID: turn, AgentHandle: "lead", ConversationKey: worklet.ItemConversation("1"),
			WorkItem: taskItem("1"), WorkingFor: tc.whom})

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
		err := r.e.checkMeetSessions(t.Context(), lead, []meetInvite{{Seat: "swe", Session: tc.kept.Turn}}, map[string]meetSeatAnswer{}, false)
		if refused, ok := errors.AsType[*meetRunRefused](err); ok {
			said = refused.said
		}
		if (err != nil) != (tc.refuses != "") || !strings.Contains(said, tc.refuses) {
			t.Errorf("%s: the call that names it is told %q (%v), want %q", name, said, err, tc.refuses)
		}
		r.ends(t, turn)
	}
}

// A SESSION THAT CAME TO HOLD AN EMAIL AFTER THE CALL HAD LOOKED KEEPS ITS SEAT OUT, once its run is over: the turn
// would go on in it. A run at work is met whatever it holds, and in the meet's own conversation a turn starts as any
// does there, which goes on with what it may see ([Engine.goesOnWith]).
//
// Mutations, each red: start the seat in the session named, or say it is met there; keep out a run at work for its
// emails; or judge the meet's own conversation as another.
func TestASeatStartsInNoSessionThatCameToHoldAnEmail(t *testing.T) {
	t.Parallel()
	own := worklet.ItemConversation("1")
	r := newMeetRig(t)
	waitHeld(t, r.e, "swe")
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: own, WorkItem: taskItem("1")})
	r.atWork(t, sandbox.PendingRun{TurnID: "reads", AgentHandle: "swe", ConversationKey: "chat:b", WorkItem: taskItem("2"),
		Emails: hersThread})
	joined := meetSeatAnswer{Seat: "swe", State: meet.StateJoined, How: meet.HowRun, TurnID: "reads", Session: "reads", On: "ENG-2"}
	for name, tc := range map[string]struct {
		named, in string
		settled   bool
		want      meetSeatAnswer
	}{
		"in another conversation":         {named: "old", in: "chat:a", settled: true, want: declined("swe", meet.ReasonUnavailable)},
		"in the meet's own conversation":  {named: "old", in: own},
		"at work in another conversation": {named: "reads", in: "chat:a", settled: true, want: joined},
	} {
		r.e.executorSessions = keptSessions{kept: []executordomain.Session{lastSession(tc.in, "1", forLead, hersThread)}}
		topic, got, settled := r.e.meetHolder(uuid.New(), lead, map[string]string{"swe": tc.named}).standing(t.Context(), "swe", "")
		got.LaunchID = ""
		if got != tc.want || settled != tc.settled || !settled && topic.conversation != own {
			t.Errorf("%s: swe stands as %+v, settled %v, in %s; want %+v", name, got, settled, topic.conversation, tc.want)
		}
	}
}

// WHAT IS SAID LATER IS ABOUT THE MEET'S OWN WORK where the session a seat is met in holds by then what that work may not
// go on with: whichever run of the seat is at work takes it as it is, and where none is a turn starts on the meet's own.
// A seat whose place was claimed for such a session is started nowhere.
//
// Mutations, each red: send the message, or start the seat, as about the session's work whatever it holds; or never.
func TestWhatIsSaidLaterGoesOnInNoSessionThatCameToHoldAnEmail(t *testing.T) {
	t.Parallel()
	own := worklet.ItemConversation("1")
	r := newMeetRig(t)
	lead := r.atWork(t, sandbox.PendingRun{TurnID: "lead-on-task", AgentHandle: "lead", ConversationKey: own, WorkItem: taskItem("1")})
	id := uuid.New()
	m, _, err := meet.Open(id, meetCallOf(lead, id, "the release plan"),
		[]meet.Participant{{Seat: "swe", State: meet.StateCalled, Session: "old"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m.WorkItem, m.WorkingFor = lead.WorkItem, sandbox.CarrierOf(lead) // as openMeet has them
	p, _ := m.Participant("swe")
	for name, tc := range map[string]struct {
		whom  *executorkeep.WorkedFor
		held  executorkeep.EmailHeld
		apart bool
	}{
		"nothing":                       {whom: forLead},
		"an email written for the same": {whom: forLead, held: executorkeep.EmailWritten},
		"an email read":                 {whom: forLead, held: hersThread, apart: true},
		"an outsider's words":           {whom: workedFor(executorkeep.WorkedForSeat, "lead", hersThread), apart: true},
	} {
		r.e.executorSessions = keptSessions{kept: []executordomain.Session{lastSession("chat:a", "2", tc.whom, tc.held)}}
		conversation, item := "chat:a", "2"
		if tc.apart {
			conversation, item = own, "1"
		}
		msg := r.e.aboutWork(t.Context(), m, p, types.MeetMessage{})
		if msg.Conversation != conversation || msg.WorkItem == nil || msg.WorkItem.ID != item {
			t.Errorf("a session that holds %s: the message is about %s and %+v, want %s and task %s", name, msg.Conversation,
				msg.WorkItem, conversation, item)
		}
		if err := r.e.publishMeetStart(t.Context(), m, lead, types.MeetMessage{}, p, uuid.New()); errors.Is(err, errSessionApart) != tc.apart ||
			!tc.apart && err != nil {
			t.Errorf("a session that holds %s: swe's start answers %v, want refused %v", name, err, tc.apart)
		}
	}
}

// A RUN IS LISTED ONLY THE ENDED SESSIONS OF A COLLEAGUE'S THAT A MEET FOR ITS WORK MAY GO ON IN: none that read an email
// it may not see, or wrote one for somebody else, none in an email's conversation, and none with an outsider's words that
// its own work came without. OF ONE THAT HOLDS EMAILS IT IS TOLD WHERE IT STANDS and nothing that was asked, at work or over.
//
// Mutations, each red: list what [meetSight.opens] refuses; or title a session that holds an email.
func TestARunIsListedNoSessionThatItsMeetMayNotGoOnIn(t *testing.T) {
	t.Parallel()
	r, turn := sessionsRig(t)
	holding := func(s executordomain.Session, words string, held executorkeep.EmailHeld) executordomain.Session {
		s.WorkedFor.WordsOf, s.Emails = words, held
		return s
	}
	r.begin(t, sandbox.PendingRun{TurnID: "reads", AgentHandle: "qa", Role: "qa", Harness: "claude-code", Requester: "cto",
		TaskDescription: "work of reads", ConversationKey: "chat:r", WorkItem: taskItem("3"), Emails: hersThread,
		CreatedAt: time.Now().UTC(), Steer: sandbox.RunSteer{Seat: r.steers.anchor("reads", "qa", "qa")}})
	r.e.executorSessions = keptSessions{kept: []executordomain.Session{
		holding(qaEnded("plain", "chat:a", "4", "cto"), "", ""),
		holding(qaEnded("wrote", "chat:b", "5", "cto"), "", executorkeep.EmailWritten),
		holding(qaEnded("wrote-adas", "chat:c", "6", "ada"), "", executorkeep.EmailWritten),
		holding(qaEnded("read", "chat:d", "7", "cto"), "", hersThread),
		holding(qaEnded("mail", hersThread, "8", "cto"), "", ""),
		holding(qaEnded("hers", "chat:e", "9", "cto"), hersThread, "")}}
	got, err := r.desk.Sessions(t.Context(), turn, "qa")
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, s := range got {
		said = append(said, s.Turn+" on "+s.Item+": "+s.Title)
	}
	if want := []string{"reads on ENG-3: ", "plain on ENG-4: the words of plain", "wrote on ENG-5: "}; !slices.Equal(said, want) {
		t.Errorf("run-a is shown %q of qa's, want %q", said, want)
	}
}
