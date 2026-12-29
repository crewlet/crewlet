package sandboxtest

import (
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT A RUN HOLDS OF ITS AGENT'S EMAILS ONLY GROWS, by whoever says it: its launch, a relaunch with
// more or with none, and two tools at once. A run that can't say so gets no email: one with no row, and
// one whose ending is decided, answer an error and never that it is said.
//
// Mutation: write the mark blind, take a relaunch's in place of the row's, or answer a run that is gone
// with no error.
func testWhatARunHoldsOfEmailsOnlyGrows(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	one := executorkeep.EmailOf("email:" + uuid.NewString())
	if got, err := s.HoldEmails(ctx, "nobody", one); !errors.Is(err, sandbox.ErrRunGone) {
		t.Fatalf("a run with no row holds %q, %v, want ErrRunGone", got, err)
	}
	mustLaunched(t, s, run("plain"))
	if got, err := s.HoldEmails(ctx, "plain", executorkeep.EmailNone); err != nil || got != executorkeep.EmailNone {
		t.Fatalf("a run that got none holds %q, %v", got, err)
	}
	begun := run("t1")
	begun.Emails = one
	mustLaunched(t, s, begun)
	if got, err := s.HoldEmails(ctx, "t1", executorkeep.EmailNone); err != nil || got != one {
		t.Fatalf("a run that began with one conversation holds %q, %v, want %q", got, err, one)
	}
	relaunched := run("t1")
	mustLaunched(t, s, relaunched)
	if got := mustGet(t, s, "t1").Emails; got != one {
		t.Fatalf("relaunched with none the run holds %q, want what it had", got)
	}
	var wg sync.WaitGroup
	for _, more := range []executorkeep.EmailHeld{executorkeep.EmailOfSite, executorkeep.EmailOfMany, one} {
		wg.Go(func() {
			if _, err := s.HoldEmails(ctx, "t1", more); err != nil {
				t.Errorf("to hold %q: %v", more, err)
			}
		})
	}
	wg.Wait()
	if got := mustGet(t, s, "t1").Emails; got != executorkeep.EmailOfSite {
		t.Fatalf("the row says that the run holds %q, want what a site sent", got)
	}
	decide(t, s, "t1", everyJob(sandbox.Fence{}, sandbox.Active))
	if got, err := s.HoldEmails(ctx, "t1", one); !errors.Is(err, sandbox.ErrRunEnding) {
		t.Fatalf("a run whose ending is decided holds %q, %v, want ErrRunEnding", got, err)
	}
}
