package sandboxtest

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHAT A RUN HOLDS OF ITS AGENT'S EMAILS ONLY GROWS, by whoever says it: its launch, a relaunch with
// more or with none, two tools at once, and a wake that joins it, WITH THE VERY WRITE that files the wake,
// and none that the record refuses. A run that can't say so gets no email: one with no row, and one whose
// ending is decided, answer an error and never that it is said.
//
// Mutation: write the mark blind, take a relaunch's in place of the row's, leave a filed wake's out where it
// opens an item or where it joins one, or answer a run that is gone with no error.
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
	job := mustLaunched(t, s, run("joined"))
	other := executorkeep.EmailOf("email:" + uuid.NewString())
	for i, step := range []struct{ brings, holds executorkeep.EmailHeld }{{holds: executorkeep.EmailNone}, {one, one}, {other, executorkeep.EmailOfMany}} {
		if _, err := s.FileWake(ctx, "joined", sandbox.WakeFiling{Launch: job, Emails: step.brings,
			Wake: sealedWake(fmt.Sprintf("w-%d", i), 64)}); err != nil {
			t.Fatal(err)
		}
		if got := mustGet(t, s, "joined").Emails; got != step.holds {
			t.Fatalf("after wake %d, which brings %q, the run holds %q, want %q", i, step.brings, got, step.holds)
		}
	}
	if _, err := s.FileWake(ctx, "joined", sandbox.WakeFiling{Launch: "another job", Emails: executorkeep.EmailOfSite,
		Wake: sealedWake("w-late", 64)}); !errors.Is(err, sandbox.ErrWakeClosed) {
		t.Fatalf("a wake for a job that is gone answers %v", err)
	}
	if got := mustGet(t, s, "joined").Emails; got != executorkeep.EmailOfMany {
		t.Fatalf("after a wake that it never took the run holds %q", got)
	}
	decide(t, s, "t1", everyJob(sandbox.Fence{}, sandbox.Active))
	if got, err := s.HoldEmails(ctx, "t1", one); !errors.Is(err, sandbox.ErrRunEnding) {
		t.Fatalf("a run whose ending is decided holds %q, %v, want ErrRunEnding", got, err)
	}
}
