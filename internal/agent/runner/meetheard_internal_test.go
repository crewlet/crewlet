package runner

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
)

// heardIn is a run carried on out of meet by a colleague's message.
func heardIn(meet uuid.UUID) Asked {
	return Asked{Question: sandbox.MeetWaitQuestion, Meet: &MeetHeard{Meet: meet, Heard: &steer.Wake{ID: "mw-1",
		By: "u-ana", Text: "the API is ready",
		Label: provenance.Label{Source: provenance.SourceMeetMessage, Trust: provenance.TrustColleague}}}}
}

// A MEET CARRIES A RUN ON WITH A COLLEAGUE'S WORDS, NEVER AN ANSWER. Its next
// prompt, continued or reseeded, names the meet and hands the message inside
// its writer's fence; mail tells it that mail came and nothing was said; a
// message this node could not open sends it to read the meet; none says a
// person answered a question.
//
// Mutation: tell the meet's carrying on as a person's answer (drop the Meet
// case from answerContinuation or answerReseed), or render the words
// unfenced, and this goes red.
func TestAMeetCarriesARunOnWithAColleaguesWordsNeverAnAnswer(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	meet := uuid.New()
	heard := heardIn(meet)
	fenced := heard.Meet.Heard.Label.Fence(b, "the API is ready")
	for name, tc := range map[string]struct {
		asked Asked
		want  []string
	}{
		"a message":  {heard, []string{fenced, meet.String()}},
		"mail":       {Asked{Meet: &MeetHeard{Meet: meet, Mail: true}}, []string{"other mail came", meet.String()}},
		"not opened": {Asked{Meet: &MeetHeard{Meet: meet, Unopened: true}}, []string{"which could not be opened"}},
	} {
		for how, told := range map[string]string{"continued": tc.asked.Continuation(b),
			"reseeded": tc.asked.Reseed(b)} {
			for _, want := range tc.want {
				if !strings.Contains(told, want) {
					t.Errorf("%s, %s: the prompt lacks %q:\n%s", name, how, want, told)
				}
			}
			if strings.Contains(told, "answered") || strings.Contains(told, "Your question") {
				t.Errorf("%s, %s: the prompt tells an answer:\n%s", name, how, told)
			}
		}
	}
}

// A RUN A MEET CARRIED ON BESIDE ITS QUESTION IS TOLD THAT IT STILL WAITS: what it asked,
// that nobody answered, that its turn's end waits for them again, and how to withdraw a
// question the meet settles; and what came in the meet, or that its brief tells it. One
// carrying the work on in a session of its own is not told to finish it, which it cannot
// before the answer.
//
// Mutations, each red: tell it as a run that waited in the meet; leave out what it asked, or
// how to withdraw it; or tell a fresh run to finish the task.
func TestARunAMeetCarriedOnBesideItsQuestionIsToldThatItStillWaits(t *testing.T) {
	t.Parallel()
	b, meet := provenance.NewBoundary(), uuid.New()
	said := heardIn(meet).Meet
	for name, tc := range map[string]struct {
		heard *MeetHeard
		tells string
	}{
		"a message":       {said, said.Heard.Label.Fence(b, "the API is ready")},
		"one left unread": {&MeetHeard{Meet: meet, Unread: true}, "had not been read when the turn ended: it is told below"},
	} {
		asked := Asked{Question: "which branch?", Stands: "run-7", Meet: tc.heard}
		for how, told := range map[string]string{"continued": asked.Continuation(b), "reseeded": asked.Reseed(b)} {
			for _, want := range []string{tc.tells, meet.String(), "which branch?", "Nobody has answered the question yet",
				"`" + toolname.WithdrawAsk + "` (`run`: `run-7`)"} {
				if !strings.Contains(told, want) {
					t.Errorf("%s, %s: the prompt lacks %q:\n%s", name, how, want, told)
				}
			}
			for _, never := range []string{"waited in", "Then finish the task", "answered:"} {
				if strings.Contains(told, never) {
					t.Errorf("%s, %s: the prompt says %q:\n%s", name, how, never, told)
				}
			}
		}
	}
}

// WHAT CAME IN A MEET IS TOLD BESIDE THE ANSWER IT CAME WITH, never in its place: a run
// answered as a colleague's message was to carry it on is told each as what it is, whatever
// became of the answer, and a later brief tells each again under its own kind.
//
// Mutations, each red: tell the message alone, or the answer; or keep a lead of one of them.
func TestWhatCameInAMeetIsToldBesideTheAnswer(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	for name, tc := range map[string]struct {
		asked Asked
		tells string
	}{
		"an answer": {Asked{Answer: "use main"}, "use main"},
		"a reply too large to reach it": {Asked{Refused: &RefusedReply{Messages: 1, Bytes: 9000, MaxBytes: 4096}},
			"too large to reach"},
		"its own withdrawal": {Asked{Answer: "the meet settled it", Withdrawn: true},
			"withdrew it before anybody answered: the meet settled it"},
	} {
		asked := tc.asked
		asked.Question, asked.Meet = "which branch?", heardIn(uuid.New()).Meet
		words := asked.Meet.Heard.Label.Fence(b, "the API is ready")
		for how, told := range map[string]string{"continued": asked.Continuation(b), "reseeded": asked.Reseed(b)} {
			if !strings.Contains(told, tc.tells) || !strings.Contains(told, "## A message came in a meet too") ||
				!strings.Contains(told, words) {
				t.Errorf("%s, %s: want %q and the colleague's words told:\n%s", name, how, tc.tells, told)
			}
		}
		leads := asked.leads()
		if len(leads) != 2 || leads[0].Kind != sandbox.LeadKindAnswer || leads[1].Kind != sandbox.LeadKindMeet {
			t.Fatalf("%s: %d leads are kept, want the answer's and the meet's", name, len(leads))
		}
		for i, want := range []string{tc.tells, words} {
			if told := answerAgain(leads[i].Kind, *leads[i].Answer, nil, answerAt{}, b); !strings.Contains(told, want) {
				t.Errorf("%s: lead %d is told again without %q:\n%s", name, i, want, told)
			}
		}
	}
}

// A MEET'S LEAD IS TOLD AGAIN AS WHAT CAME THERE, UNDER ITS OWN KIND. The
// carrying on is kept as a lead of kind meet, so a later brief to a session
// that may lack it tells the colleague's message again in its writer's fence,
// under a heading that says the work waited in a meet, never that it stopped
// to ask.
//
// Mutation: keep the lead as an answer (drop the Meet case from Asked.lead),
// introduce it as one (earlierKind without its meet case), or tell what was left
// unread as what could not be opened, and this goes red.
func TestAMeetsLeadIsToldAgainAsWhatCameThere(t *testing.T) {
	t.Parallel()
	b := provenance.NewBoundary()
	asked := heardIn(uuid.New())
	lead := asked.lead()
	if lead.Kind != sandbox.LeadKindMeet || lead.Answer == nil || lead.Answer.Meet == nil {
		t.Fatalf("the lead is %+v; want a meet's", lead)
	}
	told := answerAgain(lead.Kind, *lead.Answer, nil, answerAt{}, b)
	if !strings.Contains(told, asked.Meet.Heard.Label.Fence(b, "the API is ready")) ||
		strings.Contains(told, "answered") {
		t.Errorf("the meet's lead is told again as:\n%s", told)
	}
	unread := (&Asked{Meet: &MeetHeard{Meet: uuid.New(), Unread: true}}).lead()
	if told := answerAgain(unread.Kind, *unread.Answer, nil, answerAt{}, b); !strings.Contains(told, "had not been read") {
		t.Errorf("what was left unread is told again as:\n%s", told)
	}
	lead.Round = 1
	for _, fresh := range []bool{true, false} {
		section := earlierAnswers([]ResumeLead{{Lead: *lead}}, 1, nil, 0, fresh, b).section.Text
		if !strings.Contains(section, "What came in a meet this work was in") ||
			strings.Contains(section, "a question this work asked") {
			t.Errorf("fresh %v: the earlier meet lead is told as:\n%s", fresh, section)
		}
	}
}
