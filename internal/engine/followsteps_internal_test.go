package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// stepWrites is a follow step's store as these cases see it: every write it is
// asked for, by what it writes, refused as refuse says for that write's
// attempt.
type stepWrites struct {
	refuse   func(what string, attempt int) error
	attempts map[string]int
	landed   []string
}

func newStepWrites(refuse func(what string, attempt int) error) *stepWrites {
	return &stepWrites{refuse: refuse, attempts: map[string]int{}}
}

func (w *stepWrites) send(what string) error {
	w.attempts[what]++
	if err := w.refuse(what, w.attempts[what]); err != nil {
		return err
	}
	w.landed = append(w.landed, what)
	return nil
}

type stepTracker struct{ *stepWrites }

func (s stepTracker) ApplyRoster(context.Context, time.Time, map[string]string) (bool, error) {
	err := s.send("roster")
	return err == nil, err
}

func (s stepTracker) ApplyChart(_ context.Context, _ time.Time, chart []worklet.ChartProject) (
	[]string, error) {

	if err := s.send("projects"); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(chart))
	for _, p := range chart {
		keys = append(keys, p.Key)
	}
	return keys, nil
}

type stepPages struct{ *stepWrites }

func (s stepPages) EnsureContainer(_ context.Context, _ time.Time, key, _, _ string) (
	doclet.Container, bool, error) {

	err := s.send(key)
	return doclet.Container{Key: key}, err == nil, err
}

type stepAutoJoin struct{ *stepWrites }

func (stepAutoJoin) AutoJoinRooms(context.Context) ([]string, error) {
	return []string{"general"}, nil
}

func (s stepAutoJoin) AutoJoin(_ context.Context, _ chatlet.Actor, channelID string,
	seats []string) (chatlet.Written, []string, error) {

	if err := s.send(channelID); err != nil {
		return chatlet.Written{}, nil, err
	}
	return chatlet.Written{}, seats, nil
}

// storeStep is one follow step over a store these cases refuse, and what it
// writes.
type storeStep struct {
	name   string
	run    func(ctx context.Context, writes *stepWrites, run *followRun)
	writes []string
}

// storeSteps is every follow step that writes to a state log through a seam
// these cases can refuse, but the unit rooms, whose own cases are in
// followpending_internal_test.go, and the founder seed, which writes a real
// directory ([TestAFounderSeedRefusedForNowIsIssuedOnItsNextRun]).
func storeSteps() []storeStep {
	chart := &org.Organization{Name: "acme", Units: []*org.Unit{{Name: "engineering",
		Project: "eng", Roles: []*org.Role{{Name: "dana", Kind: org.KindAgent}}}}}
	chart.Normalize()
	c := &Company{Config: &config.Company{}, Org: chart, ActivatedAt: chartAt}
	var containers []string
	for _, want := range chartContainers(c) {
		containers = append(containers, want.Key)
	}
	return []storeStep{
		{"the tracker's roster and projects", func(ctx context.Context, w *stepWrites, run *followRun) {
			applyCompanyChart(ctx, stepTracker{w}, run, c)
		}, []string{"roster", "projects"}},
		{"the knowledge containers", func(ctx context.Context, w *stepWrites, run *followRun) {
			applyCompanyContainers(ctx, stepPages{w}, run, c)
		}, containers},
		{"the auto-join rooms", func(ctx context.Context, w *stepWrites, run *followRun) {
			applyAutoJoin(ctx, stepAutoJoin{w}, run, []string{"dana"})
		}, []string{"general"}},
	}
}

// EVERY FOLLOW STEP'S WRITE REFUSED FOR NOW LANDS ON THE NEXT TICK, for the
// unit rooms' reason ([TestAUnitRoomWriteRefusedForNowLandsOnTheNextTick]): a
// broker stall refuses every write on every log at once, and the next apply or
// restart, which may be days away, was all that wrote them again. One write
// refused at a time, since the step runs again whole: a write that kept its
// refusal from the run would land beside another's.
//
// Mutation: let any one write keep its refusal from the step's run, and its
// case goes red.
func TestEveryFollowStepsWriteRefusedForNowLandsOnTheNextTick(t *testing.T) {
	t.Parallel()
	for _, step := range storeSteps() {
		for _, refused := range step.writes {
			t.Run(step.name+"/"+refused, func(t *testing.T) {
				t.Parallel()
				onlyIt := func(what string, attempt int) error {
					if what != refused {
						return nil
					}
					return firstRefused(attempt)
				}
				followsAfterOneRefusal(t, step, onlyIt)
			})
		}
	}
}

// followsAfterOneRefusal runs step through the pending set with its writes
// refused as refuse says, and holds that every write landed on the next tick.
func followsAfterOneRefusal(t *testing.T, step storeStep,
	refuse func(what string, attempt int) error) {

	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		e, _ := followEngine(t)
		writes := newStepWrites(refuse)
		e.followStep(t.Context(), "step", nil,
			func(ctx context.Context, run *followRun) { step.run(ctx, writes, run) })
		if len(e.followPending) != 1 {
			t.Fatalf("%d step(s) pending after a refusal for now, want 1",
				len(e.followPending))
		}
		followTick(t.Context(), e)
		for _, want := range step.writes {
			if !slices.Contains(writes.landed, want) {
				t.Errorf("%s has not landed after a tick (landed: %v)", want, writes.landed)
			}
		}
		if len(e.followPending) != 0 {
			t.Errorf("%d step(s) still pending once every write landed",
				len(e.followPending))
		}
	})
}

// A FOLLOW STEP REFUSED FOR GOOD IS NOT RUN AGAIN: its step logs it, as
// before, and the next apply or restart writes it.
//
// Mutation: keep a step pending on any refusal, and this goes red.
func TestAFollowStepRefusedForGoodIsNotPending(t *testing.T) {
	t.Parallel()
	full := fmt.Errorf("store: %w", &statelog.Unavailable{Reason: statelog.ReasonLogFull})
	for _, step := range storeSteps() {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e, _ := followEngine(t)
				writes := newStepWrites(func(string, int) error { return full })
				e.followStep(t.Context(), "step", nil,
					func(ctx context.Context, run *followRun) { step.run(ctx, writes, run) })
				followTick(t.Context(), e)
				for _, want := range step.writes {
					if n := writes.attempts[want]; n != 1 {
						t.Errorf("%s was sent %d times on a full log, want once", want, n)
					}
				}
			})
		})
	}
}

// A JOINED FAILURE HOLDING A REFUSAL FOR NOW KEEPS THE STEP PENDING, and is
// still logged when another failure in it is for good: the tracker joins every
// project's failure, and neither kind may decide for the other.
//
// Mutation: find the refusal with errors.As, which stops at the first, or
// skip the log on any refusal for now in it, and this goes red.
func TestAJoinedFailureHoldingARefusalForNowKeepsTheStepPending(t *testing.T) {
	t.Parallel()
	full := &statelog.Unavailable{Reason: statelog.ReasonLogFull}
	for _, tc := range []struct {
		name          string
		err           error
		pending, only bool
	}{
		{"a refusal for good, then one for now", errors.Join(
			fmt.Errorf("project ENG: %w", full), fmt.Errorf("project OPS: %w", errUsageUnknown)),
			true, false},
		{"refusals for now only", errors.Join(errUsageUnknown, errUsageUnknown), true, true},
		{"refusals for good only", errors.Join(full, full), false, false},
		{"a refusal for good wrapping one for now",
			&statelog.Unavailable{Reason: statelog.ReasonLogFull, Cause: errUsageUnknown},
			false, false},
		{"no error", nil, false, false},
	} {
		if got := refusalForNow(tc.err) != nil; got != tc.pending {
			t.Errorf("%s: a refusal for now found=%v, want %v", tc.name, got, tc.pending)
		}
		if got := refusedForNow(tc.err); got != tc.only {
			t.Errorf("%s: every failure for now=%v, want %v", tc.name, got, tc.only)
		}
	}

	synctest.Test(t, func(t *testing.T) {
		e, _ := followEngine(t)
		writes := newStepWrites(func(_ string, attempt int) error {
			if attempt == 1 {
				return errors.Join(full, errUsageUnknown)
			}
			return nil
		})
		c := &Company{Config: &config.Company{}, Org: &org.Organization{Name: "acme"},
			ActivatedAt: chartAt}
		c.Org.Units = []*org.Unit{{Name: "engineering", Project: "eng"}}
		c.Org.Normalize()
		e.followStep(t.Context(), "tracker_projects", nil,
			func(ctx context.Context, run *followRun) {
				applyCompanyChart(ctx, stepTracker{writes}, run, c)
			})
		followTick(t.Context(), e)
		if n := writes.attempts["projects"]; n != 2 {
			t.Errorf("the projects were sent %d times, want twice", n)
		}
	})
}

// stepInvites is the directory's writer with each write refused as writes says
// before it reaches the directory (only the withdrawals, with cancelsOnly),
// and what the directory last answered each invitation.
type stepInvites struct {
	invites invitationWriter
	*stepWrites
	cancelsOnly bool
	answered    map[string]error
}

func (s stepInvites) Invite(ctx context.Context, in iamdomain.InviteMint) (
	iamdomain.InviteIssued, error) {

	if !s.cancelsOnly {
		if err := s.send("invite " + in.OpID); err != nil {
			return iamdomain.InviteIssued{}, err
		}
	}
	issued, err := s.invites.Invite(ctx, in)
	s.answered[in.OpID] = err
	return issued, err
}

func (s stepInvites) CancelInvitation(ctx context.Context, id, opID, reason string) (
	statelog.Result, error) {

	if err := s.send("cancel " + id); err != nil {
		return statelog.Result{}, err
	}
	return s.invites.CancelInvitation(ctx, id, opID, reason)
}

// A FOUNDER SEED REFUSED FOR NOW IS ISSUED ON ITS NEXT RUN, and a rotated
// seed's withdrawal likewise, against a real directory: on a company nobody
// has joined, the next apply is whenever somebody edits a company nobody can
// sign in to. A run is the whole step again, so the new seed's invitation, which
// landed beside its refused withdrawal, is sent again under its id and finds
// its own.
// No clock: when a run comes is the pending set's, whose cases run on a
// bubble's.
//
// Mutation: let the seed's writes keep their refusal from the run, and this
// goes red.
func TestAFounderSeedRefusedForNowIsIssuedOnItsNextRun(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	writer := e.IAMWriter()
	writes := newStepWrites(func(_ string, attempt int) error { return firstRefused(attempt) })
	invites := stepInvites{invites: writer, stepWrites: writes, answered: map[string]error{}}
	runTwice := func(seed config.FounderSeed) {
		run := &followRun{}
		e.issueFounderSeed(t.Context(), e.Company(), seed, invites, writer.Now, e.FleetTime(), run)
		if run.refused == nil {
			t.Fatalf("the first run noted no refusal for now (%v)", writes.attempts)
		}
		run.refused = nil
		e.issueFounderSeed(t.Context(), e.Company(), seed, invites, writer.Now, e.FleetTime(), run)
		if run.refused != nil {
			t.Errorf("the second run was refused for now: %v", run.refused)
		}
	}

	first := aSeedOn(t, founderSeat, time.Now())
	runTwice(first)
	if _, ok := openInvitations(t, e)[first.InvitationID]; !ok {
		t.Fatal("the seed's invitation is not open after its second run")
	}

	second := aSeedOn(t, colleagueSeat, time.Now())
	invites.cancelsOnly = true
	runTwice(second)
	n, err := writes.attempts["cancel "+first.InvitationID], invites.answered[second.InvitationID]
	if n != 2 || err != nil {
		t.Errorf("the withdrawal was sent %d times and the new invitation's second "+
			"send answered %v, want twice and its own", n, err)
	}
	open := openInvitations(t, e)
	if _, ok := open[first.InvitationID]; ok {
		t.Error("the rotated seed's invitation is still open after a second run")
	}
	if _, ok := open[second.InvitationID]; !ok {
		t.Error("the new seed's invitation is not open after a second run")
	}
}

// FOLLOWCOMPANY'S FIVE STORE WRITES ARE RETRIED, in its order, and the
// repositories' reconcile, which keeps a backoff of its own, is not: a step
// left out of the pending set waits for the next apply after a stall, and one
// moved changes what a released inbox finds written.
//
// Mutation: flip any step's retried, or move one, and this goes red.
func TestFollowCompanyRetriesItsFiveStoreWritesInOrder(t *testing.T) {
	t.Parallel()
	var names, retried, reports []string
	for _, w := range (&Engine{}).followWrites(&Company{}) {
		names = append(names, w.name)
		if w.retried {
			retried = append(retried, w.name)
		}
		if w.report != "" {
			reports = append(reports, w.report)
		}
	}
	for _, tc := range []struct {
		what      string
		got, want []string
	}{
		{"the steps", names, []string{"tracker_projects", "knowledge_containers",
			"unit_rooms", "auto_join_rooms", "code_repos", "founder_seed"}},
		{"the retried steps", retried, []string{"tracker_projects", "knowledge_containers",
			"unit_rooms", "auto_join_rooms", "founder_seed"}},
		{"what the apply records", reports, []string{"tracker_projects",
			"knowledge_containers", "chat_rooms", "code_repos", "founder_seed"}},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s are %v, want %v", tc.what, tc.got, tc.want)
		}
	}
}

// A RETRIED WRITE GOES THROUGH THE PENDING SET AND NO OTHER DOES, whatever the
// table holds ([TestFollowCompanyRetriesItsFiveStoreWritesInOrder]).
//
// Mutation: run a retried write directly, or every write through the set,
// and this goes red.
func TestOnlyARetriedFollowWriteIsKeptPending(t *testing.T) {
	t.Parallel()
	e, _ := followEngine(t)
	refused := func(_ context.Context, run *followRun) { _ = run.note(errUsageUnknown) }
	reported := e.runFollowWrites(t.Context(), []followWrite{
		{"a", "a", true, refused}, {"b", "", false, refused}, {"c", "bc", true, refused},
	}, nil)
	var pending []string
	for _, p := range e.followPending {
		pending = append(pending, p.name)
	}
	if !slices.Equal(pending, []string{"a", "c"}) || !slices.Equal(reported, []string{"a", "bc"}) {
		t.Errorf("pending %v, reported %v; want a and c pending, a and bc reported",
			pending, reported)
	}
}
