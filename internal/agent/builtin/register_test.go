package builtin_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE DELIVERY SURFACE AND THE FEED SOURCE ARE ONE VOCABULARY, and nothing
// but this holds them together.
//
// The gate compares a delivery's declared surface against the
// NotificationSource an inbound wake carried, and the native feeds publish
// under [worklet.Source], [doclet.Source] and [types.EmailSource], where the
// end of an email is a word to whoever wrote it too. Any other spelling makes every
// native obligation unreachable, and the check silently falls back to "any
// delivery counts".
func TestTheNativeWritesDeliverToTheirOwnFeedSource(t *testing.T) {
	t.Parallel()
	trk := newFakeTracker()
	kb := newFakeKB()
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{
		Work: builtin.WorkDeps{Reader: trk, Writer: trk.as, Merges: trk.merges, Moves: trk.moves,
			Watches: newFakeWatcher().as, Fleet: watchFleet()},
		Pages: builtin.PageDeps{Reader: kb, Writer: kb},
		Email: emailDepsOver(&mails{}), Emails: emailPastOver(&heldRows{}),
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	deliveries := reg.Deliveries()
	for _, c := range []struct {
		names []string
		want  string
	}{
		{builtin.WorkWrites(), worklet.Source},
		{builtin.PageWrites(), doclet.Source},
		{[]string{builtin.SendEmailTool, builtin.CloseEmailTool}, types.EmailSource},
	} {
		for _, name := range c.names {
			if got := deliveries[name]; got != c.want {
				t.Errorf("%s delivers to %q, want the feed's own source %q — a "+
					"second spelling makes the obligation unreachable and the gate "+
					"falls back to any delivery at all", name, got, c.want)
			}
		}
	}
}
