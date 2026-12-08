package topics_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A BROWSER'S LIVE SUBJECT IS ONE JOB'S LITERAL: its launch's id as one token
// under the space's prefix, so two jobs are two subjects and a follower of one
// hears nothing of the other, and no launch names none, since a subject built
// around nothing is a real one nobody listens on. The literal is written out
// once, because a constant-only assertion would pass with every constant set
// to "x".
//
// Mutations, each red: build the subject from the launch's URN rather than its
// id; answer a subject for the nil launch.
func TestABrowsersLiveSubjectIsOneJobsLiteral(t *testing.T) {
	t.Parallel()
	if got := topics.BrowserLive(uuid.Nil); got != "" {
		t.Errorf("BrowserLive(uuid.Nil) = %q, want \"\": a subject built around no launch is one nobody "+
			"listens on", got)
	}
	const launch = "6c2f1a9e-3b7d-4e58-9a10-2d4c6e8f0b13"
	if got, want := topics.BrowserLive(uuid.MustParse(launch)), "crewlet.browser.live."+launch; got != want {
		t.Errorf("BrowserLive(%s) = %q, want %q", launch, got, want)
	}
	a, b := topics.BrowserLive(uuid.New()), topics.BrowserLive(uuid.New())
	if a == b {
		t.Errorf("two launches share the live subject %q", a)
	}
	for _, subject := range []string{a, b} {
		requirePublishableSubject(t, subject)
		if rest, ok := strings.CutPrefix(subject, topics.BrowserLivePrefix); !ok || strings.Contains(rest, ".") {
			t.Errorf("%q is not one token under %q", subject, topics.BrowserLivePrefix)
		}
	}
}
