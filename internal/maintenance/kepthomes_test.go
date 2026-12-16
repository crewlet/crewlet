package maintenance_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/maintenance"
)

// rewrittenHomes is a register whose record of one turn is written again
// between the sweep's listing and its removal.
type rewrittenHomes struct {
	*coordmem.Fleet
	turn string
}

func (r *rewrittenHomes) DeleteKeptHome(ctx context.Context, turn string, version uint64) (bool, error) {
	if turn == r.turn {
		if _, err := r.UpdateKeptHome(ctx, coord.KeptHome{Turn: turn, Loss: "taken", Version: version}); err != nil {
			return false, err
		}
	}
	return r.Fleet.DeleteKeptHome(ctx, turn, version)
}

// unreadHomes is a register that lists no kept home.
type unreadHomes struct{ *coordmem.Fleet }

func (unreadHomes) ListKeptHomes(context.Context) ([]coord.KeptHome, error) {
	return nil, errors.New("no quorum")
}

// WHY A KEPT HOME WENT LEAVES THE REGISTER at the age a box is continued in
// past its last write, on the register's own clock, however far this node's own
// runs ahead, and never one written since it was listed; a register that
// cannot be listed fails the job alone, by name.
//
// Mutation: judge the age against the tick's instant, remove one younger than
// it, or remove whatever version stands, and this goes red.
func TestWhyAKeptHomeWentIsSweptAtTheAgeItsBoxIsContinuedIn(t *testing.T) {
	t.Parallel()
	const age = 7 * 24 * time.Hour
	if jobs := maintenance.KeptHomeJobs(nil, age); len(jobs) != 0 {
		t.Fatalf("a nil register produced %d jobs", len(jobs))
	}
	ctx := context.Background()
	register := base
	fleet := coordmem.NewFleet()
	fleet.Clock = func() time.Time { return register }
	put := func(turn string) {
		t.Helper()
		if made, err := fleet.CreateKeptHome(ctx, coord.KeptHome{Turn: turn, Loss: "evicted"}); err != nil || !made {
			t.Fatalf("CreateKeptHome(%s) = %v, %v", turn, made, err)
		}
	}
	put("t-aged")
	put("t-rewritten")
	register = register.Add(time.Second)
	put("t-young")
	jobs := maintenance.KeptHomeJobs(&rewrittenHomes{Fleet: fleet, turn: "t-rewritten"}, age)
	if len(jobs) != 1 || jobs[0].Name != "kept_homes" || jobs[0].Scope != maintenance.Fleet {
		t.Fatalf("jobs = %+v, want kept_homes under the duty", jobs)
	}
	// THIS NODE RUNS A MONTH AHEAD of the register: its tick's instant judges
	// nothing.
	w := newWorker(t, maintenance.Options{Jobs: jobs, Now: func() time.Time { return base.Add(30 * 24 * time.Hour) }})
	if swept, err := w.Tick(ctx); err != nil || swept["kept_homes"] != 0 {
		t.Fatalf("a tick short of the age = (%v, %v), want nothing swept", swept, err)
	}
	register = base.Add(age)
	if swept, err := w.Tick(ctx); err != nil || swept["kept_homes"] != 1 {
		t.Fatalf("a tick at the age = (%v, %v), want the one aged record", swept, err)
	}
	left, err := fleet.ListKeptHomes(ctx)
	if err != nil {
		t.Fatalf("ListKeptHomes: %v", err)
	}
	var turns []string
	for _, h := range left {
		turns = append(turns, h.Turn)
	}
	if !slices.Equal(turns, []string{"t-rewritten", "t-young"}) {
		t.Errorf("records left are of %v, want the one written since and the young one", turns)
	}
	w = newWorker(t, maintenance.Options{Jobs: maintenance.KeptHomeJobs(unreadHomes{fleet}, age)})
	if _, err := w.Tick(ctx); err == nil {
		t.Error("a register that could not be listed failed nothing")
	}
}
