package duty_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor/duty"
	"github.com/crewlet/crewlet/internal/advisordomain"
)

// refusingLog is the advisor log refusing every record of a run that is not failed, or, while
// down, answering nothing of any.
type refusingLog struct {
	*fakeLog
	mu   sync.Mutex
	down bool
}

func (l *refusingLog) RecordRun(ctx context.Context, r duty.Run) error {
	l.mu.Lock()
	down := l.down
	l.mu.Unlock()
	switch {
	case down:
		return errors.New("statelog: no answer from the broker")
	case r.Status != duty.RunFailed:
		return fmt.Errorf("%w: model is at most 4096 bytes", advisordomain.ErrInvalid)
	}
	return l.fakeLog.RecordRun(ctx, r)
}

// A RUN WHOSE RECORD IS REFUSED CONCLUDES AS FAILED, and the press that
// started it is never run again: the record is written again as failed with
// a short reason, the record that cannot be refused. Mutation: log the refusal
// and go on, and every tick runs the press again, spending its budget each time.
func TestARunWhoseRecordIsRefusedConcludesAsFailedAndIsNotRunAgain(t *testing.T) {
	t.Parallel()
	l, r, c := &fakeLog{}, &fakeReader{signature: "r1"}, &clock{now: start}
	d := newDuty(l, r, nil, c)
	refusing := &refusingLog{fakeLog: l}
	d.Log = refusing
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	close(deep.release)
	d.Deep = deep
	l.requested = []duty.Request{{Run: "pressed", By: "owner", Kind: advisordomain.RunKindDeep}}
	step(t, d)
	d.WaitDeep()
	if len(l.runs) != 1 || l.runs[0].ID != "pressed" || l.runs[0].Status != duty.RunFailed ||
		l.runs[0].Kind != advisordomain.RunKindDeep {
		t.Fatalf("runs = %+v, want the press recorded as failed", l.runs)
	}
	reason, _ := l.runs[0].Model.(map[string]any)["reason"].(string)
	if reason == "" || len(reason) > 240 {
		t.Errorf("the failed record says %q, want why in a few words", reason)
	}
	step(t, d)
	d.WaitDeep()
	if deep.runs != 1 {
		t.Errorf("the press ran %d times, want once", deep.runs)
	}
}

// downFor is the advisor log answering nothing of the first records of a run it is handed.
type downFor struct {
	*fakeLog
	mu    sync.Mutex
	times int
}

func (l *downFor) RecordRun(ctx context.Context, r duty.Run) error {
	l.mu.Lock()
	down := l.times > 0
	l.times--
	l.mu.Unlock()
	if down {
		return errors.New("statelog: no answer from the broker")
	}
	return l.fakeLog.RecordRun(ctx, r)
}

// A RUN THE LOG DID NOT ANSWER FOR IS RECORDED AS IT ENDED, once it does: the press stays
// waiting meanwhile, no tick runs it again, and a passing fault never makes a run that was
// done a failed one. Mutations: run it again; record it as failed.
func TestARunTheLogDidNotAnswerForIsRecordedAsItEnded(t *testing.T) {
	t.Parallel()
	l := &fakeLog{requested: []duty.Request{{Run: "pressed", By: "owner", Kind: advisordomain.RunKindDeep}}}
	d := newDuty(l, &fakeReader{signature: "r1"}, nil, &clock{now: start})
	d.Log = &downFor{fakeLog: l, times: 2}
	deep := &fakeDeep{assigned: true, release: make(chan struct{})}
	close(deep.release)
	d.Deep = deep
	step(t, d)
	d.WaitDeep()
	if err := d.Step(t.Context()); err == nil {
		t.Error("a tick whose record was not answered said nothing of it")
	}
	d.WaitDeep()
	if len(l.runs) != 0 || len(l.requested) != 1 {
		t.Fatalf("with the log down: runs %+v, requested %+v; want nothing recorded and the press waiting", l.runs, l.requested)
	}
	step(t, d)
	d.WaitDeep()
	at := slices.IndexFunc(l.runs, func(r duty.Run) bool { return r.ID == "pressed" })
	if deep.runs != 1 || at < 0 || l.runs[at].Status != duty.RunDone || len(l.runs[at].Scopes) == 0 {
		t.Errorf("the press ran %d times and is recorded as %+v, want it as it ended, not run again", deep.runs, l.runs)
	}
}
