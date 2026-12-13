package sandbox

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// A REASON IS REDACTED WHOLE, THEN CUT: every reason and diagnostic a run's
// record carries answers exactly what cutting the whole text's redaction
// answers, with a credential straddling the cut, and past the length up to
// which a redaction reads its text whole (32 MiB), where it reads it as a
// stream.
//
// Mutation: cut a reason or a diagnostic before redacting it, and the
// credential's remnant is carried where the whole's marker stands.
func TestAReasonIsRedactedWholeThenCut(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("c", 36)
	reason := func(bound int) func(string) string {
		return func(redacted string) string { return textcut.Within(redacted, bound) }
	}
	sites := []struct {
		name  string
		bound int
		got   func(string) string
		want  func(redacted string) string
	}{
		{"BoundFellBack", MaxFellBackBytes, BoundFellBack, reason(MaxFellBackBytes)},
		{"stampReason", executorkeep.UnkeptReasonMaxBytes, stampReason, reason(executorkeep.UnkeptReasonMaxBytes)},
		{"PushedUnread", events.MaxDiagnosticBytes, func(s string) string {
			return fitText(Result{PushedUnread: s}).PushedUnread
		}, events.Diagnostic},
		{"Unopened", events.MaxDiagnosticBytes, func(s string) string {
			return fitOpened([]OpenedChange{{Unopened: s}})[0].Unopened
		}, events.Diagnostic},
	}
	// words is n bytes of a sentence, ending on a space.
	words := func(n int) string { return strings.Repeat("the run broke ", n/14+1)[:n-1] + " " }
	for _, site := range sites {
		for _, at := range []int{site.bound - len(secret), site.bound - len(secret)/2, site.bound - 1, site.bound,
			site.bound + 1} {
			text := words(at) + secret + " and then " + words(3*site.bound)
			if got, want := site.got(text), site.want(redact.Secrets(text)); got != want {
				t.Errorf("%s, a credential at byte %d: got %q, want %q", site.name, at,
					got[max(0, len(got)-120):], want[max(0, len(want)-120):])
			}
		}
	}
	// PAST 32 MiB, a credential at each bound's cut and the rest after it,
	// through the two rules every site above is one of (a reason's cut and a
	// diagnostic's clip); each read of the text costs seconds under -race.
	head := words(MaxFellBackBytes-len(secret)/2) + secret + " "
	head += words(events.MaxDiagnosticBytes-len(secret)/2-len(head)) + secret + " "
	text := head + words(33<<20)
	redacted := redact.Secrets(text)
	for _, site := range []int{0, 3} {
		site := sites[site]
		if got, want := site.got(text), site.want(redacted); got != want {
			t.Errorf("%s, a %d-byte text: got %q, want %q", site.name, len(text), got[max(0, len(got)-120):],
				want[max(0, len(want)-120):])
		}
	}
}
