package sandboxtest

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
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

// WHOSE WORDS CAME WITH A RUN'S WORK STAYS ON IT, whoever it works for: they are what every hand-on of it goes
// by, and what its box pushes. Whom it works for stays too, and is named now where nothing but its requester, its
// ceiling or its own seat said so. A SECOND OUTSIDER'S MAKE IT NOBODY'S IN PARTICULAR, never the second one's
// alone, and an outsider's own run has theirs anyway. A CHECKOUT THAT DIDN'T KNOW YET, or a round carried on with
// one, takes them off no box. A run that can't say so answers an error: one with no row, and one that is ending.
//
// Mutations, each red: mark the run alone and not its box; have a relaunch or a checkout take whom the box pushes
// for as it was asked; make a stranger's run the seat's own; name the seat where a colleague asked.
func testWhoseWordsCameWithARunStaysOnIt(t *testing.T, s sandbox.PendingStore) {
	ctx := t.Context()
	hers, his := types.EmailConversation(uuid.New()), types.EmailConversation(uuid.New())
	if err := s.HoldWords(ctx, "nobody", hers); !errors.Is(err, sandbox.ErrRunGone) {
		t.Fatalf("words come to a run with no row: %v, want ErrRunGone", err)
	}
	apps := []iam.Grant{iam.GrantWorklet, iam.GrantGitlet}
	outsider := types.OutsiderOf(uuid.New())
	for name, tc := range map[string]struct {
		of    func(*sandbox.PendingRun)
		words []string
		want  *types.WorkingFor
	}{
		"asked by a colleague": {words: []string{hers, "", hers},
			want: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: requester, WordsOf: hers}},
		"its own": {of: func(r *sandbox.PendingRun) { r.Requester = "" }, words: []string{hers},
			want: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "swe", WordsOf: hers}},
		"a credential's": {of: func(r *sandbox.PendingRun) { r.Requester, r.RequesterLogin, r.RequesterApps = "", "token:ci", apps },
			words: []string{hers}, want: &types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci", Apps: apps, WordsOf: hers}},
		"a stranger's": {of: func(r *sandbox.PendingRun) { r.Requester, r.CeilingKind = "", authz.CeilingStranger },
			words: []string{hers}, want: &types.WorkingFor{Kind: types.WorkingForStranger, WordsOf: hers}},
		"handed on, with another one's words": {of: func(r *sandbox.PendingRun) {
			r.WorkingFor = &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder", Grants: &apps, WordsOf: his}
		}, words: []string{hers}, want: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder", Grants: &apps, WordsOf: types.WordsUntold}},
		"another outsider's own": {of: func(r *sandbox.PendingRun) { r.WorkingFor = outsider }, words: []string{hers}, want: outsider},
		"with none to add":       {of: func(r *sandbox.PendingRun) { r.Requester = "" }, words: []string{""}},
	} {
		r := run(name)
		if tc.of != nil {
			tc.of(&r)
		}
		mustLaunched(t, s, r)
		for _, of := range tc.words {
			if err := s.HoldWords(ctx, name, of); err != nil {
				t.Fatalf("%s: the words of %q: %v", name, of, err)
			}
		}
		if got := mustGet(t, s, name); !reflect.DeepEqual(got.WorkingFor, tc.want) || got.CodeWorkingFor != nil {
			t.Errorf("a run %s works for %+v by then, want %+v, and its box, which has no code, for %+v", name, got.WorkingFor,
				tc.want, got.CodeWorkingFor)
		}
	}

	web, api := runRepo("web", webID), runRepo("api", apiID)
	checkout := func(launch string, repo sandbox.RunRepo, w *types.WorkingFor) {
		t.Helper()
		g := grantOf(repo, "code@1:10", "")
		g.WorkingFor = w
		if _, outcome, err := s.GrantRepo(ctx, "coding", launch, g); err != nil || outcome != sandbox.GrantAdded {
			t.Fatalf("a checkout of %s = %q, %v, want added", repo.Repo, outcome, err)
		}
	}
	coding := run("coding")
	coding.Requester = ""
	launch := mustLaunched(t, s, coding)
	checkout(launch, web, nil)
	if err := s.HoldWords(ctx, "coding", hers); err != nil {
		t.Fatal(err)
	}
	own := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "swe", WordsOf: hers}
	pushes := func(when string) {
		t.Helper()
		if got := mustGet(t, s, "coding").CodeWorkingFor; !reflect.DeepEqual(got, own) {
			t.Errorf("%s the box pushes for %+v, want %+v", when, got, own)
		}
	}
	pushes("once the words came")
	checkout(launch, api, nil)
	pushes("after a checkout that was asked for before")
	carried := coding
	carried.Repos, carried.CodeFloor = []sandbox.RunRepo{web}, "code@1:10"
	mustBeginLaunch(t, s, carried)
	pushes("in a round carried on with whom it was before")
	launch = mustLaunched(t, s, coding)
	checkout(launch, web, nil)
	pushes("after the first checkout of a new job")

	decide(t, s, "coding", everyJob(sandbox.Fence{}, sandbox.Active))
	if err := s.HoldWords(ctx, "coding", his); !errors.Is(err, sandbox.ErrRunEnding) {
		t.Fatalf("words come to a run whose ending is decided: %v, want ErrRunEnding", err)
	}
}
