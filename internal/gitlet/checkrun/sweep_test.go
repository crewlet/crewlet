package checkrun_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
)

// claim claims key for runner at at, in placement, naming box where it is
// set — as a runner's two records do.
func (f *fleet) claim(key gitlet.CheckKey, runner string, placement gitlet.CheckPlacement, box string, at time.Time) {
	f.t.Helper()
	records := []string{""}
	if box != "" {
		records = append(records, box)
	}
	for _, named := range records {
		res, err := f.d.Served().PublishChecks(f.t.Context(), gitlet.ChecksRequest{OpID: newOpID("code_check_claim"),
			Started: &gitlet.CheckStarted{CheckKey: key, Runner: runner, Placement: placement, Box: named,
				StartedAt: fleettime.StoredStarted(at)}})
		if err != nil || res.Refusal != "" {
			f.t.Fatalf("claim %s for %s naming box %q: (%+v, %v)", key.Name, runner, named, res, err)
		}
	}
}

// sweeper is a home's sweep over the case's data node, its git order o and
// its clock now.
func (f *fleet) sweeper(o checkrun.Order, now func() time.Time) *checkrun.Sweeper {
	f.t.Helper()
	s, err := checkrun.NewSweeper(checkrun.SweeperOptions{Clock: fleettime.New(nil, nil), Estate: estate{f.d}, Order: o, Poll: checkrun.CheckPoll,
		Now: now})
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

// THE HOME SWEEPS ONLY A RUNNER THAT IS GONE: a running attempt whose runner
// is in the repository's git order and whose claim is younger than its check's
// timeout, the setup's grace and the slack is left running; one whose runner
// is still in the order but whose claim has outlived all of that — a node that
// restarted mid-run, holding nothing — is ended `errored runner_lost`, as is
// one whose runner left the order; and swept again, nothing more is ended.
//
// Mutations: sweep every running attempt — the live runner's is ended, red;
// sweep only rows past their timeout — the left runner's stays running, red.
func TestTheHomeSweepsOnlyARunnerThatIsGone(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	now := time.Now().UTC()
	live := f.queue(oidOf("1"), def("unit", 10*time.Minute))
	f.claim(live, "git-a", gitlet.PlacementContainer, "", now)
	restarted := f.queue(oidOf("2"), def("unit", time.Minute))
	f.claim(restarted, "git-a", gitlet.PlacementContainer, "", now.Add(-time.Minute-gitlet.CheckBoxGrace-
		checkrun.SweepPolls*checkrun.CheckPoll-time.Second))
	left := f.queue(oidOf("3"), def("unit", 10*time.Minute))
	f.claim(left, "git-gone", gitlet.PlacementContainer, "box-left", now)

	s := f.sweeper(&order{nodes: []string{"git-home", "git-a"}}, func() time.Time { return now })
	repos, _, err := s.Due(t.Context(), statelogZero, "")
	if err != nil || !slices.Contains(repos, f.repo) {
		t.Fatalf("the home's listing = (%v, %v), want web", repos, err)
	}
	if err := s.Work(t.Context(), f.repo, statelogZero); err != nil {
		t.Fatalf("the sweep: %v", err)
	}
	if row, _ := f.row(live); row.State != gitlet.CheckStateRunning {
		t.Errorf("a live runner's attempt was swept: %+v", row)
	}
	for name, key := range map[string]gitlet.CheckKey{"restarted": restarted, "left": left} {
		row, _ := f.row(key)
		if row.State != gitlet.CheckStateErrored || row.Reason != gitlet.CheckReasonRunnerLost {
			t.Errorf("the %s runner's attempt = %+v, want errored runner_lost", name, row)
		}
	}
	if row, _ := f.row(left); !strings.Contains(row.Summary, "git-gone") {
		t.Errorf("the left runner's ending says %q, want the runner named", row.Summary)
	}
	// SWEPT AGAIN, NOTHING MORE: the live attempt stays running.
	if err := s.Work(t.Context(), f.repo, statelogZero); err != nil {
		t.Fatalf("the second sweep: %v", err)
	}
	if row, _ := f.row(live); row.State != gitlet.CheckStateRunning {
		t.Errorf("a second sweep ended a live runner's attempt: %+v", row)
	}
}

// fleetAt is a node's fleet time reading at, its measure erring within either
// side.
func fleetAt(at time.Time, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at },
		func() (time.Duration, time.Duration, bool) { return 0, within, true })
}

// A HOME AHEAD OF THE FLEET NEVER ENDS A LIVE CHECK EARLY: the runner stamps
// its claim at the latest the fleet's time can be and the home ages it at the
// earliest, so a home whose own clock runs 50 minutes ahead, and two measures
// erring 5 s each, leave the attempt running 3 s of the fleet's time past its
// budget (late by the errors alone, never early); past the errors it is ended.
//
// Mutations: age on the home's own clock, or at the latest, and the live
// attempt is ended, red.
func TestAHomeAheadOfTheFleetNeverEndsALiveCheckEarly(t *testing.T) {
	t.Parallel()
	f := newFleet(t)
	t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	live := f.queue(oidOf("1"), def("unit", time.Minute))
	f.claim(live, "git-a", gitlet.PlacementContainer, "", t0.Add(5*time.Second))
	budget := time.Minute + gitlet.CheckBoxGrace + checkrun.SweepPolls*checkrun.CheckPoll
	home := func(at, err time.Duration) *checkrun.Sweeper {
		s, err2 := checkrun.NewSweeper(checkrun.SweeperOptions{Estate: estate{f.d},
			Order: &order{nodes: []string{"git-home", "git-a"}}, Poll: checkrun.CheckPoll,
			Now:   func() time.Time { return t0.Add(at + 50*time.Minute) },
			Clock: fleetAt(t0.Add(at), err)})
		if err2 != nil {
			t.Fatal(err2)
		}
		return s
	}
	if err := home(budget+3*time.Second, 5*time.Second).Work(t.Context(), f.repo, statelogZero); err != nil {
		t.Fatalf("the sweep: %v", err)
	}
	if row, _ := f.row(live); row.State != gitlet.CheckStateRunning {
		t.Fatalf("a home ahead of the fleet ended a live check inside its measures' errors: %+v", row)
	}
	if err := home(budget+11*time.Second, 0).Work(t.Context(), f.repo, statelogZero); err != nil {
		t.Fatalf("the later sweep: %v", err)
	}
	if row, _ := f.row(live); row.State != gitlet.CheckStateErrored || row.Reason != gitlet.CheckReasonRunnerLost {
		t.Errorf("an attempt past its budget on every clock = %+v, want errored runner_lost", row)
	}
}
