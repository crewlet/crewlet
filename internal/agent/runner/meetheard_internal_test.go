package runner

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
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

// A MEET'S LEAD IS TOLD AGAIN AS WHAT CAME THERE, UNDER ITS OWN KIND. The
// carrying on is kept as a lead of kind meet, so a later brief to a session
// that may lack it tells the colleague's message again in its writer's fence,
// under a heading that says the work waited in a meet, never that it stopped
// to ask.
//
// Mutation: keep the lead as an answer (drop the Meet case from Asked.lead),
// or introduce it as one (earlierKind without its meet case), and this goes
// red.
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
	lead.Round = 1
	for _, fresh := range []bool{true, false} {
		section := earlierAnswers([]ResumeLead{{Lead: *lead}}, 1, nil, 0, fresh, b).section.Text
		if !strings.Contains(section, "What came in a meet this work waited in") ||
			strings.Contains(section, "a question this work asked") {
			t.Errorf("fresh %v: the earlier meet lead is told as:\n%s", fresh, section)
		}
	}
}
