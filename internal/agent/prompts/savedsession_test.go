package prompts

import (
	"strings"
	"testing"
	"time"
)

// A SESSION SAVED WHILE ITS RUN WORKED SAYS WHEN AND THAT IT WENT ON: the
// instant it was saved (in UTC, whatever zone it was read in), that the run
// went on after it, that it may end mid-call, that calls after it are told
// below, and that the working tree is read first. With no instant it names
// none, never the zero time, and it names no checkpoint.
//
// Mutation: leave the instant out; say it in the zone it was read in; or say
// the zero time, and the run is told the wrong instant.
func TestASessionSavedWhileItsRunWorkedSaysWhenAndThatItWentOn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 8, 9, 20, 0, 0, time.UTC)
	said := []string{"## The session above was saved while its run still worked\n",
		"Any call it then made through your tools is told below",
		"the files it changed are in no record, so check the working tree before doing any of it again",
		"A tool call with no result may or may not have run, and may not show above"}
	for _, c := range []struct {
		name        string
		at          time.Time
		says, never []string
	}{
		{name: "saved at an instant", at: at,
			says:  append([]string{"That run went on after it was saved, at 2026-11-08T09:20:00Z."}, said...),
			never: []string{"checkpoint", "0001-01-01"}},
		{name: "saved at an instant read in another zone", at: at.In(time.FixedZone("UTC+3", 3*60*60)),
			says:  []string{"after it was saved, at 2026-11-08T09:20:00Z."},
			never: []string{"12:20:00", "+03:00"}},
		{name: "saved at no instant stated", at: time.Time{},
			says:  append([]string{"That run went on after it was saved. Any call"}, said...),
			never: []string{", at ", "0001-01-01", "checkpoint"}},
	} {
		text := SavedSession(c.at)
		for _, want := range c.says {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the text does not say %q:\n%s", c.name, want, text)
			}
		}
		for _, not := range c.never {
			if strings.Contains(text, not) {
				t.Errorf("%s: the text says %q:\n%s", c.name, not, text)
			}
		}
	}
}
