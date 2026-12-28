package statelog_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// refusing is a reader over a real, empty estate whose health a case sets
// before each read.
type refusing struct {
	*statelog.Reader
	health statelog.Health
	unread error
}

func newRefusing(t *testing.T) *refusing {
	t.Helper()
	out := &refusing{health: healthy()}
	r, err := statelog.NewReader(statelog.ReaderDeps{
		Domain: probeDomain{}, Spec: specOf(probeDomain{}), Mode: statelog.ModeNormal,
		DB: newStubStore(t), Waiter: &stubWaiter{at: healthy().Position},
		Health: func() (statelog.Health, error) { return out.health, out.unread },
		NamedBy: func(h statelog.Health, _ statelog.ReadRefusal) (statelog.Kind, bool) {
			return statelog.KindLogStopped, h.Err == "named"
		},
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	out.Reader = r
	return out
}

// read makes one read of q and holds what it answers to want, served where it
// is empty, and the run standing after it to count refusals.
func (r *refusing) read(t *testing.T, what string, q statelog.Query, want statelog.ReadRefusal, count int) {
	t.Helper()
	_, err := r.Read(t.Context(), q, func(*sql.Tx) error { return nil })
	var refusal *statelog.Refused
	switch {
	case want == "" && err != nil:
		t.Fatalf("%s: %v, want it served", what, err)
	case want != "" && (!errors.As(err, &refusal) || refusal.Code != want):
		t.Fatalf("%s: %v, want it refused %s", what, err, want)
	}
	if got := r.RefusedRun(time.Now()); got.Count != count || count > 0 && want != "" && got.Level != q.Level {
		t.Errorf("%s: the run standing is %+v, want %d refusals", what, got, count)
	}
}

// A READER REMEMBERS ITS REFUSALS UNTIL IT SERVES, with what no alarm of its own
// would say: a lag is a wait and a stop has its own alarm, so neither adds to a
// run, and neither ends one, since nothing was served.
//
// Mutation: count a lag or a named refusal, end a run at either, or never end it.
func TestAReadersRunEndsAtAServedRead(t *testing.T) {
	t.Parallel()
	r := newRefusing(t)
	stale := pointQuery(statelog.ReadStale)
	bounded := stale
	bounded.MaxLagSeq = 1

	r.read(t, "a healthy node", stale, "", 0)
	r.unread = statelog.ErrStoreUnreadable
	r.read(t, "an unreadable database", stale, statelog.RefuseStoreUnreadable, 1)
	r.unread = nil
	lag := uint64(9)
	r.health.Lag = &lag
	r.read(t, "a node behind", bounded, statelog.RefuseTooStale, 1)
	r.health = healthy()
	r.health.Err = "named"
	r.read(t, "a stop another alarm names", stale, statelog.RefuseStalled, 1)
	r.health.Err = "not named"
	r.read(t, "a stop none does", stale, statelog.RefuseStalled, 2)
	r.health = healthy()
	r.read(t, "the node healthy again", stale, "", 0)
}

// A SERVED READ OF SOMETHING ELSE DOES NOT END THE RUN OF READS A HELD RECORD
// REFUSES, or a person refused one item all day is hidden by everybody reading the
// others. It ends once the node holds no such record.
//
// Mutation: end every run of the level at any served read.
func TestAReadOfSomethingElseDoesNotEndAHeldRecordsRun(t *testing.T) {
	t.Parallel()
	r := newRefusing(t)
	r.health.Deferred = 1
	whole := statelog.Query{Level: statelog.ReadStale}
	r.read(t, "a read the held record may cover", whole, statelog.RefuseDeferredScopeUnknown, 1)
	r.read(t, "a read it does not", pointQuery(statelog.ReadStale), "", 1)
	r.read(t, "the first again", whole, statelog.RefuseDeferredScopeUnknown, 2)
	r.health = healthy()
	r.read(t, "a read once none is held", pointQuery(statelog.ReadStale), "", 0)
}
