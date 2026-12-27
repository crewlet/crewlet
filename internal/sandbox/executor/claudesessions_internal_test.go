package executor

import (
	"testing"

	"github.com/crewlet/crewlet/internal/harnesscheck/resumes"
)

// THE RECORDED SESSIONS ARE ANSWERED AS RECORDED, so that what the daily check
// holds the newest release to is what this build says (internal/harnesscheck); and
// no request of a measured release held a record otherwise than answered.
//
// Mutation: read a reply's later records as a message of their own, or change one recorded answer,
// and it goes red.
func TestTheRecordedSessionsAreAnsweredAsRecorded(t *testing.T) {
	t.Parallel()
	sessions, err := resumes.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) < 200 {
		t.Fatalf("%d sessions are recorded, too few to hold a release to", len(sessions))
	}
	for _, s := range sessions {
		read := rcChain(t, "", s.Lines...)
		answers := make([]byte, len(s.Lines))
		for i := range s.Lines {
			answers[i] = resumes.NoRecord
			if h, ok := read.handles[i+1]; ok {
				answers[i] = map[handedness]byte{handedYes: resumes.Sent, handedNo: resumes.NotSent,
					handedUnknown: resumes.CannotTell}[read.c.Sent(h)]
			}
		}
		if string(answers) != s.Answers {
			t.Errorf("session %q is answered %s, and %s is recorded", s.Name, answers, s.Answers)
		}
		for _, r := range s.Requests {
			for _, by := range r.By {
				for _, differs := range (resumes.Session{Lines: s.Lines, Answers: string(answers)}).Differs(by, r.Held) {
					t.Errorf("session %q, %s: %s", s.Name, by, differs)
				}
			}
		}
	}
}
