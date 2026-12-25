package sandbox

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// nextTurnCase is one case of internal/agent/runner's
// testdata/next-turn-leads.json: what a next turn's probe read of the box its
// last turn left, and the leads the runner writes for it. That package's
// TestANextTurnsContinuationCarriesTheLeadsTheSandboxIsTestedWith holds the
// file to the runner's own continuations.
type nextTurnCase struct {
	Name   string   `json:"name"`
	Box    bool     `json:"box"`
	Sealed bool     `json:"sealed"`
	KeptOn bool     `json:"kept_on"`
	Lost   bool     `json:"lost"`
	Leads  []string `json:"leads"`
}

// leadWords are the words a case's continuation carries for each lead the
// runner writes.
var leadWords = map[string]string{
	"Brief":        "in the box your last turn left, then the fresh brief",
	"Recreated":    "in the box your last turn left, made again, then the fresh brief",
	"Restored":     "your last turn's home, moved into a new box, then the fresh brief",
	"Taken":        "your last turn's box went on elsewhere, then the fresh brief",
	"Gone":         "your last turn's box is gone, then the fresh brief",
	"Unsealed":     "your last turn's sealed box could not be read back, then the fresh brief",
	"Unrestored":   "your last turn's box waited past the node's restores, then the fresh brief",
	"Elsewhere":    "your last turn's box is on another node, then the fresh brief",
	"Mismatch":     "your last turn's box no longer fits, then the fresh brief",
	"Unreachable":  "your last turn's box was on storage no node reached, then the fresh brief",
	"SetupUnknown": "your last turn's box named no setup to bring back, then the fresh brief",
	"Unstartable":  "your last turn's box was given up after its launches failed, then the fresh brief",
	"Replaced":     "a new turn of this conversation begins here, then the fresh brief",
}

// runnerWrote is the continuation turn's runner writes for read: what
// its probe read as internal/engine's keptBoxBasis reads it (a box this node
// keeps waiting for the base's turn; else the sealed box the log names,
// sealed), the base's end naming this node where it kept the box, as the
// turn's settled ending writes it ([Coordinator.keptOn]). Its leads are the
// file's for that read, never set by a case.
func runnerWrote(t *testing.T, rig *coordRig, read *ConversationBase, turn string,
	sealed *executorkeep.BoxArchiveRow) *SessionContinuation {

	t.Helper()
	ctx := t.Context()
	r, found, err := rig.coordinator.KeptBoxOf(ctx, read.Session.Turn, read.Session.KeptOn,
		HomeReader{Cells: rig.coordinator.mgr().Placements()})
	if err != nil {
		t.Fatalf("reading the box kept of %s: %v", read.Session.Turn, err)
	}
	_, own := rig.coordinator.keeperOf(r.Placement).(SelfRecording)
	if found && !own && read.Session.KeptOn == "" && rig.coordinator.keptOnRead(ctx) {
		read.Session.KeptOn = rig.coordinator.node
	}
	waiting := found && r.WaitsFor(turn)
	return runnerWroteFor(t, read, waiting, found && !waiting, sealed)
}

// runnerWroteFor is [runnerWrote] for a probe that read a box waiting here, as
// box says, one taken or gone, as lost says, or none.
func runnerWroteFor(t *testing.T, read *ConversationBase, box, lost bool,
	sealed *executorkeep.BoxArchiveRow) *SessionContinuation {

	t.Helper()
	if box && sealed != nil {
		t.Fatal("a probe reads a sealed box only where none waits here")
	}
	raw, err := os.ReadFile("../agent/runner/testdata/next-turn-leads.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []nextTurnCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Box != box || c.Lost != lost || c.Sealed != (sealed != nil) || c.KeptOn != (read.Session.KeptOn != "") {
			continue
		}
		s := &SessionContinuation{Base: true, Sealed: sealed}
		v := reflect.ValueOf(s).Elem()
		for _, lead := range c.Leads {
			field, words := v.FieldByName(lead), leadWords[lead]
			if !field.IsValid() || field.Kind() != reflect.String || words == "" {
				t.Fatalf("the runner writes %q, which is no lead of the sandbox's continuation", lead)
			}
			field.SetString(words)
		}
		return s
	}
	t.Fatalf("no case of the runner's leads reads a box kept here %v, lost %v, sealed %v, its end naming a node %v",
		box, lost, sealed != nil, read.Session.KeptOn != "")
	return nil
}

// A NEXT TURN IS HANDED THE LEAD FOR WHEREVER ITS LAST BOX WENT, launched with
// the continuation its runner writes for what its probe read ([runnerWrote]):
// its box waiting here, it continues in it; sealed by its eviction, its home
// is restored into a new box; taken by another turn or gone, kept on another
// node, no longer fitting its setup, or nowhere, it starts in a new box told
// which, and counted so. A lead
// the runner writes for no such read is never what a case passes on.
//
// Mutation: take no box for a launch without the in-place lead (the guard
// takeKeptBox had), and the sealed, taken, gone, elsewhere and archive-off
// cases go red; hand a box that no longer fits the generic lead, and the
// setup-changed cases do.
func TestANextTurnIsHandedTheLeadForWhereverItsLastBoxWent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// left leaves t2's box as the case reads it, answering the sealed box
		// the log names and the node the base's end names, if any.
		left func(*testing.T, *coordRig, KeptBox, *sealedLog) (*executorkeep.BoxArchiveRow, string)
		// setup, where set, is the next turn's setup key, changed since its
		// last turn's box was kept.
		setup  string
		lead   string
		counts string
		moved  executorkeep.BoxLoss
	}{
		"waiting here": {lead: "Brief", counts: "in_place/"},
		"sealed by its eviction": {
			left: func(t *testing.T, rig *coordRig, _ KeptBox, sealed *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				evict(t, rig)
				row, named := sealed.row("t2")
				if !named {
					t.Fatal("the evicted box was not sealed")
				}
				return &row, ""
			},
			lead: "Restored", counts: "restored/"},
		"waiting here, its setup changed since": {setup: "setup-2", lead: "Mismatch",
			counts: "fresh/mismatch", moved: executorkeep.BoxMismatch},
		"sealed by its eviction, its setup changed since": {
			left: func(t *testing.T, rig *coordRig, _ KeptBox, sealed *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				evict(t, rig)
				row, named := sealed.row("t2")
				if !named {
					t.Fatal("the evicted box was not sealed")
				}
				return &row, ""
			},
			setup: "setup-2", lead: "Mismatch", counts: "fresh/mismatch", moved: executorkeep.BoxMismatch},
		"taken by another turn": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, _ *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if lost, err := rig.coordinator.hostRecords().Take(t.Context(), KeptBox{Box: kept.Box, Turn: "t2"}, "t9", ""); err != nil || lost != "" {
					t.Fatalf("Take = %q, %v", lost, err)
				}
				taken, _, err := recordOf(t.Context(), rig.coordinator.hostRecords(), "t2")
				if err = errors.Join(err, rig.coordinator.hostRecords().Change(t.Context(), taken,
					func(r *KeptBox) { r.Cut = 0 })); err != nil { // ITS JOB RUNS
					t.Fatal(err)
				}
				return nil, ""
			},
			lead: "Taken", counts: "fresh/taken", moved: executorkeep.BoxTaken},
		"gone": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, _ *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if _, gone := rig.coordinator.dropKept(t.Context(), rig.coordinator.mgr(), kept, executorkeep.BoxGone); !gone {
					t.Fatal("the box was not dropped")
				}
				return nil, ""
			},
			lead: "Gone", counts: "fresh/gone", moved: executorkeep.BoxGone},
		"kept on another node": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, _ *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if err := rig.coordinator.hostRecords().Forget(t.Context(), kept); err != nil {
					t.Fatal(err)
				}
				return nil, "node-b"
			},
			lead: "Elsewhere", counts: "fresh/elsewhere", moved: executorkeep.BoxElsewhere},
		"kept on another node, this node sealing nothing": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, sealed *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if err := rig.coordinator.hostRecords().Forget(t.Context(), kept); err != nil {
					t.Fatal(err)
				}
				sealed.mu.Lock()
				sealed.off = "the company's objects live on the broker"
				sealed.mu.Unlock()
				return nil, "node-b"
			},
			lead: "Replaced", counts: "fresh/archive_off"},
		"kept here, its record gone with its volume": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, _ *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if err := rig.coordinator.hostRecords().Forget(t.Context(), kept); err != nil {
					t.Fatal(err)
				}
				rig.coordinator.hostRecords().(*keptStore).wipe()
				return nil, "node-a"
			},
			lead: "Gone", counts: "fresh/gone", moved: executorkeep.BoxGone},
		"kept here, its record released since": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, _ *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if err := rig.coordinator.hostRecords().Forget(t.Context(), kept); err != nil {
					t.Fatal(err)
				}
				return nil, "node-a"
			},
			lead: "Replaced", counts: "fresh/not_kept"},
		"kept nowhere": {
			left: func(t *testing.T, rig *coordRig, kept KeptBox, _ *sealedLog) (*executorkeep.BoxArchiveRow, string) {
				if err := rig.coordinator.hostRecords().Forget(t.Context(), kept); err != nil {
					t.Fatal(err)
				}
				return nil, ""
			},
			lead: "Replaced", counts: "fresh/not_kept"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, meter, m, sealed := sealingNode(t, 32<<30)
				kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				var row *executorkeep.BoxArchiveRow
				on := ""
				if tc.left != nil {
					row, on = tc.left(t, rig, kept, sealed)
				}
				if tc.setup != "" {
					provider.key = tc.setup
				}
				read := frozenReadOf(logbook, ended)
				read.Session.KeptOn = on
				req := continuingBase("t3", read)
				req.Session = runnerWrote(t, rig, read, req.Turn.TurnID, row)
				var decided []LaunchDecision
				req.Decided = func(d LaunchDecision) { decided = append(decided, d) }
				if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				started := rig.runner.Started()
				if last := started[len(started)-1]; last.Brief != leadWords[tc.lead] {
					t.Errorf("the next turn was handed %q, want the %s lead", last.Brief, tc.lead)
				}
				if got := meter.said(); len(got) == 0 || got[len(got)-1] != tc.counts {
					t.Errorf("the next turns' boxes were counted %v, want %s last", got, tc.counts)
				}
				if len(decided) != 1 || decided[0].Moved != tc.moved {
					t.Errorf("the launch's caller was told %+v, want its last box %q", decided, tc.moved)
				}
				if inPlace := rig.get("t3").SandboxID == kept.Box; inPlace != (tc.lead == "Brief") {
					t.Errorf("the next turn ran in its last box: %v, want %v", inPlace, tc.lead == "Brief")
				}
			})
		})
	}
}
