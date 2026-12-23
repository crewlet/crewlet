package duty_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// tuesday is a day's pass's hour, on a day that owes no weekly report.
var tuesday = time.Date(2030, 1, 8, duty.ModelPassHour, 0, 0, 0, time.UTC)

// paidModel answers each daily pass, its nth, with how, and each summary with its number.
type paidModel struct {
	how       func(n int) (duty.ModelRun, error)
	at        []time.Time
	summaries int
}

func (*paidModel) Assigned() bool { return true }

func (m *paidModel) Run(_ context.Context, now time.Time, _, _ []advisor.Stored) (duty.ModelRun, error) {
	m.at = append(m.at, now)
	return m.how(len(m.at))
}

func (m *paidModel) Summarize(context.Context, time.Time, advisor.Report) (*string, error) {
	m.summaries++
	said := fmt.Sprintf("Summary %d.", m.summaries)
	return &said, nil
}

// paidDeep is an investigation that ends at once, with run.
type paidDeep struct {
	run  duty.ModelRun
	runs int
}

func (*paidDeep) Assigned() bool { return true }

func (d *paidDeep) Deep(context.Context, time.Time, []advisor.Stored, []advisor.Stored,
	duty.DeepIO) (duty.ModelRun, error) {
	d.runs++
	return d.run, nil
}

// seen is a finding of a model's about seat, observed.
func seen(seat string) advisor.Observation {
	return advisor.Observe(advisor.Finding{Class: advisor.ClassModel, Source: advisor.SourceModel,
		Severity: advisor.SeverityCosts, Title: seat + " waits.", Subject: advisor.Subject{Kind: advisor.SubjectSeat, Seat: seat},
		Fix: advisor.Fix{Kind: advisor.FixNone}}, advisor.Span{From: tuesday.Add(-advisor.Window), To: tuesday}, "")
}

// concluded is a model that read the company and found each of seats waiting.
func concluded(seats ...string) duty.ModelRun {
	run := duty.ModelRun{Concluded: true, Summary: map[string]any{"status": "done"}}
	for _, s := range seats {
		run.Observations = append(run.Observations, seen(s))
	}
	return run
}

// Each thing a fickleLog may not answer.
const (
	readFindings = "read the findings"
	writeFinding = "write a finding"
	writeWords   = "write an explanation"
	writeRun     = "write a run"
	writeReport  = "write a report"
)

var errAway = errors.New("statelog: no answer from the broker")

// fickleLog is the advisor log with its findings kept as they are written, which answers
// nothing of what it is away for.
type fickleLog struct {
	*fakeLog
	guard sync.Mutex
	away  string
	// loses is whether the next finding written lands and is never answered for.
	loses bool
	// findings is how many steps of findings the log held as each run was recorded.
	findings []int
}

// goes sets what the log is away for, "" for nothing.
func (l *fickleLog) goes(away string) {
	l.guard.Lock()
	defer l.guard.Unlock()
	l.away = away
}

func (l *fickleLog) gone(what string) bool {
	l.guard.Lock()
	defer l.guard.Unlock()
	return l.away == what
}

func (l *fickleLog) Live(ctx context.Context) ([]advisor.Stored, error) {
	if l.gone(readFindings) {
		return nil, errAway
	}
	return l.fakeLog.Live(ctx)
}

func (l *fickleLog) Record(_ context.Context, t advisor.Transition, _ time.Time) error {
	if l.gone(writeFinding) {
		return errAway
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recorded = append(l.recorded, t)
	switch t.Step {
	case advisor.StepOpen:
		body, err := json.Marshal(t.Observed)
		if err != nil {
			return err
		}
		l.live = append(l.live, advisor.Stored{ID: t.Observed.Key(), State: advisor.StateOpen, Observation: *t.Observed,
			Body: body})
	case advisor.StepClose:
		l.live = slices.DeleteFunc(l.live, func(s advisor.Stored) bool { return s.ID == t.Stored.ID })
	}
	if l.loses {
		l.loses = false
		return errAway
	}
	return nil
}

func (l *fickleLog) Explain(ctx context.Context, e advisor.Explained) error {
	if l.gone(writeWords) {
		return errAway
	}
	return l.fakeLog.Explain(ctx, e)
}

func (l *fickleLog) RecordRun(ctx context.Context, r duty.Run) error {
	if l.gone(writeRun) {
		return errAway
	}
	l.mu.Lock()
	l.findings = append(l.findings, len(l.recorded))
	l.mu.Unlock()
	return l.fakeLog.RecordRun(ctx, r)
}

func (l *fickleLog) WriteReport(ctx context.Context, r advisor.Report) error {
	if l.gone(writeReport) {
		return errAway
	}
	return l.fakeLog.WriteReport(ctx, r)
}

// seats is the seat of each finding l holds open.
func (l *fickleLog) seats() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.live {
		out = append(out, s.Observation.Finding.Subject.Seat)
	}
	slices.Sort(out)
	return out
}

// THE DAY'S PASS IS MADE ONCE, WHATEVER CAME OF IT: one that reached its ceiling, or whose
// model declined, would come to the same a minute later at the same cost, so the day is done
// with, for this holder and the next. Mutation: go by what a pass concluded alone, and it runs
// at every tick until one concludes.
func TestTheDaysPassIsMadeOnceWhateverCameOfIt(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]duty.ModelRun{
		"it concluded":           concluded(),
		"it reached its ceiling": {Summary: map[string]any{"status": string(advisor.PassCeiling)}},
		"its model declined":     {Summary: map[string]any{"status": string(advisor.PassDeclined)}},
	} {
		l, c := &fakeLog{}, &clock{now: tuesday}
		m := &paidModel{how: func(int) (duty.ModelRun, error) { return run, nil }}
		d := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
		d.Model = m
		for range 120 {
			step(t, d)
			c.now = c.now.Add(duty.Tick)
		}
		next := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
		next.Model = m
		step(t, next)
		if len(m.at) != 1 {
			t.Errorf("%s: %d passes in two hours, want the day's one", name, len(m.at))
		}
		c.now = tuesday.AddDate(0, 0, 1)
		step(t, next)
		if len(m.at) != 2 {
			t.Errorf("%s: %d passes by the next day's hour, want that day's too", name, len(m.at))
		}
	}
}

// A PASS THAT FAILS IS TRIED AGAIN THE MORE RARELY THE LONGER THAT LASTS: after an hour, and
// from then on after as long as the day has gone without one, so a model that is away all day
// is asked six times, and one that is back is asked no more. Mutations: ask at every tick;
// every hour; never again.
func TestAPassThatFailsIsTriedAgainMoreAndMoreRarely(t *testing.T) {
	t.Parallel()
	failed := duty.ModelRun{Failed: true, Summary: map[string]any{"status": string(advisor.PassFailed)}}
	for name, tc := range map[string]struct {
		how  func(n int) (duty.ModelRun, error)
		want []int
	}{
		"a model that never answers": {func(int) (duty.ModelRun, error) { return failed, nil }, []int{6, 7, 8, 10, 14, 22}},
		"one that cannot start": {func(int) (duty.ModelRun, error) { return failed, errors.New("no login") },
			[]int{6, 7, 8, 10, 14, 22}},
		"one that is back by its second": {func(n int) (duty.ModelRun, error) {
			if n == 1 {
				return failed, nil
			}
			return concluded(), nil
		}, []int{6, 7}},
	} {
		c, m := &clock{now: tuesday}, &paidModel{how: tc.how}
		d := newDuty(&fakeLog{}, &fakeReader{signature: "r1"}, nil, c)
		d.Model = m
		for c.now.Before(tuesday.AddDate(0, 0, 1)) { //fixedwait:stated the instants the test's clock is set to
			step(t, d)
			c.now = c.now.Add(10 * duty.Tick)
		}
		var hours []int
		for _, at := range m.at {
			hours = append(hours, at.Hour())
			if at.Minute() != 0 {
				t.Errorf("%s: asked at %s, want on the hour", name, at.Format(time.TimeOnly))
			}
		}
		if !slices.Equal(hours, tc.want) {
			t.Errorf("%s: asked at %v o'clock, want %v", name, hours, tc.want)
		}
	}
}

// A PRESS MAKES A PASS THE DAY STILL OWES AT ONCE, without the wait a failed one leaves, and
// none where the day's is over. Mutations: hold a press to the wait; make one at every press.
func TestAPressMakesThePassTheDayStillOwes(t *testing.T) {
	t.Parallel()
	l, c := &fakeLog{}, &clock{now: tuesday}
	m := &paidModel{how: func(n int) (duty.ModelRun, error) {
		return duty.ModelRun{Failed: n == 1, Summary: map[string]any{"status": "ceiling"}}, nil
	}}
	d := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
	d.Model = m
	step(t, d)
	for press := range 2 {
		c.now = c.now.Add(10 * duty.Tick)
		l.requested = []duty.Request{{Run: fmt.Sprintf("press-%d", press), By: "owner", Kind: advisordomain.RunKindDeep}}
		step(t, d)
	}
	if want := []time.Time{tuesday, tuesday.Add(10 * duty.Tick)}; !slices.EqualFunc(m.at, want, time.Time.Equal) {
		t.Errorf("passes made at %v, want %v", m.at, want)
	}
}

// WHAT A MODEL FOUND IS PAID FOR ONCE AND WRITTEN ONCE, whichever of its reads or writes the
// log does not answer as the run ends: the run waits here with what it found, which is written
// when the log is back, before its record, whose count holds every step. Nothing is made again
// meanwhile, by a tick or a press. Mutations: drop what was found where the findings cannot be
// read; write the record first; write a step that landed unanswered a second time; make the
// pass again while its record waits.
func TestWhatAModelFoundIsWrittenOnceTheLogAnswers(t *testing.T) {
	t.Parallel()
	explained := advisor.Explained{ID: "f", Key: "k", VerdictDigest: "v", Text: "It waits."}
	for name, tc := range map[string]struct {
		away  string
		loses bool
	}{
		"it cannot read the findings":        {away: readFindings},
		"it cannot write a finding":          {away: writeFinding},
		"it cannot write an explanation":     {away: writeWords},
		"it cannot write the run":            {away: writeRun},
		"a finding lands and nobody says so": {loses: true},
	} {
		for _, deep := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, deep %t", name, deep), func(t *testing.T) {
				t.Parallel()
				c := &clock{now: tuesday}
				l := &fickleLog{fakeLog: &fakeLog{}, loses: tc.loses}
				d := newDuty(l.fakeLog, &fakeReader{signature: "r1"}, nil, c)
				d.Log = l
				found := concluded("dev", "qa")
				found.Explained = []advisor.Explained{explained}
				m, inquiry := &paidModel{}, &paidDeep{run: found}
				m.how = func(int) (duty.ModelRun, error) {
					// THE LOG GOES AWAY while the model reads, so its run has begun.
					l.goes(tc.away)
					return found, nil
				}
				made := func() int { return len(m.at) }
				d.Model = m
				if deep {
					made = func() int { return inquiry.runs }
					d.Model, d.Deep = nil, &awayDeep{paidDeep: inquiry, before: func() { l.goes(tc.away) }}
				}
				_ = d.Step(t.Context())
				d.WaitDeep()
				for range 3 {
					c.now = c.now.Add(duty.Tick)
					_ = d.Step(t.Context())
					d.WaitDeep()
				}
				if made() != 1 {
					t.Fatalf("with the log away it was made %d times, want once", made())
				}
				l.goes("")
				for range 3 {
					c.now = c.now.Add(duty.Tick)
					step(t, d)
					d.WaitDeep()
				}
				if made() != 1 || !slices.Equal(l.seats(), []string{"dev", "qa"}) {
					t.Fatalf("made %d times, holding findings about %v; want once, about dev and qa", made(), l.seats())
				}
				opened, at := 0, -1
				for i, r := range l.runs {
					if n := r.Count(advisor.StepOpen); n > 0 {
						opened, at = n, i
					}
				}
				if at < 0 || opened != 2 || l.findings[at] < 2 || len(l.recorded) != 2 {
					t.Errorf("runs %+v recorded over %v findings, steps %d; want one that says it opened both, after both",
						l.runs, l.findings, len(l.recorded))
				}
				if !deep && (len(l.explained) != 1 || l.explained[0] != explained) {
					t.Errorf("explanations %+v, want the pass's, once", l.explained)
				}
			})
		}
	}
}

// awayDeep is an investigation that tells before it ends.
type awayDeep struct {
	*paidDeep
	before func()
}

func (d *awayDeep) Deep(ctx context.Context, now time.Time, dismissed, live []advisor.Stored,
	io duty.DeepIO) (duty.ModelRun, error) {
	d.before()
	return d.paidDeep.Deep(ctx, now, dismissed, live, io)
}

// AN OLDER READING NEVER REPLACES A NEWER ONE: what a pass found that waited while another
// read the company, here or on a peer, is let go, or it would close what that one opened. Its
// run is recorded all the same. Mutations: write each as it comes; ask the log alone, or this
// holder alone, for a newer one.
func TestAnOlderReadingNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	for name, newer := range map[string]func(d *duty.Duty, l *fickleLog, c *clock){
		"this holder's investigation": func(d *duty.Duty, l *fickleLog, _ *clock) {
			d.Deep = &paidDeep{run: concluded("newer")}
			// WHAT WAITS IS WRITTEN IN THE ORDER OF ITS IDS, so the older one's turn comes first.
			l.requested = []duty.Request{{Run: "the-press", By: "owner", Kind: advisordomain.RunKindDeep}}
			_ = d.Step(context.Background())
			d.WaitDeep()
			d.Deep = nil
		},
		"a peer's pass": func(_ *duty.Duty, l *fickleLog, c *clock) {
			o := seen("newer")
			body, _ := json.Marshal(o)
			l.live = append(l.live, advisor.Stored{ID: "newer", State: advisor.StateOpen, Observation: o, Body: body})
			l.runs = append(l.runs, duty.Run{ID: "a-peers", StartedAt: fleettime.New(c.Now, nil).Started(),
				Scopes: []duty.ScopeRun{{Scope: string(advisor.GroupModel), Status: duty.ScopeDone}}})
		},
	} {
		c, l := &clock{now: tuesday}, &fickleLog{fakeLog: &fakeLog{}}
		d := newDuty(l.fakeLog, &fakeReader{signature: "r1"}, nil, c)
		d.Log = l
		d.Model = &paidModel{how: func(int) (duty.ModelRun, error) {
			l.goes(writeFinding)
			return concluded("older"), nil
		}}
		_ = d.Step(t.Context())
		c.now = c.now.Add(5 * duty.Tick)
		newer(d, l, c)
		l.goes("")
		for range 3 {
			c.now = c.now.Add(duty.Tick)
			step(t, d)
		}
		if got := l.seats(); !slices.Equal(got, []string{"newer"}) {
			t.Errorf("%s: the findings are about %v, want the newer reading's alone", name, got)
		}
		at := slices.IndexFunc(l.runs, func(r duty.Run) bool {
			return slices.ContainsFunc(r.Scopes, func(s duty.ScopeRun) bool { return s.Scope == duty.PassScope })
		})
		if at < 0 || l.runs[at].Status != duty.RunDone || l.runs[at].Count(advisor.StepOpen) != 0 {
			t.Errorf("%s: runs %+v, want the older pass recorded as done, opening nothing", name, l.runs)
		}
	}
}

// A PASS THAT WAS DONE BEFORE ITS LEASE RAN OUT IS NOT PAID FOR AGAIN: the log and the lease
// are one broker's, which goes away under both, so the step ends as it writes what the pass
// found, which waits here for the lease and is written then. Mutation: keep nothing of a step
// its lease ended.
func TestAPassDoneBeforeItsLeaseRanOutIsKept(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		midnight := time.Now()
		var up atomic.Bool
		up.Store(true)
		l := &hangingLog{fickleLog: &fickleLog{fakeLog: &fakeLog{runs: []duty.Run{{ID: "yesterday",
			StartedAt: fleettime.StoredStarted(midnight.Add(-12 * time.Hour)),
			Scopes:    []duty.ScopeRun{{Scope: string(advisor.GroupModel), Status: duty.ScopeDone}}}}}}, up: &up}
		m := &paidModel{how: func(int) (duty.ModelRun, error) {
			up.Store(false)
			return concluded("dev"), nil
		}}
		d := newDuty(l.fakeLog, &fakeReader{signature: "r1"}, nil, &clock{})
		d.Log, d.Model, d.Now, d.Fleet = l, m, time.Now, fleettime.New(time.Now, nil)
		d.Claim = func(context.Context) (bool, error) {
			if !up.Load() {
				return false, errAway
			}
			return true, nil
		}
		ctx, stop := context.WithCancel(t.Context())
		go d.Serve(ctx)
		time.Sleep(duty.ModelPassHour*time.Hour + 30*time.Minute)
		synctest.Wait()
		if len(m.at) != 1 || len(l.seats()) != 0 {
			t.Fatalf("premise: %d passes and findings about %v with the broker away, want one pass and none", len(m.at), l.seats())
		}
		up.Store(true)
		time.Sleep(3 * duty.Tick)
		synctest.Wait()
		if !slices.Equal(l.seats(), []string{"dev"}) || len(m.at) != 1 {
			t.Errorf("with the lease back: findings about %v after %d passes, want the pass's own, made once", l.seats(), len(m.at))
		}
		stop()
		synctest.Wait()
	})
}

// hangingLog answers no write and no reading of the findings while its broker is away, each
// until its context ends.
type hangingLog struct {
	*fickleLog
	up *atomic.Bool
}

func (l *hangingLog) wait(ctx context.Context) error {
	if !l.up.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (l *hangingLog) Live(ctx context.Context) ([]advisor.Stored, error) {
	if err := l.wait(ctx); err != nil {
		return nil, err
	}
	return l.fickleLog.Live(ctx)
}

func (l *hangingLog) RecordRun(ctx context.Context, r duty.Run) error {
	if err := l.wait(ctx); err != nil {
		return err
	}
	return l.fickleLog.RecordRun(ctx, r)
}

// AN INVESTIGATION'S LAST WRITE ENDS WITH ITS HOLDER'S CLAIM, which no tick renews here: a log
// that does not answer is not waited on past the time a peer may have the duty, and the run is
// recorded once the lease is this holder's again. Mutations: write under the flight's life; let
// the run go.
func TestAnInvestigationsLastWriteEndsWithItsClaim(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var up atomic.Bool
		up.Store(true)
		l := &hangingLog{fickleLog: &fickleLog{fakeLog: &fakeLog{}}, up: &up}
		d := newDuty(l.fakeLog, &fakeReader{signature: "r1"}, nil, &clock{})
		d.Log, d.Now, d.Fleet = l, time.Now, fleettime.New(time.Now, nil)
		d.Claim = func(context.Context) (bool, error) { return true, nil }
		inquiry := &paidDeep{run: concluded("dev")}
		d.Deep = &awayDeep{paidDeep: inquiry, before: func() { up.Store(false) }}
		began := time.Now()
		step(t, d)
		d.WaitDeep()
		if waited := time.Since(began); waited != duty.LeaseTTL || len(l.runs) != 0 {
			t.Fatalf("it waited %s for the log and recorded %+v, want the claim's %s and nothing", waited, l.runs, duty.LeaseTTL)
		}
		up.Store(true)
		step(t, d)
		d.WaitDeep()
		got := recordOf(l.fakeLog, "run-1")
		if inquiry.runs != 1 || got == nil || got.Status != duty.RunDone || !slices.Equal(l.seats(), []string{"dev"}) {
			t.Errorf("then it is recorded as %+v after %d runs, findings about %v; want the one, as it ended", got,
				inquiry.runs, l.seats())
		}
	})
}

// A SLOT'S INVESTIGATION THAT ENDED ON ITS OWN TERMS IS THE SLOT'S, whatever it came to: one
// that spent its bounds before it listed anything is not run again by the holder a restart or a
// moved lease leaves, while one that failed is. Mutation: go by what it concluded alone, and
// each new holder spends the bounds again.
func TestASlotsInvestigationIsMadeOnceWhateverCameOfIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run  duty.ModelRun
		want int
	}{
		"it spent its bounds": {duty.ModelRun{Summary: map[string]any{"status": string(advisor.PassCeiling)}}, 1},
		"it failed":           {duty.ModelRun{Failed: true, Summary: map[string]any{"status": string(advisor.PassFailed)}}, 2},
	} {
		l, c := &fakeLog{}, &clock{now: time.Date(2030, 1, 9, 3, 30, 0, 0, time.UTC)}
		inquiry := &paidDeep{run: tc.run}
		for range 2 {
			d := newDuty(l, &fakeReader{signature: "r1"}, nil, c)
			d.Deep = inquiry
			for range 3 {
				step(t, d)
				d.WaitDeep()
				c.now = c.now.Add(duty.Tick)
			}
		}
		if inquiry.runs != tc.want {
			t.Errorf("%s: two holders ran the slot's investigation %d times, want %d", name, inquiry.runs, tc.want)
		}
	}
}

// A WEEK'S SUMMARY IS PAID FOR ONCE: the report is written as it was composed at every tick
// until the log takes it, and one the log refuses is given up rather than composed again.
// Mutations: compose it at every tick; keep trying one that is refused.
func TestAWeeksSummaryIsPaidForOnce(t *testing.T) {
	t.Parallel()
	monday := time.Date(2030, 1, 14, 6, 1, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		err     error
		written bool
	}{
		"the log is away for five minutes": {errAway, true},
		"the log refuses it":               {fmt.Errorf("%w: body is at most 131072 bytes", advisordomain.ErrInvalid), false},
	} {
		c, m, r := &clock{now: monday}, &paidModel{}, &fakeReader{signature: "r1"}
		m.how = func(int) (duty.ModelRun, error) { return concluded(), nil }
		l := &unwritable{fakeLog: &fakeLog{}, err: tc.err}
		d := newDuty(l.fakeLog, r, nil, c)
		d.Log, d.Model = l, m
		for range 5 {
			_ = d.Step(t.Context())
			c.now = c.now.Add(duty.Tick)
		}
		tries := l.tries
		l.err = nil
		step(t, d)
		report, written := l.reports["2030-W02"]
		if m.summaries != 1 || len(r.weeks) != 1 || written != tc.written {
			t.Errorf("%s: %d summaries over %d readings of the week, written %t; want one of each, written %t", name,
				m.summaries, len(r.weeks), written, tc.written)
		}
		if tc.written && (report.Summary == nil || *report.Summary != "Summary 1.") {
			t.Errorf("%s: the report written is %+v, want the one composed", name, report)
		}
		if !tc.written && tries != 1 {
			t.Errorf("%s: written %d times, want once", name, tries)
		}
	}
}

// unwritable is a log that answers err to every report.
type unwritable struct {
	*fakeLog
	err   error
	tries int
}

func (l *unwritable) WriteReport(ctx context.Context, r advisor.Report) error {
	if l.tries++; l.err != nil {
		return l.err
	}
	return l.fakeLog.WriteReport(ctx, r)
}

// A LOG THAT TAKES NO RECORD IS OWED NONE OF A RUN OF THE RULES, which the next tick makes
// again at no cost: after an hour of it there is one to write and not sixty, each of which a
// tick would wait on. Mutation: keep every run.
func TestARunOfTheRulesDoesNotWaitForTheLog(t *testing.T) {
	t.Parallel()
	c, r := &clock{now: start}, &fakeReader{signature: "r1"}
	l := &fickleLog{fakeLog: &fakeLog{}}
	d := newDuty(l.fakeLog, r, nil, c)
	d.Log = l
	l.goes(writeRun)
	for range 60 {
		if err := d.Step(t.Context()); err == nil {
			t.Fatal("a tick whose record was not taken said nothing of it")
		}
		c.now = c.now.Add(duty.Tick)
	}
	l.goes("")
	step(t, d)
	if len(l.runs) != 1 || r.reads != 61 {
		t.Errorf("%d runs recorded after %d readings, want the last alone", len(l.runs), r.reads)
	}
}
