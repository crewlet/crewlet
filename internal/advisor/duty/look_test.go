package duty_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisor/modelpass"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// lookSummary is a look's record as these tests' log reads it.
type lookSummary struct{ spent bool }

// lookClock is the instant the log stamps a look's begin with: the newest its clock was set to.
func (l *fakeLog) lookClock() time.Time {
	if l.clock == nil {
		return start
	}
	return l.clock.Now()
}

// fakeLook is a look that answers each finding it is handed one at a time, waiting after each
// until released or until its context ends.
type fakeLook struct {
	unassigned bool
	// release lets one more answer be given, and gave says one was.
	release, gave chan struct{}
	mu            sync.Mutex
	// began is what each look was handed, by id, and when.
	began   [][]string
	at      []time.Time
	stopped bool
	// err is what each look ends with.
	err error
	// spent is what each look's record says of its tokens.
	spent bool
	// answer is what it says of a finding, nil for an answer with a cause.
	answer func(advisor.Lookable) advisor.Looked
	// does is what it does by itself before it answers, nil for nothing.
	does func(ctx context.Context, findings []advisor.Lookable, keep duty.Keep)
}

func (f *fakeLook) Assigned() bool { return !f.unassigned }

func (f *fakeLook) Look(ctx context.Context, now time.Time, findings []advisor.Lookable,
	keep duty.Keep) (any, error) {

	ids := []string{}
	for _, l := range findings {
		ids = append(ids, l.ID)
	}
	f.mu.Lock()
	f.began, f.at = append(f.began, ids), append(f.at, now)
	f.mu.Unlock()
	if f.err != nil {
		return lookSummary{spent: f.spent}, f.err
	}
	if f.does != nil {
		f.does(ctx, findings, keep)
	}
	for _, l := range findings {
		if f.release != nil {
			select {
			case <-f.release:
			case <-ctx.Done():
				f.mu.Lock()
				f.stopped = true
				f.mu.Unlock()
				return lookSummary{spent: f.spent}, ctx.Err()
			}
		}
		out := l.Unclear([]string{"the engine's errors"})
		out.Outcome, out.Cause, out.Advice = advisor.LookByHand, "The disk is full.", "Free it."
		if f.answer != nil {
			out = f.answer(l)
		}
		keep.Answered(out)
		if f.gave != nil {
			f.gave <- struct{}{}
		}
	}
	return lookSummary{spent: f.spent}, nil
}

func (f *fakeLook) wasStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

func (f *fakeLook) looks() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.began)
}

// unanswered is an open finding the rules offer no change for, opened ago before now.
func unanswered(id string, severity advisor.Severity, now time.Time, ago time.Duration) advisor.Stored {
	return advisor.Stored{ID: id, State: advisor.StateOpen, OpenedAt: now.Add(-ago), VerdictDigest: "v-" + id,
		Observation: advisor.Observation{Finding: advisor.Finding{Class: advisor.ClassEngineError, Severity: severity,
			Actor: advisor.ActorOwner, Source: advisor.SourceEvidence, Area: advisor.AreaSetup, Focus: id,
			Subject: advisor.Subject{Kind: advisor.SubjectCompany},
			Fix:     advisor.Fix{Kind: advisor.FixAskCrewlet, Options: []advisor.Option{}, Sentence: "Ask Crewlet."}}}}
}

// lookingDuty is a duty whose look is p, its rules observing what is live so nothing closes.
func lookingDuty(l *fakeLog, p *fakeLook, c *clock) *duty.Duty {
	l.clock = c
	r := &fakeReader{signature: "r1"}
	for _, s := range l.live {
		r.observed = append(r.observed, s.Observation)
	}
	d := newDuty(l, r, nil, c)
	d.Look = p
	return d
}

// A LOOK STARTS BY ITSELF AND FLIES BESIDE THE TICK: its begin is on the log before the model
// is asked, the rules run beside it, each answer is kept as it is given, under the look's own
// id, and its record says what kind of run it was and what started it. Mutations: write its
// begin at its end; run it inside the tick; keep its answers at its end.
func TestALookStartsByItselfAndFliesBesideTheTick(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("first", advisor.SeverityBlocks, start, time.Minute),
		unanswered("second", advisor.SeverityBlocks, start, 0)}}
	p := &fakeLook{release: make(chan struct{}), gave: make(chan struct{})}
	d := lookingDuty(l, p, c)
	d.Claim = func(context.Context) (bool, error) { return true, nil }
	step(t, d)
	if looks, _ := l.Looks(t.Context()); len(looks) != 1 || !looks[0].Ended.IsZero() ||
		!slices.Equal(looks[0].Findings, []string{"first", "second"}) {
		t.Fatalf("on the log as it begins: %+v, want one look into both that has not ended", looks)
	}
	p.release <- struct{}{}
	<-p.gave
	look := l.looks[0].ID
	if len(l.looked) != 1 || l.looked[0].ID != "first" || l.looked[0].Run != look || l.looked[0].Cause == "" ||
		l.looked[0].VerdictDigest != "v-first" || l.looked[0].Severity != advisor.SeverityBlocks {
		t.Fatalf("kept while it goes on: %+v, want the first finding's answer under %s", l.looked, look)
	}
	rules := len(l.runs)
	for range 60 {
		c.now = c.now.Add(duty.Tick)
		step(t, d)
	}
	if len(l.runs) != rules+1 || len(p.looks()) != 1 {
		t.Fatalf("an hour beside it: %d more runs of the rules and %d looks, want one more and the one",
			len(l.runs)-rules, len(p.looks()))
	}
	p.release <- struct{}{}
	<-p.gave
	d.WaitLook()
	got := l.runs[len(l.runs)-1]
	if len(l.looked) != 2 || got.ID != look || got.Kind != advisordomain.RunKindLook ||
		got.Trigger != duty.TriggerEvent || got.Status != duty.RunDone || len(got.Scopes) != 0 {
		t.Errorf("ended as %+v with %d answers, want the look's own record, done, and both", got, len(l.looked))
	}
}

// WHAT COMES OF AGE IS ASKED ABOUT EVERY FIVE MINUTES, and at once after a run, which may
// have opened it: a fault that blocks the company waits for no hour. Mutations: ask only
// after a run; ask only every five minutes.
func TestWhatIsToBeLookedIntoIsAskedAfterEveryRunAndEveryFiveMinutes(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityCosts, start, 0)}}
	p := &fakeLook{}
	d := lookingDuty(l, p, c)
	step(t, d)
	d.WaitLook()
	if len(p.looks()) != 0 {
		t.Fatalf("a finding just opened was looked into: %v", p.looks())
	}
	var at time.Duration
	for len(p.looks()) == 0 && at < time.Hour {
		at += duty.Tick
		c.now = start.Add(at)
		step(t, d)
		d.WaitLook()
	}
	if at < advisor.LookAfter || at >= advisor.LookAfter+duty.LookEvery {
		t.Errorf("looked into after %s, want within five minutes of its half hour", at)
	}

	// ONE THAT A RUN OPENS is looked into on the same tick.
	c2 := &clock{now: start}
	l2, p2 := &fakeLog{}, &fakeLook{}
	d2 := lookingDuty(l2, p2, c2)
	step(t, d2)
	c2.now = start.Add(duty.Tick)
	l2.live = []advisor.Stored{unanswered("g", advisor.SeverityBlocks, c2.now, 0)}
	step(t, d2)
	d2.WaitLook()
	if len(p2.looks()) != 0 {
		t.Fatalf("asked again a minute after it was asked: %v", p2.looks())
	}
	l2.requested = []duty.Request{{Run: "pressed", By: "owner"}}
	step(t, d2)
	d2.WaitLook()
	if len(p2.looks()) != 1 {
		t.Errorf("after a run: %d looks, want the one its finding is due", len(p2.looks()))
	}
}

// A HOLDER THAT LOSES THE LEASE STOPS ITS LOOK, keeping no answer and no record of it, and
// the next one closes it as interrupted before it looks into anything, as a look that failed
// and spent. Mutations: let it run on, and two nodes pay for one answer; leave its begin with
// no end, and nothing is looked into again.
func TestALookIsClosedByWhoeverHoldsTheLeaseNext(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	p := &fakeLook{release: make(chan struct{})}
	d := lookingDuty(l, p, c)
	held := true
	d.Claim = func(context.Context) (bool, error) { return held, nil }
	step(t, d)
	held = false
	step(t, d)
	if len(l.looked) != 0 || !l.looks[0].Ended.IsZero() || !p.stopped {
		t.Fatalf("after the lease was lost: kept %+v, the look %+v, stopped %t; want it stopped and nothing said",
			l.looked, l.looks[0], p.stopped)
	}

	next := &fakeLook{}
	c2 := &clock{now: start.Add(10 * time.Minute)}
	d2 := lookingDuty(l, next, c2)
	n := 0
	d2.NewID = func() string { n++; return "next-" + strconv.Itoa(n) }
	step(t, d2)
	d2.WaitLook()
	got := recordOf(l, l.looks[0].ID)
	if got == nil || got.Status != duty.RunInterrupted || got.Kind != advisordomain.RunKindLook ||
		!got.StartedAt.Shown().Equal(start) {
		t.Fatalf("the look before is recorded as %+v, want it interrupted from its begin", got)
	}
	if reason, _ := got.Model.(map[string]any)["reason"].(string); reason != duty.LookInterruptedSaid {
		t.Errorf("it says %q of why, want %q", reason, duty.LookInterruptedSaid)
	}
	if len(next.looks()) != 0 {
		t.Errorf("looked into again within the hour: %v", next.looks())
	}
	c2.now = c2.now.Add(advisor.LookRetry)
	step(t, d2)
	d2.WaitLook()
	if len(next.looks()) != 1 {
		t.Errorf("an hour on: %d looks, want the finding looked into again", len(next.looks()))
	}
}

// A HOLDER WHOSE RENEWALS FAIL FOR THE LEASE'S TTL stops its look too, and an answer given
// once the claim has run out is not written: a peer may have closed the look and begun its own.
// It is paid for, so it waits here, and is written with the look's record as it ended where
// the next claim is this holder's. Mutations: write every answer that comes, and two looks
// answer one finding; let it go, and the look is paid for again.
func TestNoAnswerIsKeptPastTheLeasesTTL(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	p := &fakeLook{release: make(chan struct{}), gave: make(chan struct{})}
	d := lookingDuty(l, p, c)
	var renew error
	d.Claim = func(context.Context) (bool, error) { return renew == nil, renew }
	step(t, d)
	c.now = start.Add(duty.LeaseTTL)
	p.release <- struct{}{}
	<-p.gave
	d.WaitLook()
	if len(l.looked) != 0 || !l.looks[0].Ended.IsZero() {
		t.Fatalf("past its TTL: kept %+v and ended %+v, want neither", l.looked, l.looks[0])
	}
	step(t, d)
	if got := recordOf(l, l.looks[0].ID); len(l.looked) != 1 || got == nil || got.Status != duty.RunDone {
		t.Errorf("with the lease claimed again: answers %+v, recorded as %+v; want its answer and its end", l.looked, got)
	}

	c2 := &clock{now: start}
	l2 := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	p2 := &fakeLook{release: make(chan struct{})}
	d2 := lookingDuty(l2, p2, c2)
	d2.Claim = func(context.Context) (bool, error) { return renew == nil, renew }
	step(t, d2)
	renew = errors.New("coord: the store is unreachable")
	c2.now = start.Add(duty.LeaseTTL)
	if err := d2.Step(t.Context()); err == nil {
		t.Fatal("a failed renewal answered no error")
	}
	if !p2.stopped {
		t.Error("its look flies on past the TTL its claim had")
	}
}

// lookRefusing is a log that takes no look's record until it has refused some.
type lookRefusing struct {
	*fakeLog
	refuse int
}

func (l *lookRefusing) RecordRun(ctx context.Context, r duty.Run) error {
	l.mu.Lock()
	refuse := r.Kind == advisordomain.RunKindLook && l.refuse > 0
	if refuse {
		l.refuse--
	}
	l.mu.Unlock()
	if refuse {
		return errors.New("statelog: no answer from the broker")
	}
	return l.fakeLog.RecordRun(ctx, r)
}

// A LOOK WHOSE RECORD THE LOG DID NOT TAKE is no look somebody left: this holder writes it on
// a later tick as it ended, and starts no other before. The log here takes nothing as the
// look ends nor when it is written again, and everything after. Mutation: close every look
// with no end, and its own is recorded as one the engine stopped during.
func TestALookThatWaitsForItsRecordIsNotClosedAsInterrupted(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	p := &fakeLook{}
	d := lookingDuty(l, p, c)
	log := &lookRefusing{fakeLog: l, refuse: 2}
	d.Log = log
	step(t, d)
	d.WaitLook()
	if log.refuse != 1 {
		t.Fatalf("premise: %d refusals left as the look ends, want one used", log.refuse)
	}
	c.now = c.now.Add(duty.Tick)
	if err := d.Step(t.Context()); err == nil {
		t.Error("a tick whose record was refused said nothing of it")
	}
	d.WaitLook()
	if got := recordOf(l, l.looks[0].ID); got != nil || len(p.looks()) != 1 {
		t.Fatalf("while its record waits: %+v recorded and %d looks, want none and the one", got, len(p.looks()))
	}
	c.now = c.now.Add(duty.Tick)
	step(t, d)
	d.WaitLook()
	if got := recordOf(l, l.looks[0].ID); got == nil || got.Status != duty.RunDone {
		t.Errorf("recorded as %+v, want it as it ended", got)
	}
}

// AN ANSWER THE LOG DID NOT SAY IT TOOK IS WRITTEN AGAIN AS IT WAS, words and all, at every
// tick until it does, as the same write, and nothing else is looked into before: its words are
// paid for, and a finding whose answer waits here reads as one with none. Mutations: keep its
// outcome alone; let it go; look into the finding again meanwhile; write it as another.
func TestAnAnswerTheLogDidNotTakeIsWrittenAgainAsItWas(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	l.keepErr = func(advisor.Looked) error { return errors.New("statelog: no answer from the broker") }
	p := &fakeLook{}
	d := lookingDuty(l, p, c)
	step(t, d)
	d.WaitLook()
	for range 2 * duty.LookEvery / duty.Tick {
		c.now = c.now.Add(duty.Tick)
		if err := d.Step(t.Context()); err == nil {
			t.Fatal("a tick whose answer was not taken said nothing of it")
		}
		d.WaitLook()
	}
	if len(l.looked) != 0 || len(p.looks()) != 1 {
		t.Fatalf("while it waits: kept %+v after %d looks, want nothing kept and the one look", l.looked, len(p.looks()))
	}
	l.keepErr = nil
	step(t, d)
	d.WaitLook()
	if len(l.looked) != 1 || l.looked[0].ID != "f" || l.looked[0].Cause != "The disk is full." ||
		l.looked[0].Advice != "Free it." || len(l.looked[0].Read) != 1 || l.looked[0].Run != l.looks[0].ID {
		t.Fatalf("kept %+v, want the answer as it was given", l.looked)
	}
	for _, at := range l.given {
		if !at.Equal(l.given[0]) {
			t.Fatalf("written as given at %v, want one instant for the one answer", l.given)
		}
	}
	tries := len(l.given)
	c.now = c.now.Add(duty.Tick)
	step(t, d)
	d.WaitLook()
	if len(l.given) != tries {
		t.Errorf("written %d times more once it was kept", len(l.given)-tries)
	}
}

// AN ANSWER THAT WAITS GOES WITH THE LEASE: the next holder may have closed the look and had
// another answer, which this one would write over. Mutation: write it once the lease is back.
func TestAnAnswerThatWaitsGoesWithTheLease(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	l.keepErr = func(advisor.Looked) error { return errors.New("statelog: no answer from the broker") }
	d := lookingDuty(l, &fakeLook{}, c)
	held := true
	d.Claim = func(context.Context) (bool, error) { return held, nil }
	step(t, d)
	d.WaitLook()
	first := l.looks[0].ID
	held = false
	step(t, d)
	held, l.keepErr = true, nil
	step(t, d)
	d.WaitLook()
	if slices.ContainsFunc(l.looked, func(k advisor.Looked) bool { return k.Run == first }) {
		t.Errorf("kept %+v, want nothing of the look the lease was lost with", l.looked)
	}
}

// A LOOK WHOSE BEGIN NOBODY CAN TELL OF NEVER RUNS, and is recorded as one that spent nothing:
// where the log did take its begin, whoever reads it next would else close it as stopped by a
// server that died, which counts as paid for. One whose begin was refused stands nowhere.
// Mutations: run it all the same; leave it to be closed; record it as spent.
func TestALookWhoseBeginNobodyCanTellOfNeverRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err      error
		recorded bool
	}{
		"nobody can tell": {errors.New("statelog: no answer from the broker"), true},
		"refused":         {fmt.Errorf("%w: a look names a finding", advisordomain.ErrInvalid), false},
	} {
		l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
		p := &fakeLook{}
		d := lookingDuty(l, p, &clock{now: start})
		d.Log = &beginLost{fakeLog: l, err: tc.err}
		if err := d.Step(t.Context()); err == nil {
			t.Errorf("%s: a tick whose look could not begin said nothing of it", name)
		}
		d.WaitLook()
		if len(p.looks()) != 0 {
			t.Errorf("%s: it ran all the same", name)
		}
		at := slices.IndexFunc(l.runs, func(r duty.Run) bool { return r.Kind == advisordomain.RunKindLook })
		if at >= 0 != tc.recorded {
			t.Fatalf("%s: runs %+v, want its record: %t", name, l.runs, tc.recorded)
		}
		if at < 0 {
			continue
		}
		model, _ := l.runs[at].Model.(map[string]any)
		if l.runs[at].Status != duty.RunFailed || model["spent"] != false || model["reason"] != duty.LookUnbegunSaid {
			t.Errorf("%s: recorded as %+v, want it failed, saying why, on nothing", name, l.runs[at])
		}
	}
}

// beginLost is a log that answers a look's begin with err.
type beginLost struct {
	*fakeLog
	err error
}

func (l *beginLost) BeginLook(context.Context, string, []string) error { return l.err }

// AN ANSWER THE LOG REFUSES KEEPS ITS OUTCOME, so the finding is not paid for again.
// Mutation: log the refusal and go on, and every look begins with it once more.
func TestAnAnswerTheLogRefusesKeepsItsOutcome(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	l.keepErr = func(k advisor.Looked) error {
		if k.Cause != "" || k.Advice != "" || len(k.Read) != 0 {
			return fmt.Errorf("%w: cause carries no control character", advisordomain.ErrInvalid)
		}
		return nil
	}
	d := lookingDuty(l, &fakeLook{}, c)
	step(t, d)
	d.WaitLook()
	if len(l.looked) != 1 || l.looked[0].Outcome != advisor.LookByHand || l.looked[0].ID != "f" {
		t.Errorf("kept %+v, want its outcome alone", l.looked)
	}
}

// WHAT A LOOK DOES BY ITSELF IS ON EVERY FINDING IT IS FOR BEFORE IT IS SENT, and then how it
// ended, under the look's own id. WHERE ONE OF THEM CANNOT TELL OF IT, nothing is sent, and
// those told by then say so. Mutations: write it once it was answered; ask one finding alone;
// answer no error where one could not be told; leave the others saying that it was sent.
func TestWhatALookDoesByItselfIsOnItsFindingsBeforeItIsSent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refused string
		want    []string
		sent    bool
	}{
		"every one of them tells of it": {"", []string{"first 1 before", "second 1 before", "first 1 200", "second 1 200"}, true},
		"the second cannot":             {"second", []string{"first 1 before", "first 1 not_sent"}, false},
	} {
		c := &clock{now: start}
		l := &fakeLog{live: []advisor.Stored{unanswered("first", advisor.SeverityBlocks, start, time.Minute),
			unanswered("second", advisor.SeverityBlocks, start, 0)}}
		l.actErr = func(f advisor.Lookable, _ advisor.Act) error {
			if f.ID == tc.refused {
				return errors.New("statelog: no answer from the broker")
			}
			return nil
		}
		sent := false
		p := &fakeLook{does: func(ctx context.Context, findings []advisor.Lookable, keep duty.Keep) {
			act := advisor.Act{N: 1, Did: "Tried the model again", Method: "POST", Path: "/llm/providers/m/retry"}
			if keep.Acted(ctx, findings, act) != nil {
				return
			}
			sent = true
			act.Status = 200
			if err := keep.Acted(ctx, findings, act); err != nil {
				t.Errorf("%s: how it ended was not kept: %v", name, err)
			}
		}}
		d := lookingDuty(l, p, c)
		step(t, d)
		d.WaitLook()
		if !slices.Equal(l.acts, tc.want) || sent != tc.sent {
			t.Errorf("%s: kept %q and sent %t, want %q and %t", name, l.acts, sent, tc.want, tc.sent)
		}
		for _, run := range l.actRuns {
			if run != l.looks[0].ID {
				t.Errorf("%s: kept under %q, want the look's own id %q", name, run, l.looks[0].ID)
			}
		}
	}
}

// A HOLDER WHOSE CLAIM RAN OUT DOES NOTHING BY ITSELF: a peer may hold the lease and be doing
// the same. HOW A REQUEST ENDED IS WRITTEN ALL THE SAME, whatever ended the look meanwhile:
// nobody else knows it. Mutations: send whatever the claim; write how it ended on the look's
// own context alone.
func TestAHolderPastItsLeaseDoesNothingByItself(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	var late error
	p := &fakeLook{does: func(ctx context.Context, findings []advisor.Lookable, keep duty.Keep) {
		act := advisor.Act{N: 1, Did: "Tried the model again"}
		if err := keep.Acted(ctx, findings, act); err != nil {
			t.Errorf("within its claim: %v", err)
		}
		c.now = start.Add(duty.LeaseTTL)
		ended, end := context.WithCancel(ctx)
		end()
		act.Status = 200
		if err := keep.Acted(ended, findings, act); err != nil {
			t.Errorf("how it ended was not kept: %v", err)
		}
		late = keep.Acted(ctx, findings, advisor.Act{N: 2, Did: "Tried the model again"})
	}}
	d := lookingDuty(l, p, c)
	d.Claim = func(context.Context) (bool, error) { return true, nil }
	step(t, d)
	d.WaitLook()
	if late == nil {
		t.Error("past its claim it may act all the same")
	}
	if want := []string{"f 1 before", "f 1 200", "f 2 not_sent"}; !slices.Equal(l.acts, want) {
		t.Errorf("kept %q, want %q", l.acts, want)
	}
}

// WHAT A LOOK SAYS IT ENDED IS CHECKED WHEN A CHANGE A PERSON APPLIED WOULD BE, by what the
// finding is: two hours on for an error, which is read from the last hour's lines. Any other
// answer is checked by nobody. Mutations: check none; check every answer; check each after a
// week.
func TestWhatALookSaysItEndedIsCheckedInItsFindingsOwnTime(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("ended", advisor.SeverityBlocks, start, time.Minute),
		unanswered("told", advisor.SeverityBlocks, start, 0)}}
	p := &fakeLook{answer: func(f advisor.Lookable) advisor.Looked {
		out := f.Unclear(nil)
		out.Outcome, out.Cause = advisor.LookByHand, "The disk is full."
		if f.ID == "ended" {
			out.Outcome, out.Fixes = advisor.LookFixed, 1
		}
		return out
	}}
	d := lookingDuty(l, p, c)
	step(t, d)
	d.WaitLook()
	if len(l.looked) != 2 {
		t.Fatalf("kept %+v, want both answers", l.looked)
	}
	var none fleettime.Deadline
	want := advisor.EffectDueOn(d.Fleet, advisor.Finding{Class: advisor.ClassEngineError, Source: advisor.SourceEvidence})
	if got := l.looked[0].EffectDueAt; got != want || got == none {
		t.Errorf("what it ended is checked at %v, want %v", got, want)
	}
	if got := l.looked[1].EffectDueAt; got != none {
		t.Errorf("what it did not end is checked at %v, want never", got)
	}
}

// NOTHING IS LOOKED INTO WITHOUT A MODEL, nor beside the investigation, which reads more
// than a look would. Mutation: leave either out.
func TestNoLookWithoutAModelOrBesideADeepRun(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	p := &fakeLook{unassigned: true}
	d := lookingDuty(l, p, c)
	step(t, d)
	d.WaitLook()
	if len(p.looks()) != 0 || len(l.looks) != 0 {
		t.Fatalf("without a model: %v", p.looks())
	}

	l2, p2 := &fakeLog{live: l.live}, &fakeLook{}
	d2 := lookingDuty(l2, p2, c)
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	d2.Deep = deep
	l2.requested = []duty.Request{{Run: "pressed", By: "owner", Kind: advisordomain.RunKindDeep}}
	step(t, d2)
	d2.WaitLook()
	if len(p2.looks()) != 0 {
		t.Fatalf("beside a deep run: %v", p2.looks())
	}
	close(deep.release)
	d2.WaitDeep()
	step(t, d2)
	d2.WaitLook()
	if len(p2.looks()) != 1 {
		t.Errorf("once it ended: %d looks, want one", len(p2.looks()))
	}
}

// A FINDING GIVEN UP IS KEPT AS UNCLEAR under the last look that tried, and no further look
// takes it. Mutation: leave it due, and it is looked into every hour for as long as it stands.
func TestAGivenUpFindingIsKeptAsUnclear(t *testing.T) {
	t.Parallel()
	c := &clock{now: start}
	l := &fakeLog{live: []advisor.Stored{unanswered("f", advisor.SeverityBlocks, start, 0)}}
	for i, id := range []string{"a", "b", "c"} {
		began := start.Add(-time.Duration(10-i) * time.Hour)
		l.looks = append(l.looks, advisor.LookRun{ID: id, Findings: []string{"f"}, Began: began,
			Ended: began.Add(time.Minute), Failed: true, Spent: true})
	}
	p := &fakeLook{}
	d := lookingDuty(l, p, c)
	step(t, d)
	d.WaitLook()
	if len(p.looks()) != 0 || len(l.looked) != 1 || l.looked[0].Outcome != advisor.LookUnclear ||
		l.looked[0].Run != "c" || l.looked[0].ID != "f" {
		t.Errorf("looked into %v and kept %+v, want it kept unclear by c and no look", p.looks(), l.looked)
	}
}

// THE LOG'S WORDS FOR A LOOK ARE THE ADVISOR'S, and what the Advisor may say of one fits what
// the log keeps: a value one side does not know would be refused after it was paid for.
// Mutation: add an outcome, or raise a bound, on one side alone.
func TestTheLogKeepsWhateverALookMaySay(t *testing.T) {
	t.Parallel()
	var ours, logs []string
	for _, o := range advisor.LookOutcomes() {
		ours = append(ours, string(o))
	}
	for _, o := range advisordomain.LookOutcomes {
		logs = append(logs, string(o))
	}
	if !slices.Equal(ours, logs) {
		t.Errorf("the Advisor's outcomes are %s, the log's %s", strings.Join(ours, ", "), strings.Join(logs, ", "))
	}
	if advisor.MaxCauseBytes > advisordomain.MaxExplanationBytes || advisor.MaxAdviceBytes > advisordomain.MaxExplanationBytes {
		t.Errorf("a cause of %d or an advice of %d bytes is past the %d the log keeps", advisor.MaxCauseBytes,
			advisor.MaxAdviceBytes, advisordomain.MaxExplanationBytes)
	}
	if modelpass.MaxActs > advisordomain.MaxActs {
		t.Errorf("one look does %d things by itself, the log keeps %d", modelpass.MaxActs, advisordomain.MaxActs)
	}
	if advisor.MaxLookedInto > advisordomain.MaxLookFindings {
		t.Errorf("one look takes %d findings, the log %d", advisor.MaxLookedInto, advisordomain.MaxLookFindings)
	}
}
