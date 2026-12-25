package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// unreachableCell is a cell recording its kept boxes itself whose take finds
// none reachable, as a kept kubernetes home no node reaches ([claimUnreachable]).
type unreachableCell struct {
	*selfRecordingProvider
}

func (p *unreachableCell) TakeBox(context.Context, KeptBox, Spec) (Sandbox, executorkeep.BoxOutcome, error) {
	return nil, "", claimUnreachable{errors.New("no node reaches the kept home's volume")}
}

// A CELL KEEPING ITS BOXES WHERE EVERY NODE REACHES THEM IS HELD TO NONE OF THE
// NODE'S DISK: a node whose kept-box budget is 0 keeps its box all the same,
// the budget being the node disk's alone.
//
// Mutation: hold such a cell to the node's budget in keepable or keepBox, and
// the box is reclaimed.
func TestACellKeepingItsOwnBoxesIsHeldToNoNodeBudget(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		own := newKeptStore()
		rig, logbook, _, node, _, m := keepingNodeOf(t, 0, func(p *keepingProvider) Provider {
			return &selfRecordingProvider{keepingProvider: p, own: own}
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !rig.coordinator.keepBox(t.Context(), run) {
			t.Fatal("the box was not kept on a node whose budget is 0, though its cell keeps it off the node")
		}
		if r, ok := own.record(run.SandboxID); !ok || !r.waiting() {
			t.Fatalf("the cell's record = %+v (%v), want it waiting", r, ok)
		}
		if records, _ := node.List(t.Context()); len(records) != 0 {
			t.Errorf("the host records %+v, want nothing", records)
		}
	})
}

// A KEPT HOME NO NODE REACHES IS TOLD ITS STORAGE WAS UNREACHABLE, COUNTED AS
// ITS OWN LOSS: the next turn starts in a new box with the unreachable box's
// lead, never the gone box's (let go before the take), the outcome
// `fresh/claim_unreachable`, and the record the take won is dropped.
//
// Mutation: map every take error the cell names to box_gone, hand such a loss
// the gone box's lead, or keep the record as read before the take, and this
// goes red.
func TestAKeptHomeNoNodeReachesIsToldItsStorageWasUnreachable(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		own := newKeptStore()
		rig, logbook, _, _, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			return &unreachableCell{&selfRecordingProvider{keepingProvider: p, own: own}}
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !rig.coordinator.keepBox(t.Context(), run) {
			t.Fatal("the box was not kept")
		}
		finish(t, rig, "t2")
		rig.coordinator.syncSeat(t.Context(), "swe")
		var decided []LaunchDecision
		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), &decided)
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != leadWords["Unreachable"] {
			t.Errorf("the next turn was handed %q, want the unreachable box's lead", last.Brief)
		}
		if len(decided) != 1 || decided[0].Moved != executorkeep.BoxClaimUnreachable || decided[0].InPlace {
			t.Errorf("the next turn's caller was told %+v, want a new box, its last unreachable", decided)
		}
		if got := meter.said(); !slices.Contains(got, "fresh/claim_unreachable") {
			t.Errorf("the next turns' boxes were counted %v, want fresh/claim_unreachable", got)
		}
		r, ok := own.record(run.SandboxID)
		if !ok || r.Gone != executorkeep.BoxClaimUnreachable || r.TakenBy != "t3" {
			t.Errorf("the record = %+v (%v), want the taken record dropped as unreachable", r, ok)
		}
	})
}

// A KEPT HOME WHOSE SETUP CHANGED IS TOLD SO AT ITS TAKE: the next turn of a
// cell keeping its own records, launched under another setup key, starts in a
// new box with the mismatched box's lead, counted `fresh/mismatch`, as a box
// kept on a node's disk is.
//
// Mutation: hand a cell's own record's refusal the generic lead, or count it
// as another loss, and this goes red.
func TestAKeptHomeWhoseSetupChangedIsToldSoAtItsTake(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		own := newKeptStore()
		var provider *keepingProvider
		rig, logbook, _, _, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			provider = p
			return &selfRecordingProvider{keepingProvider: p, own: own}
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !rig.coordinator.keepBox(t.Context(), run) {
			t.Fatal("the box was not kept")
		}
		finish(t, rig, "t2")
		rig.coordinator.syncSeat(t.Context(), "swe")
		provider.key = "setup-2"
		var decided []LaunchDecision
		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), &decided)
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != "your last turn's box no longer fits, then the fresh brief" {
			t.Errorf("the next turn was handed %q, want the mismatched box's lead", last.Brief)
		}
		if len(decided) != 1 || decided[0].Moved != executorkeep.BoxMismatch || decided[0].InPlace {
			t.Errorf("the next turn's caller was told %+v, want a new box, its last no longer fitting", decided)
		}
		if got := meter.said(); !slices.Contains(got, "fresh/mismatch") {
			t.Errorf("the next turns' boxes were counted %v, want fresh/mismatch", got)
		}
	})
}

// A LAUNCH ITS LEAD ALREADY LOST ASKS FOR NO CREDENTIALS: the lead waited for the cell
// holding its conversation's home and was not told, so the launch ends before what its
// box is given is read, and makes none. One whose lead asked that cell once goes on,
// and so does one that takes no home from it: in a cell that keeps its boxes on the
// node's disk, or with the box left on a node.
//
// Mutations, each red: read what the box is given first; end a launch whose lead did
// not wait; or end one that takes no home from the cell.
func TestALaunchItsLeadAlreadyLostAsksForNoCredentials(t *testing.T) {
	t.Parallel()
	silent := errors.New("the cluster did not answer")
	for name, tc := range map[string]struct {
		asked, onDisk bool
		keptOn        string
		lost          bool
	}{
		"its lead waited":                   {lost: true},
		"its lead asked once":               {asked: true},
		"its cell keeps on the node's disk": {onDisk: true},
		"its last box was left on a node":   {keptOn: "node-9"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					if tc.onDisk {
						return p
					}
					return &selfRecordingProvider{keepingProvider: p, own: newKeptStore()}
				})
				read := frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "b1's"))
				read.Session.KeptOn = tc.keptOn
				req := continuingBase("t2", read)
				req.Session = runnerWrote(t, rig, read, "t2", nil)
				req.Session.HomeUnread = &HomeUnread{Waited: !tc.asked, Err: silent}
				given := 0
				req.Given = func(context.Context) (Given, error) { given++; return Given{}, nil }
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				if jobs := len(rig.runner.Started()); tc.lost && (!errors.Is(err, silent) || given != 0 || jobs != 0) {
					t.Errorf("the launch = %v, what its box is given read %d times, %d jobs; want it ended by its "+
						"lead with nothing read", err, given, jobs)
				} else if !tc.lost && (err != nil || given != 1 || jobs != 1) {
					t.Errorf("the launch = %v, what its box is given read %d times, %d jobs; want one job", err, given, jobs)
				}
				if tc.lost && !rig.gone("t2") {
					t.Error("its run is still on record")
				}
			})
		})
	}
}

// A HOME ITS LEAD COULD NOT READ IS THERE AT THE TAKE: the launch has no words for it,
// so it ends, for a later one to take the home; one that must start goes on in a new box,
// told that the last could not be reached. Either way the home waits, taken by none.
//
// Mutations, each red: end a launch that must start; start one that may wait; or take
// the home without its lead.
func TestAHomeItsLeadCouldNotReadWaitsWhereTheTakeFindsIt(t *testing.T) {
	t.Parallel()
	silent := errors.New("the cluster did not answer")
	for name, mustStart := range map[string]bool{"it may wait": false, "it must start": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				own := newKeptStore()
				rig, logbook, _, _, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					return &selfRecordingProvider{keepingProvider: p, own: own}
				})
				launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
				if !rig.coordinator.keepBox(t.Context(), settled(rig, "t2")) {
					t.Fatal("the box was not kept")
				}
				finish(t, rig, "t2")
				rig.coordinator.syncSeat(t.Context(), "swe")

				read := frozenReadOf(logbook, logbook.endedTurn(t, "t2", "s-t2", "t2's"))
				req := continuingBase("t3", read)
				req.Session = runnerWroteFor(t, read, false, true, nil)
				req.Session.HomeUnread = &HomeUnread{Err: silent}
				req.MustStart = mustStart
				before := len(rig.runner.Started())
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				started := rig.runner.Started()[before:]
				switch {
				case !mustStart && (!errors.Is(err, silent) || len(started) != 0):
					t.Errorf("the launch = %v with %d jobs, want it ended by what its lead could not read", err, len(started))
				case mustStart && (err != nil || len(started) != 1):
					t.Fatalf("the launch = %v with %d jobs, want one in a new box", err, len(started))
				case mustStart && started[0].Brief != leadWords["Unreachable"]:
					t.Errorf("the run was handed %q, want the lead of a box not reached", started[0].Brief)
				case mustStart && !slices.Contains(meter.said(), "fresh/unanswered"):
					t.Errorf("its box was counted %v, want fresh/unanswered", meter.said())
				}
				kept, err := own.List(t.Context())
				if r, found := recordFor(kept, "t2"); err != nil || !found || !r.WaitsFor("t4") || r.TakenBy != "" {
					t.Errorf("the home's record is %+v (%v, %v), want it waiting for the next turn", r, found, err)
				}
			})
		})
	}
}

// homeOnlyCell is a cell recording its kept boxes itself whose take keeps the
// home alone, as a kept kubernetes home's new pod does ([homeKeeper]).
type homeOnlyCell struct {
	*selfRecordingProvider
}

func (*homeOnlyCell) KeepsHomeOnly() {}

func (c *homeOnlyCell) ScrubHome(ctx context.Context, _ Sandbox, secrets []string) ([]string, error) {
	return c.ScrubTaken(ctx, KeptBox{}, secrets)
}

// A KEPT HOME TAKEN INTO A NEW BOX IS TOLD WHAT WENT WITH THE OLD ONE: the next
// turn of a cell keeping only the home continues in it, handed the lead of a
// box made again over its home (what it wrote outside `$HOME` is gone), never
// the in-place lead's "tools as left", and counted `in_place`, the home being
// the box kept.
//
// Mutation: hand a home-only take the in-place lead, or count it otherwise,
// and this goes red.
func TestAKeptHomeTakenIntoANewBoxIsToldWhatWentWithTheOldOne(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		own := newKeptStore()
		rig, logbook, _, _, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
			return &homeOnlyCell{&selfRecordingProvider{keepingProvider: p, own: own}}
		})
		launchBase(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"), nil)
		run := settled(rig, "t2")
		if !rig.coordinator.keepBox(t.Context(), run) {
			t.Fatal("the box was not kept")
		}
		finish(t, rig, "t2")
		rig.coordinator.syncSeat(t.Context(), "swe")
		var decided []LaunchDecision
		launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), &decided)
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != leadWords["Recreated"] {
			t.Errorf("the next turn was handed %q, want the lead of a box made again over its home", last.Brief)
		}
		if len(decided) != 1 || !decided[0].InPlace || !decided[0].Recreated {
			t.Errorf("the next turn's caller was told %+v, want its home, made again", decided)
		}
		if got := meter.said(); !slices.Contains(got, "in_place/") {
			t.Errorf("the next turns' boxes were counted %v, want in_place", got)
		}
	})
}

// A HOME LET GO BEFORE ITS NEXT TURN CAME IS TOLD WHY, as one its own take
// found so is: no record of it is left to read, so the next turn of a cell
// keeping its own records is handed the lead of the reason the cell kept, and
// counted by it; one with no lead of its own is told only that its box is new.
//
// Mutation: answer no reason to the probe or to the take, or count such a turn
// `not_kept`, and this goes red.
func TestAHomeLetGoBeforeItsNextTurnIsToldWhy(t *testing.T) {
	t.Parallel()
	for loss, lead := range map[executorkeep.BoxLoss]string{
		executorkeep.BoxMismatch:         "Mismatch",
		executorkeep.BoxClaimUnreachable: "Unreachable",
		executorkeep.BoxGone:             "Gone",
		executorkeep.BoxTaken:            "Taken",
		executorkeep.BoxAged:             "Replaced",
		executorkeep.BoxEvicted:          "Replaced",
		executorkeep.BoxUnkept:           "Replaced",
	} {
		t.Run(string(loss), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, _, meter, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					return &selfRecordingProvider{keepingProvider: p, own: newKeptStore(),
						losses: map[string]executorkeep.BoxLoss{"t2": loss}}
				})
				launchBase(t, rig, m, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"), nil)
				started := rig.runner.Started()
				if last := started[len(started)-1]; last.Brief != leadWords[lead] {
					t.Errorf("the next turn was handed %q, want the %s lead", last.Brief, lead)
				}
				if got := meter.said(); !slices.Equal(got, []string{"fresh/" + string(loss)}) {
					t.Errorf("the next turn's box was counted %v, want fresh/%s", got, loss)
				}
			})
		})
	}
}
