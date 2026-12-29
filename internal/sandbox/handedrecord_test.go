package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/shellword"
)

const (
	deadLaunchs = "sk-of-the-unfinished-launch"
	thisLaunchs = "sk-of-this-launch"
)

// boxSealed is values as a record of box holds them.
func boxSealed(t *testing.T, rig *coordRig, box string, values ...string) string {
	t.Helper()
	sealed, err := rig.coordinator.sealBoxHanded(box, HandedSecrets{Values: values})
	if err != nil {
		t.Fatalf("sealing: %v", err)
	}
	return sealed
}

// heldOnRecord is what box's record says it was handed.
func heldOnRecord(t *testing.T, rig *coordRig, r KeptBox) []string {
	t.Helper()
	set, err := rig.coordinator.openBoxHanded(r)
	if err != nil {
		t.Fatalf("opening what %s was handed: %v", r.Box, err)
	}
	return set.Values
}

// takenBefore has a launch of turn take kept and end there, its box handed values: an
// engine that stopped between the take and the job's start.
func takenBefore(t *testing.T, rig *coordRig, store KeptBoxes, kept KeptBox, turn string, values ...string) {
	t.Helper()
	lost, err := store.Take(t.Context(), kept, turn, boxSealed(t, rig, kept.Box, values...))
	if err != nil || lost != "" {
		t.Fatalf("Take = %q, %v", lost, err)
	}
}

// nextTurn is turn's launch continuing base, handing the box thisLaunchs.
func nextTurn(t *testing.T, rig *coordRig, logbook *conversationLog, turn string, base executorkeep.TurnRow) LaunchRequest {
	t.Helper()
	req := continuingBase(turn, frozenReadOf(logbook, base))
	req.Session = runnerWrote(t, rig, req.Base, turn, nil)
	req.Given = gives(Given{Secrets: []string{thisLaunchs}})
	return req
}

// A BOX TAKEN AGAIN IS SCRUBBED OF WHAT ITS UNFINISHED LAUNCH HANDED IT FIRST: its record
// names that set until the scrub is over, then this launch's alone, before the take writes
// anything into it. Whichever cell it is: one on a node's disk, one that keeps the home.
//
// Mutations, each red: skip the scrub; record this launch's set before it; join the two;
// let any launch of the turn write.
func TestABoxTakenAgainIsScrubbedOfItsUnfinishedLaunchFirst(t *testing.T) {
	t.Parallel()
	for name, homeOnly := range map[string]bool{"on a node's disk": false, "a cell that keeps the home": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				own := newKeptStore()
				rig, logbook, provider, store, _, m := keepingNodeOf(t, 32<<30, func(p *keepingProvider) Provider {
					if homeOnly {
						return &homeOnlyCell{&selfRecordingProvider{keepingProvider: p, own: own}}
					}
					return p
				})
				if homeOnly {
					store = own
				}
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				req := nextTurn(t, rig, logbook, "t3", base) // ITS LEAD READ before the other launch's take
				takenBefore(t, rig, store, kept, "t3", deadLaunchs)
				var atScrub []string
				overtaken, _ := store.record(kept.Box)
				provider.onScrub = func() {
					r, _ := store.record(kept.Box)
					atScrub = heldOnRecord(t, rig, r)
					// THE UNFINISHED LAUNCH, on another node, may still be at it.
					if err := store.Change(t.Context(), overtaken, handing("late")); !errors.Is(err, errNotTaken) {
						t.Errorf("a launch overtaken by its turn's next wrote over that one's record: %v", err)
					}
				}
				if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got := rig.get("t3").SandboxID; got != kept.Box {
					t.Fatalf("the turn went on in %s, want its box %s", got, kept.Box)
				}
				if !slices.Equal(provider.scrubbed, []string{deadLaunchs}) || !slices.Equal(atScrub, []string{deadLaunchs}) {
					t.Errorf("scrubbed of %q with %q on the record, want the unfinished launch's alone", provider.scrubbed, atScrub)
				}
				r, _ := store.record(kept.Box)
				if got := heldOnRecord(t, rig, r); !slices.Contains(got, thisLaunchs) || slices.Contains(got, deadLaunchs) {
					t.Errorf("the record holds %q, want this launch's set alone", got)
				}
			})
		})
	}
}

// EVERY TAKE SEALS A TEXT OF ITS OWN, over a set an earlier launch left too, so that a
// record says which launch of a turn wrote it.
//
// Mutation: take the box by the text already there.
func TestARetakeSealsItsOwnText(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t3", base) // ITS LEAD READ before the other launch's take
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		before, scrubbed := recordedNow(t, store, kept.Box), false
		provider.onScrub = func() {
			scrubbed = true
			if r := recordedNow(t, store, kept.Box); r.Handed == before.Handed || r.Cut != before.Cut+1 {
				t.Errorf("the retake wrote %+v over %+v, want a text of its own and its launch counted", r, before)
			}
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil || !scrubbed {
			t.Fatalf("Launch = %v, scrubbed %v", err, scrubbed)
		}
	})
}

// A HOME THAT COULD NOT BE SCRUBBED IS NOT CONTINUED IN, nor handed anything: its launch
// ends, and the box waits for the conversation's next one.
//
// Mutations: go on where the scrub fails; go on in a new box.
func TestABoxThatCannotBeScrubbedIsNotContinuedIn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t3", base) // ITS LEAD READ before the other launch's take
		takenBefore(t, rig, store, kept, "t3", deadLaunchs)
		provider.scrubErr = errors.New("a file would not open")
		var written bool
		store.onHand = func(string) error { written = true; return nil }
		if _, err := rig.coordinator.Launch(t.Context(), m, req); !errors.Is(err, provider.scrubErr) || written {
			t.Errorf("Launch = %v (its set recorded there: %v), want it ended by the scrub", err, written)
		}
		returned(t, provider, store, kept)
	})
}

// rowedNode is a node keeping one box, its record changed by change.
//
//fixedwait:bubble
func rowedNode(t *testing.T, change func(*testing.T, *coordRig, *KeptBox)) (*coordRig, *conversationLog,
	*sealingProvider, *keptStore, *Manager, *sealedLog, KeptBox) {

	t.Helper()
	rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
	kept := askedBox(t, rig, m, logbook, "t2", "b1")
	change(t, rig, &kept)
	if err := store.Keep(t.Context(), kept); err != nil {
		t.Fatal(err)
	}
	return rig, logbook, provider, store, m, sealed, kept
}

// A BOX WHOSE RECORD THIS BUILD CANNOT TELL THE HOME BY IS NEITHER TAKEN NOR SEALED,
// asked or evicted: one that names a set, and that set not to be opened, or a record a
// later build wrote. A take leaves it as it is; nothing of it reaches an archive. One whose
// set opens is cleared of it before a take goes on in it, or an ask has it sealed.
//
// Mutations, each red: take past a set that does not open; seal, asked or evicted, one
// that names a set; read a later build's record as this one's.
func TestABoxOfAnUnknownHomeIsNeitherTakenNorSealed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(t *testing.T, rig *coordRig, r *KeptBox)
		taken  bool
	}{
		"a set it can open": {taken: true, change: func(t *testing.T, rig *coordRig, r *KeptBox) {
			r.Handed = boxSealed(t, rig, r.Box, deadLaunchs)
		}},
		"another box's set": {change: func(t *testing.T, rig *coordRig, r *KeptBox) {
			r.Handed = boxSealed(t, rig, "box-other", deadLaunchs)
		}},
		"a later build's": {change: func(_ *testing.T, _ *coordRig, r *KeptBox) { r.Version = keptRecordVersion + 1 }},
	} {
		t.Run(name+", at a take", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, m, _, kept := rowedNode(t, tc.change)
				logbook.mu.Lock()
				base := logbook.rows["t2"].TurnRow
				logbook.mu.Unlock()
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got := rig.get("t3").SandboxID == kept.Box; got != tc.taken {
					t.Errorf("the next turn took the box: %v, want %v", got, tc.taken)
				}
				counted := rig.coordinator.kept.meter.(*keptMeterSpy).said()
				if got := counted[len(counted)-1]; !tc.taken && got != "fresh/failed" {
					t.Errorf("the next turn is counted %q, want fresh/failed: no other turn took the box", got)
				}
				if r, _ := store.record(kept.Box); !tc.taken && (!reflect.DeepEqual(r, kept) || slices.Contains(provider.KilledIDs(), kept.Box)) {
					t.Errorf("the box was not left as it was: %+v", r)
				}
			})
		})
		t.Run(name+", at an ask", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, provider, _, _, sealed, kept := rowedNode(t, tc.change)
				ask := askOf(kept, nil)
				reply := asking(t.Context(), t, rig.coordinator, ask)
				if tc.taken {
					if got, _ := provider.keptOf(kept.Box); !slices.Contains(got, deadLaunchs) {
						t.Errorf("the box was cleared of %q before its seal, want what its set names", got)
					}
					sealNext(t, rig.coordinator, kept.Box)
					if got := <-reply; got.Code != BoxArchiveSealed {
						t.Errorf("answered %+v, want the cleared box sealed", got)
					}
					return
				}
				if boxes := rig.coordinator.sealing(); len(boxes) > 0 {
					t.Fatalf("a seal was queued: %v", boxes)
				}
				if got := <-reply; got.Code != BoxArchiveUnsealed || got.Loss != executorkeep.BoxFailed {
					t.Errorf("answered %+v, want %s %s", got, BoxArchiveUnsealed, executorkeep.BoxFailed)
				}
				if _, named := sealed.row("t2"); named || slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Errorf("an archive is named: %v; want none, and the box left", named)
				}
			})
		})
		t.Run(name+", at an eviction", func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, _, _, _, _, sealed, _ := rowedNode(t, tc.change)
				evict(t, rig)
				if _, named := sealed.row("t2"); named {
					t.Error("the evicted box was sealed")
				}
			})
		})
	}
}

// EVERY VALUE IS ON THE BOX'S RECORD BEFORE IT IS IN THE BOX: what the take's launch
// hands it from the start, both of its job's bridge tokens among them, in the take's own
// write; a login that changed while a setup step ran, and the bytes put in are the bytes
// recorded. Where that write fails the launch ends with the changed login not in the box.
// The turn's own set holds all of them too.
//
// Mutations, each red: write the login before it is recorded; read it again between the
// two; leave either token out; go on past a write that failed; keep on the turn's set what the
// login's file says by then alone.
func TestEveryValueIsRecordedBeforeItIsInTheBox(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]bool{"recorded": false, "not recorded": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				local := newDirect(t)
				rig, logbook, _, store, _, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
				first := l.spec(continuingBase("t2", frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "b1's"))))
				first.Session = runnerWrote(t, rig, first.Base, "t2", nil)
				if _, err := rig.coordinator.Launch(t.Context(), m, first); err != nil {
					t.Fatalf("launching t2: %v", err)
				}
				kept := settledKept(t, rig, store)
				home := l.home(t, local, kept.Box)

				// THE SIGN-IN CHANGES ON THE HOST while the next turn's setup runs.
				l.link.step = "printf %s " + shellword.Quote(rotatedLogin) + " > " + shellword.Quote(l.shared)
				req := l.spec(nextTurn(t, rig, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's")))
				given, _ := req.Given(t.Context())
				given.Secrets = []string{thisLaunchs}
				req.Given = gives(given)
				req.Opened = func(OpenedJob) (Opening, error) {
					return Opening{Token: "the-jobs-token", Fresh: &Opening{Token: "the-other-token"}}, nil
				}
				// AND AGAIN once the box has it, before what the turn's own set keeps is read.
				req.Memory = func(context.Context) *HarnessMemory {
					writeFile(t, l.shared, `{"token":"changed-again"}`)
					return nil
				}
				var early string
				told := false
				store.onHand = func(sealed string) error {
					if told || !strings.Contains(sealed, "rotated") {
						return nil
					}
					told = true
					early = readOr(t, filepath.Join(home, loginRel))
					if fails {
						return errors.New("the record's disk is full")
					}
					return nil
				}
				jobs := len(rig.runner.Started())
				_, err := rig.coordinator.Launch(t.Context(), m, req)
				if strings.Contains(early, "rotated") {
					t.Errorf("the changed login was in the box before its record held it: %q", early)
				}
				if fails {
					if err == nil || len(rig.runner.Started()) != jobs {
						t.Errorf("the launch went on past a record that would not be written (%v)", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("launching t3: %v", err)
				}
				if got := rig.get("t3").SandboxID; got != kept.Box {
					t.Fatalf("the turn runs in %s, want the kept box %s", got, kept.Box)
				}
				if got := readOr(t, filepath.Join(home, loginRel)); got != rotatedLogin {
					t.Errorf("the box holds the login %q, want the changed one", got)
				}
				r, _ := store.record(kept.Box)
				raw, err := rig.coordinator.keep.OpenHanded("t3", rig.handedOf(t, "t3"))
				if err != nil {
					t.Fatal(err)
				}
				row, err := decodeHanded(raw)
				if err != nil {
					t.Fatal(err)
				}
				for where, got := range map[string][]string{"the box's record": heldOnRecord(t, rig, r), "the turn's set": row.Values} {
					for _, want := range []string{thisLaunchs, "first", "rotated", "the-jobs-token", "the-other-token"} {
						if !slices.Contains(got, want) {
							t.Errorf("%s holds %q, want %q among them", where, got, want)
						}
					}
				}
			})
		})
	}
}

// settledKept settles t2's ending, and is the record of the box it kept.
func settledKept(t *testing.T, rig *coordRig, store *keptStore) KeptBox {
	t.Helper()
	run := rig.get("t2")
	if stamped, err := rig.pending.StampCapture(t.Context(), "t2", SessionCapture{LaunchSeq: run.LaunchSeq,
		CaptureSeq: 1, Launch: run.LaunchID, State: CaptureLanded, Final: true}); err != nil || !stamped {
		t.Fatalf("StampCapture = %v, %v", stamped, err)
	}
	if !rig.coordinator.settleNoted(t.Context(), rig.get("t2"), nil) {
		t.Fatal("the turn's settled ending did not finish")
	}
	r, ok := store.record(run.SandboxID)
	if !ok || !r.waiting() {
		t.Fatalf("the turn's box was not kept: %+v (%v)", r, ok)
	}
	return r
}

// A TURN'S KEEP SCRUBS ITS BOX OF ALL ITS LAUNCHES HANDED IT, those its own set has not
// among them, and the record then names none; where the record's set does not open the
// box is not kept.
//
// Mutations, each red: scrub of the turn's own set alone; leave the set on the record;
// keep a box whose set did not open.
func TestATurnsKeepScrubsWhatItsBoxsRecordHolds(t *testing.T) {
	t.Parallel()
	for name, opens := range map[string]bool{"a set that opens": true, "one that does not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m := keepingNode(t, 32<<30)
				kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
				if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				of := kept.Box
				if !opens {
					of = "box-other"
				}
				if err := store.Change(t.Context(), recordedNow(t, store, kept.Box), handing(boxSealed(t, rig, of, deadLaunchs))); err != nil {
					t.Fatal(err)
				}
				if got := keeps(t, rig.coordinator, settled(rig, "t3")); got != opens {
					t.Fatalf("the box was kept: %v, want %v", got, opens)
				}
				if !opens {
					return
				}
				secrets, _ := provider.keptOf(kept.Box)
				if !slices.Contains(secrets, deadLaunchs) || !slices.Contains(secrets, thisLaunchs) {
					t.Errorf("the keep scrubbed %q, want the turn's set and the record's", secrets)
				}
				if r, _ := store.record(kept.Box); r.Handed != "" || !r.waiting() || r.Turn != "t3" {
					t.Errorf("the record after the keep = %+v, want it waiting with no set", r)
				}
			})
		})
	}
}

// WHAT CAME AFTER THE TAKE IS RECORDED BEFORE THE HARNESS STARTS: the job's telemetry
// token is minted last, so one that never starts leaves a record that names it.
//
// Mutation: record it once the job has started.
func TestTheTelemetryTokenIsRecordedBeforeTheHarnessStarts(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		m.telemetry, rig.runner.Exports = testReceiver(t), true
		jobs, before := len(rig.runner.Started()), ""
		store.onHand = func(sealed string) error {
			if len(rig.runner.Started()) == jobs {
				before = sealed
			}
			return nil
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if got := rig.get("t3").SandboxID; got != kept.Box {
			t.Fatalf("the turn runs in %s, want the kept box %s", got, kept.Box)
		}
		started := rig.runner.Started()
		_, token, ok := strings.Cut(started[len(started)-1].Env[otelBoxEndpointVar], otelTokenPath)
		if !ok || token == "" {
			t.Fatal("the premise: the job was started with no telemetry token")
		}
		if !strings.Contains(before, token) {
			t.Error("the box's record did not name the telemetry token when the harness started")
		}
	})
}

// THE SET NEVER DROPS A VALUE TO FIT: past its bound the write is refused, the set as it
// was, so the value is not written into the box either; and a launch whose first set is
// past it takes no box.
//
// Mutations, each red: drop the oldest at the bound; keep the grown set though unwritten.
func TestASetPastItsBoundIsRefusedWhole(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		req := nextTurn(t, rig, logbook, "t3", base)
		req.Given = gives(Given{Secrets: []string{strings.Repeat("k", MaxHandedBytes)}})
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if r, _ := store.record(kept.Box); rig.get("t3").SandboxID == kept.Box || !reflect.DeepEqual(r, kept) {
			t.Errorf("a set past the bound took the box: %+v", r)
		}
		takenBefore(t, rig, store, kept, "t4", thisLaunchs)
		h := &launchHanded{c: rig.coordinator, store: store, read: recordedNow(t, store, kept.Box), by: "t4",
			set: HandedSecrets{Values: []string{thisLaunchs}}}
		if err := h.login(t.Context(), []string{strings.Repeat("k", MaxHandedBytes)}, nil); err == nil {
			t.Error("a value past the bound was let into the box")
		}
		if r, _ := store.record(kept.Box); !slices.Equal(h.set.Values, []string{thisLaunchs}) ||
			!slices.Equal(heldOnRecord(t, rig, r), []string{thisLaunchs}) {
			t.Errorf("the set = %q, the record's %q; want both as they were", h.set.Values, heldOnRecord(t, rig, r))
		}
	})
}

// THE NODE'S RECORDS HOLD WHAT A BOX WAS HANDED FOR ITS TAKER ALONE: the take writes it
// with the taker, against the record as it was listed; only that taker's launches change
// it, and it survives the store being opened again.
//
// Mutations, each red: take over a set the listing did not name; let another turn write it.
func TestTheNodesRecordsHoldWhatATakenBoxWasHanded(t *testing.T) {
	t.Parallel()
	everyHostRecord(t, func(t *testing.T, reopen func() NodeKeptBoxes) {
		store := reopen()
		kept := keptRecord("box-1", "t1", time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC))
		if err := store.Keep(t.Context(), kept); err != nil {
			t.Fatal(err)
		}
		if err := store.Change(t.Context(), kept, handing("early")); !errors.Is(err, errNotTaken) {
			t.Errorf("a box nobody took was handed something: %v", err)
		}
		if lost, err := store.Take(t.Context(), kept, "t2", "first"); err != nil || lost != "" {
			t.Fatalf("Take = %q, %v", lost, err)
		}
		if lost, err := store.Take(t.Context(), kept, "t2", "again"); err != nil || lost == "" {
			t.Errorf("a take by the listing of before the last take = %q, %v; want it lost", lost, err)
		}
		theirs := recordedNow(t, store, "box-1")
		theirs.TakenBy = "t9"
		if err := store.Change(t.Context(), theirs, handing("theirs")); !errors.Is(err, errNotTaken) {
			t.Errorf("another turn wrote what the box was handed: %v", err)
		}
		if err := store.Change(t.Context(), recordedNow(t, store, "box-1"), handing("second")); err != nil {
			t.Fatalf("Change: %v", err)
		}
		records, err := reopen().List(t.Context())
		if err != nil || len(records) != 1 || records[0].Handed != "second" || records[0].TakenBy != "t2" {
			t.Errorf("the records read back as %+v, %v; want t2's box handed the second set", records, err)
		}
	})
}

// A BOX TAKEN AGAIN HOLDS NOTHING OF THE UNFINISHED LAUNCH AND ALL OF THE WORK, on the
// disk itself: every file with a value it was handed is gone before this launch's login
// goes in, and what else the turn before left stands.
//
// Mutation: scrub after the login is written, which takes that out too.
func TestADirectBoxTakenAgainKeepsItsWorkAlone(t *testing.T) {
	t.Parallel()
	l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
	inBubble(t, func(t *testing.T) {
		local := newDirect(t)
		rig, logbook, _, store, _, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
		first := l.spec(continuingBase("t2", frozenReadOf(logbook, logbook.endedTurn(t, "b1", "s-base", "b1's"))))
		first.Session = runnerWrote(t, rig, first.Base, "t2", nil)
		if _, err := rig.coordinator.Launch(t.Context(), m, first); err != nil {
			t.Fatalf("launching t2: %v", err)
		}
		kept := settledKept(t, rig, store)
		home := l.home(t, local, kept.Box)
		left, work := filepath.Join(home, "conf", "server.json"), filepath.Join(home, "repo", "main.go")
		writeFile(t, left, `{"key":"`+deadLaunchs+`"}`)
		writeFile(t, work, "package main\n")
		takenBefore(t, rig, store, kept, "t3", deadLaunchs, "first") // the sign-in's own value, handed then too
		req := l.spec(nextTurn(t, rig, logbook, "t3", logbook.endedTurn(t, "t2", "s-t2", "t2's")))
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("launching t3: %v", err)
		}
		if got := rig.get("t3").SandboxID; got != kept.Box {
			t.Fatalf("the turn runs in %s, want its box %s", got, kept.Box)
		}
		if _, err := os.Lstat(left); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a file with the unfinished launch's value is still there (%v)", err)
		}
		if got := readOr(t, work); got != "package main\n" {
			t.Errorf("the work reads %q, want it untouched", got)
		}
		l.holds(t, rig, local, "t3")
	})
}

// joinsRefused is a store that, while refuse is set, adds nothing to a run's set.
type joinsRefused struct {
	PendingStore
	refuse atomic.Bool
}

func (s *joinsRefused) JoinHanded(ctx context.Context, turnID, job string, files HandedFiles,
	add func(sealed string) (next, incomplete string)) error {
	if s.refuse.Load() {
		return errRefusedCall
	}
	return s.PendingStore.JoinHanded(ctx, turnID, job, files, add)
}

// ranIn is a node whose turn has run in its box, one it made or, where taken, one its
// conversation's last turn left: the turn, its box's home, and the node's parts.
type ranIn struct {
	rig   *coordRig
	m     *Manager
	store *keptStore
	log   *conversationLog
	meter *keptMeterSpy
	turn  string
	box   string
	home  string
}

//fixedwait:bubble
func (l *linkedLaunch) ranIn(t *testing.T, taken bool) ranIn {
	t.Helper()
	local := newDirect(t)
	rig, logbook, _, store, meter, m := keepingNodeOf(t, 32<<30, func(*keepingProvider) Provider { return local })
	launch := func(turn string, base executorkeep.TurnRow) {
		t.Helper()
		req := l.spec(continuingBase(turn, frozenReadOf(logbook, base)))
		req.Session = runnerWrote(t, rig, req.Base, turn, nil)
		if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
			t.Fatalf("launching %s: %v", turn, err)
		}
	}
	launch("t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
	at := ranIn{rig: rig, m: m, store: store, log: logbook, meter: meter, turn: "t2", box: rig.get("t2").SandboxID}
	if taken {
		settledKept(t, rig, store)
		at.turn = "t3"
		launch("t3", logbook.endedTurn(t, "t2", "s-t2", "t2's"))
		if got := rig.get("t3").SandboxID; got != at.box {
			t.Fatalf("the premise: t3 runs in %s, not in the box t2 left, %s", got, at.box)
		}
	}
	at.home = l.home(t, local, at.box)
	return at
}

// again readies the turn's job to be replaced, and is the request that does.
func (l *linkedLaunch) again(t *testing.T, at ranIn) LaunchRequest {
	t.Helper()
	ran := at.rig.get(at.turn)
	at.rig.suspend(at.turn)
	if _, won, err := at.rig.pending.ClaimForResume(t.Context(), at.turn, CompletionTail(ran.LaunchID), rigLease); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	req := l.spec(launchReq(at.turn))
	req.Continue = &Continuation{SessionID: "sess-own", Brief: savePointSameBox, Told: toldBySavePoint,
		Summarized: summarizedSameBox, SummarizedTold: toldAsSummary,
		Count: &ResumedCount{Tokens: 100000}, CountAnchor: "stub"}
	return req
}

// A LAUNCH THAT GOES ON IN ITS TURN'S BOX RECORDS WHAT IT HANDS IT FIRST TOO, over
// another entry whose login lies elsewhere: from before its job starts, what the box's
// next keep reads names that login and the one before, as the box had refreshed it, beside
// the run and, for a box the turn took, on the box's record; and a token refreshed there
// is named before it is written, or kept out. Where the set cannot be written the launch
// ends, the box as its last job left it.
//
// Mutations, each red: leave the relaunch out; leave either of the two places out; go on,
// or reclaim the box, where the write failed; leave out the login taken out of the box, or
// the refreshed token; have a token that could not be recorded written.
func TestALaunchInItsTurnsBoxRecordsWhatItHandsItFirst(t *testing.T) {
	t.Parallel()
	const elsewhere, theirs = ".other/login.json", `{"token":"of-the-other-entry"}`
	for name, taken := range map[string]bool{"a box the turn made": false, "a box it took": true} {
		for how, fails := range map[string]bool{"recorded": false, "not recorded": true} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
				source := filepath.Join(t.TempDir(), "other.json")
				writeFile(t, source, theirs)
				inBubble(t, func(t *testing.T) {
					at := l.ranIn(t, taken)
					rig, jobs := at.rig, len(at.rig.runner.Started())
					req := l.again(t, at)
					rig.coordinator.frameBegins(at.turn) // THE TURN'S RESUMED FRAME makes it.
					files := map[string]string{elsewhere: source}
					req.Spec.CredentialFiles, req.Spec.CredentialRules = files, testRules(files)
					given, _ := req.Given(t.Context())
					given.SignInID = "another-sign-in"
					req.Given = gives(given)
					store := &joinsRefused{PendingStore: rig.pending}
					rig.coordinator.pending = store
					// named is what whoever scrubs the box next has to go by.
					named := func(ctx context.Context, want ...string) {
						t.Helper()
						box, err := at.m.providers[Direct].Connect(ctx, at.box)
						if err != nil {
							t.Fatalf("Connect: %v", err)
						}
						places := map[string][]string{}
						if places["the run's set"], err = rig.coordinator.scrubValues(ctx, rig.getIn(ctx, at.turn), box); err != nil {
							t.Errorf("the run's set: %v", err)
						}
						if r, _ := at.store.record(at.box); taken {
							places["the box's record"] = heldOnRecord(t, rig, r)
						}
						for place, names := range places {
							for _, value := range want {
								if !slices.Contains(names, value) {
									t.Errorf("%s names %q, want %q among them", place, names, value)
								}
							}
						}
					}
					rig.coordinator.refresh = func(ctx context.Context, _ *Manager, _ PendingRun, _ Sandbox, record RecordHanded) {
						store.refuse.Store(true)
						if err := record(ctx, "the-token-kept-out", rig.now.Add(time.Hour)); err == nil {
							t.Error("a token that could not be recorded may be written")
						}
						store.refuse.Store(false)
						if err := record(ctx, "the-refreshed-token", rig.now.Add(time.Hour)); err != nil {
							t.Errorf("recording the refreshed token: %v", err)
						}
						named(ctx, "the-refreshed-token")
						// A TOKEN ON RECORD, in one file more.
						if err := record(ctx, "the-refreshed-token", rig.now.Add(time.Hour), ".tool/token"); err != nil {
							t.Errorf("recording the token's other file: %v", err)
						}
						if part, err := rig.pending.readHanded(ctx, at.turn); err != nil ||
							!part.Files.names(".tool/token", "the-refreshed-token") {
							t.Errorf("the turn's record names the files %v (%v), want the token's other one", part.Files.Digests, err)
						}
					}
					if !fails {
						writeFile(t, filepath.Join(at.home, loginRel), `{"token":"refreshed-in-the-box"}`)
					}
					looked := false
					req.Memory = func(ctx context.Context) *HarnessMemory {
						// ITS LOGIN IS IN, its job not started: the engine may end here.
						looked = true
						if got := readOr(t, filepath.Join(at.home, elsewhere)); got != theirs {
							t.Errorf("the premise: the box holds %q, not the other entry's login", got)
						}
						named(ctx, "first", "refreshed-in-the-box", "of-the-other-entry")
						return nil
					}
					store.refuse.Store(fails)
					_, err := rig.coordinator.Launch(t.Context(), at.m, req)
					if !fails {
						if err != nil || !looked || rig.get(at.turn).SandboxID != at.box {
							t.Errorf("the launch went on in %s (%v), want the turn's box %s", rig.get(at.turn).SandboxID, err, at.box)
						}
						return
					}
					if !errors.Is(err, errUnrecorded) || len(rig.runner.Started()) != jobs {
						t.Errorf("the launch ended with %v, %d jobs started; want it ended by the write, none started",
							err, len(rig.runner.Started())-jobs)
					}
					if _, err = os.Lstat(filepath.Join(at.home, elsewhere)); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the other entry's login is in the box (%v)", err)
					}
					if got := readOr(t, filepath.Join(at.home, loginRel)); got != firstLogin {
						t.Errorf("the box holds the login %q, want its last job's as it was", got)
					}
				})
			})
		}
	}
}

// A SET A TURN'S BOX OUTGREW ENDS NO LAUNCH: the turn goes on in its box, and the box is
// not kept, whatever its next job hands it, since the box still holds the rest. The log
// names the bound, and the conversation's next turn is told its box was not kept.
//
// Mutations, each red: end the launch; keep the set as it was before; name no bound.
func TestABoxHandedMoreThanASetHoldsIsNotKept(t *testing.T) {
	for name, taken := range map[string]bool{"a box the turn made": false, "a box it took": true} {
		t.Run(name, func(t *testing.T) {
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				logs := captureLogs(t)
				at := l.ranIn(t, taken)
				req := l.again(t, at)
				at.rig.coordinator.frameBegins(at.turn)
				given, _ := req.Given(t.Context())
				given.Secrets = []string{strings.Repeat("k", MaxHandedBytes)}
				req.Given = gives(given)
				if _, err := at.rig.coordinator.Launch(t.Context(), at.m, req); err != nil {
					t.Fatalf("Launch: %v", err)
				}
				if got := at.rig.get(at.turn).SandboxID; got != at.box {
					t.Fatalf("the launch went on in %s, want the turn's box %s", got, at.box)
				}
				// AND A JOB THAT HANDS IT LITTLE after that one, whose set names no more.
				if _, err := at.rig.coordinator.Launch(t.Context(), at.m, l.again(t, at)); err != nil {
					t.Fatalf("the launch after it: %v", err)
				}
				if got := at.rig.get(at.turn).SandboxID; got != at.box {
					t.Fatalf("the launch after it went on in %s, want the turn's box %s", got, at.box)
				}
				if r, _ := at.store.record(at.box); taken {
					_, err := at.rig.coordinator.openBoxHanded(r)
					if !errors.Is(err, ErrHandedUnknown) || !strings.Contains(err.Error(), handedOverflowed) {
						t.Errorf("the box's record opens (%v), want it refused for its bound", err)
					}
				}
				if keeps(t, at.rig.coordinator, settled(at.rig, at.turn)) {
					t.Error("the box was kept")
				}
				if !slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
					return strings.Contains(line, "sandbox_box_not_kept") && strings.Contains(line, handedOverflowed)
				}) {
					t.Errorf("no line says the box was not kept for its bound: %s", logs.String())
				}
				finish(t, at.rig, at.turn)
				at.rig.coordinator.syncSeat(t.Context(), "swe")
				launchBase(t, at.rig, at.m, at.log, "t9", at.log.endedTurn(t, at.turn, "s-end", "its own"), nil)
				started, counted := at.rig.runner.Started(), at.meter.said()
				if got := started[len(started)-1].Brief; got != leadWords["Replaced"] {
					t.Errorf("the next turn was handed %q, want the lead of a box replaced", got)
				}
				if got := counted[len(counted)-1]; got != "fresh/"+string(executorkeep.BoxUnkept) {
					t.Errorf("the next turn's box was counted %q, want not kept", got)
				}
			})
		})
	}
}

// EVERY FIELD THAT CARRIES WORDS INTO A BOX SAYS WHETHER THEY ARE A SECRET'S, so one
// added later is either in the set the box is scrubbed of or says why it need not be.
//
// Mutation: add a field holding text to any of the types.
func TestEveryFieldALaunchHandsItsBoxIsAccountedFor(t *testing.T) {
	t.Parallel()
	const (
		inSet   = "in the set"
		ids     = "an id, a name or a setting of the engine's"
		prose   = "text for the model, no credential position"
		scrubed = "scrubbed as it was taken"
		paths   = "paths and rules, no value"
		homed   = "paths, and what a credential beside one is made of is in the set"
		signIn  = "an address, a name and a file's path, and what the file holds is in the set"
		url     = "holds the opening's token, which is in the set"
		inner   = "never written into a box"
	)
	for _, tc := range []struct {
		of    any
		table map[string]string
	}{
		{Opening{}, map[string]string{"Servers": inSet, "Token": inSet, "Steer": url, "Hold": url, "Memory": url,
			"SkillLoads": url, "Prompts": ids, "Browser": url, "Fresh": inSet}},
		{Given{}, map[string]string{"Env": inSet, "Setup": inSet, "MCPServers": inSet, "Secrets": inSet, "Issued": inner, "Minted": inner,
			"IssuedFiles": paths, "SignInID": ids,
			"EntryVars": ids, "HomePaths": homed, "OwnFolder": paths, "GitHosts": signIn}},
		{MCPServer{}, map[string]string{"Name": ids, "Transport": ids, "Command": ids, "Args": ids, "Env": inSet,
			"URL": inSet, "Headers": inSet, "Secrets": inSet, "Description": prose, "Tools": ids}},
		{Wiring{}, map[string]string{"MCPServers": inSet, "Steer": url, "Hold": url, "SkillLoads": url, "Browser": url,
			"MemorySaves": url}},
		{Spec{}, map[string]string{"Placement": ids, "Harness": ids, "TurnID": ids, "Seat": ids, "Conversation": ids,
			"Check": ids, "Env": inSet, "CredentialFiles": inSet, "CredentialRules": paths, "LoginPaths": paths,
			"AddressFiles": paths, "Naming": ids, "Secrets": inSet, "Issued": ids, "Repos": ids}},
		{LaunchRequest{}, map[string]string{"Turn": ids, "System": prose, "Brief": prose, "Handover": prose,
			"Task": prose, "Label": prose, "Ask": prose, "Spec": inSet, "Skills": prose, "Model": ids, "Effort": ids,
			"MemoryAuthors": ids, "GitHubMirrors": paths, "Browser": ids, "AutoMode": prose, "ProviderKey": ids, "Fleet": ids, "Entry": ids,
			"Continue": scrubed, "BriefRead": ids, "Session": scrubed, "NotContinued": ids, "FreshOwn": prose, "Base": scrubed,
			"SteerSeat": inner, "BriefNotes": prose, "BriefWakes": prose, "RetoldNotes": prose, "ToldAgain": ids,
			"HandedNotes": prose, "CodeHolds": ids, "CodeFloor": ids, "CodeCeiling": ids, "CodeWorkingFor": ids,
			"Emails": inner, "EmailSight": inner}},
	} {
		of := reflect.TypeOf(tc.of)
		seen := map[string]bool{}
		for i := range of.NumField() {
			f := of.Field(i)
			if !f.IsExported() || !holdsText(f.Type, map[reflect.Type]bool{}) {
				continue
			}
			seen[f.Name] = true
			if tc.table[f.Name] == "" {
				t.Errorf("%s.%s can carry text into a box: have handedSecrets hold it, or say here why it is no secret", of, f.Name)
			}
		}
		for name := range tc.table {
			if !seen[name] {
				t.Errorf("%s has no field %s that holds text", of, name)
			}
		}
	}
}

// holdsText reports whether a value of typ can hold a string or bytes.
func holdsText(typ reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[typ] {
		return false
	}
	seen[typ] = true
	switch typ.Kind() {
	case reflect.String, reflect.Interface:
		return true
	case reflect.Slice, reflect.Array:
		return typ.Elem().Kind() == reflect.Uint8 || holdsText(typ.Elem(), seen)
	case reflect.Pointer:
		return holdsText(typ.Elem(), seen)
	case reflect.Map:
		return holdsText(typ.Key(), seen) || holdsText(typ.Elem(), seen)
	case reflect.Struct:
		for i := range typ.NumField() {
			if holdsText(typ.Field(i).Type, seen) {
				return true
			}
		}
	}
	return false
}

// THE JOB'S SET STANDS FROM THE WRITE THAT NAMES ITS BOX, before its process starts: an
// engine gone right then leaves a box its next reader can scrub of all it was handed, for
// a turn's first launch and for one its resumed frame makes in the turn's own box.
//
// Mutation, red for either: write the set only once the job has a command.
func TestAJobsSetStandsBeforeItsProcessStarts(t *testing.T) {
	t.Parallel()
	for name, relaunch := range map[string]bool{"a first launch": false, "a relaunch in its box": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, relaunch)
				rig, turn := at.rig, at.turn
				var req LaunchRequest
				if relaunch {
					req = l.again(t, at)
					rig.coordinator.frameBegins(turn)
				} else {
					settledKept(t, rig, at.store)
					turn = "t3"
					req = l.spec(nextTurn(t, rig, at.log, turn, at.log.endedTurn(t, "t2", "s-t2", "t2's")))
				}
				given, _ := req.Given(t.Context())
				given.Secrets = []string{thisLaunchs}
				req.Given = gives(given)
				looked := false
				rig.runner.Begun = func(ctx context.Context) {
					looked = true
					run := rig.getIn(ctx, turn)
					sealed, err := rig.pending.Handed(ctx, run)
					if err != nil || run.SandboxID != at.box || run.CommandID != "" {
						t.Fatalf("as its process is about to start the row names box %q, command %q, and its set reads %v; "+
							"want %q, none and no error", run.SandboxID, run.CommandID, err, at.box)
					}
					raw, err := rig.coordinator.keep.OpenHanded(turn, sealed)
					if err != nil {
						t.Fatalf("its set does not open: %v", err)
					}
					set, err := decodeHanded(raw)
					if err != nil || !slices.Contains(set.Values, thisLaunchs) || !slices.Contains(set.Values, "first") {
						t.Errorf("its set names %q (%v), want this launch's value and its login's", set.Values, err)
					}
				}
				if _, err := rig.coordinator.Launch(t.Context(), at.m, req); err != nil || !looked {
					t.Fatalf("Launch = %v, looked %v", err, looked)
				}
			})
		})
	}
}

// recordedNow is store's record of box as it stands.
func recordedNow(t *testing.T, store KeptBoxes, box string) KeptBox {
	t.Helper()
	records, err := store.List(t.Context())
	i := slices.IndexFunc(records, func(r KeptBox) bool { return r.Box == box })
	if err != nil || i < 0 {
		t.Fatalf("the records %+v, %v hold none of %s", records, err, box)
	}
	return records[i]
}

// handing has a record hold handed as what its box was handed.
func handing(handed string) func(*KeptBox) {
	return func(r *KeptBox) { r.Handed = handed }
}

// joinsNth has at decide each addition to a run's set by its number, counted from one: an
// error refuses it.
type joinsNth struct {
	PendingStore
	calls atomic.Int32
	at    func(n int32) error
}

func (s *joinsNth) JoinHanded(ctx context.Context, turnID, job string, files HandedFiles,
	add func(sealed string) (next, incomplete string)) error {
	if err := s.at(s.calls.Add(1)); err != nil {
		return err
	}
	return s.PendingStore.JoinHanded(ctx, turnID, job, files, add)
}

// namedFor is every value whoever scrubs the box at ran in goes by: its run's set and, where
// the turn took it, its record's.
func (at ranIn) namedFor(ctx context.Context, t *testing.T) []string {
	t.Helper()
	box, err := at.m.providers[Direct].Connect(ctx, at.box)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	values, err := at.rig.coordinator.scrubValues(ctx, at.rig.getIn(ctx, at.turn), box)
	if err != nil {
		t.Errorf("the run's set: %v", err)
	}
	records, err := at.store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := at.rig.coordinator.recordedHanded(records, at.turn, at.box)
	if err != nil {
		t.Errorf("the box's record: %v", err)
	}
	return append(values, recorded...)
}

// A RELAUNCH WHOSE SET IS REFUSED ENDS THERE, though a later write would be taken: whether
// one follows depends on what changes in the box.
//
// Mutation: go on where the first write failed.
func TestARelaunchWhoseSetIsRefusedEnds(t *testing.T) {
	t.Parallel()
	for name, taken := range map[string]bool{"a box the turn made": false, "a box it took": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, taken)
				req, jobs := l.again(t, at), len(at.rig.runner.Started())
				at.rig.coordinator.frameBegins(at.turn)
				at.rig.coordinator.pending = &joinsNth{PendingStore: at.rig.pending, at: func(n int32) error {
					if n == 1 {
						return errRefusedCall
					}
					return nil
				}}
				_, err := at.rig.coordinator.Launch(t.Context(), at.m, req)
				if !errors.Is(err, errUnrecorded) || len(at.rig.runner.Started()) != jobs {
					t.Errorf("the launch = %v, %d jobs started; want it ended by the write, none started", err,
						len(at.rig.runner.Started())-jobs)
				}
			})
		})
	}
}

const inBoxRefresh = "refreshed-in-the-box"

// A LOGIN IS NAMED BEFORE IT IS TAKEN OUT OF ITS TURN'S BOX, as the box refreshed it: where
// that cannot be recorded the launch ends with the login still in the box and the host's
// as it was, and the next launch names it, so the box's keep finds each copy of it.
//
// Mutations, each red: name it once it is out; go on where the write failed.
func TestALoginIsNamedBeforeItIsTakenOut(t *testing.T) {
	t.Parallel()
	for name, taken := range map[string]bool{"a box the turn made": false, "a box it took": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			source := filepath.Join(t.TempDir(), "other.json")
			writeFile(t, source, `{"token":"of-the-other-entry"}`)
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, taken)
				rig, copied := at.rig, filepath.Join(at.home, "notes", "copy.txt")
				refreshed := `{"token":"` + inBoxRefresh + `"}`
				writeFile(t, filepath.Join(at.home, loginRel), refreshed)
				writeFile(t, copied, "Authorization: Bearer "+inBoxRefresh+"\n")
				req, shared := l.again(t, at), readOr(t, l.shared)
				rig.coordinator.frameBegins(at.turn)
				files := map[string]string{loginRel: source}
				req.Spec.CredentialFiles, req.Spec.CredentialRules = files, testRules(files)
				given, _ := req.Given(t.Context())
				given.SignInID = "another-sign-in"
				req.Given = gives(given)
				// THE SECOND ALONE: the first records what the launch brings.
				rig.coordinator.pending = &joinsNth{PendingStore: rig.pending, at: func(n int32) error {
					if n == 2 {
						return errRefusedCall
					}
					return nil
				}}
				if _, err := rig.coordinator.Launch(t.Context(), at.m, req); !errors.Is(err, errUnrecorded) {
					t.Fatalf("Launch = %v, want it ended by the write", err)
				}
				if got := readOr(t, filepath.Join(at.home, loginRel)); got != refreshed {
					t.Errorf("the box holds the login %q, want it as it was", got)
				}
				if got := readOr(t, l.shared); got != shared {
					t.Errorf("the host's login is %q, want it as it was, %q", got, shared)
				}
				if _, err := rig.coordinator.Launch(t.Context(), at.m, req); err != nil {
					t.Fatalf("the next launch: %v", err)
				}
				if got := rig.get(at.turn).SandboxID; got != at.box || !slices.Contains(at.namedFor(t.Context(), t), inBoxRefresh) {
					t.Errorf("the next launch runs in %s, naming %q; want the turn's box %s and the login taken out", got,
						at.namedFor(t.Context(), t), at.box)
				}
				if !keeps(t, rig.coordinator, settled(rig, at.turn)) {
					t.Fatal("the box was not kept")
				}
				if _, err := os.Lstat(copied); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the kept home has a copy of the login taken out (%v)", err)
				}
			})
		})
	}
}

// AN AGENT THAT SIGNS IN ITSELF NOW leaves its entry's login named all the same, from before
// its job starts, when the engine may end and the host's login move on.
//
// Mutation: name the login only where another goes in.
func TestALoginAnAgentsOwnSignInReplacesIsNamed(t *testing.T) {
	t.Parallel()
	for name, taken := range map[string]bool{"a box the turn made": false, "a box it took": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, taken)
				writeFile(t, filepath.Join(at.home, loginRel), `{"token":"`+inBoxRefresh+`"}`)
				req := l.again(t, at)
				at.rig.coordinator.frameBegins(at.turn)
				given, _ := req.Given(t.Context())
				given.SignInID, given.NoLogin = NoSignIn, true
				req.Given = gives(given)
				looked := false
				req.Memory = func(ctx context.Context) *HarnessMemory {
					looked = true
					writeFile(t, l.shared, `{"token":"refreshed-since"}`)
					if _, err := os.Lstat(filepath.Join(at.home, loginRel)); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the premise: the entry's login is in the box still (%v)", err)
					}
					if got := at.namedFor(ctx, t); !slices.Contains(got, inBoxRefresh) {
						t.Errorf("before its job starts the box is named %q, want the login taken out among them", got)
					}
					return nil
				}
				if _, err := at.rig.coordinator.Launch(t.Context(), at.m, req); err != nil || !looked {
					t.Fatalf("Launch = %v, looked at %v", err, looked)
				}
			})
		})
	}
}

// A COPY OF A LOGIN AT ITS OLD PLACE IS NAMED BEFORE IT GOES, and stays where it cannot be.
//
// Mutation: take the copy out untold.
func TestACopyAtALoginsOldPlaceIsNamedBeforeItGoes(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]error{"recorded": nil, "not recorded": errUnrecorded} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := replacedLink(t, firstLogin)
			named := false
			b.Sandbox.(loginHolder).TellLogins(func(_ context.Context, values []string, _ error) error {
				if slices.Contains(values, "first") {
					named = true
					if !inHome(b, "dot.json") {
						t.Error("the copy is out of the box before it is named")
					}
				}
				return refused
			})
			_, err := b.hold(t, b.files, false)
			if !errors.Is(err, refused) || !named || inHome(b, "dot.json") != (refused != nil) {
				t.Errorf("the relaunch: %v, the copy named %v and there still %v; want it gone only once recorded", err, named,
					inHome(b, "dot.json"))
			}
		})
	}
}

// A RECORD A LATER BUILD WROTE IS NEVER WRITTEN AS THIS BUILD'S: not by a take, a launch's
// set, a relaunch in the box or its turn's end, which keeps no such box.
//
// Mutations, each red: have a take, or a set's write, pass over the build; keep the box;
// have the relaunch write the record.
func TestALaterBuildsRecordIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	everyHostRecord(t, func(t *testing.T, reopen func() NodeKeptBoxes) {
		store := reopen()
		kept := keptRecord("box-1", "t1", time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC))
		if err := store.Keep(t.Context(), kept); err != nil {
			t.Fatal(err)
		}
		rewritten := func(taker string) KeptBox {
			writeLater(t, store, "box-1", taker)
			records, err := reopen().List(t.Context())
			if err != nil || len(records) != 1 || !records[0].newer() {
				t.Fatalf("the premise: the records read %+v, %v; want a later build's", records, err)
			}
			return records[0]
		}
		if lost, err := store.Take(t.Context(), rewritten(""), "t2", "set"); err != nil || lost == "" {
			t.Errorf("a take of a later build's record = %q, %v; want it lost", lost, err)
		}
		rewritten("t2")
		if err := store.Change(t.Context(), recordedNow(t, store, "box-1"), handing("set")); !errors.Is(err, errLaterBuild) {
			t.Errorf("a set written over a later build's record: %v", err)
		}
		if records, err := reopen().List(t.Context()); err != nil || !records[0].newer() || records[0].Handed != "" {
			t.Errorf("the record is %+v, %v; want it as the later build left it", records, err)
		}
	})
	for name, relaunch := range map[string]bool{"at the turn's end": false, "at a relaunch": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, true)
				writeLater(t, at.store, at.box, "")
				before, _ := at.store.record(at.box)
				if relaunch {
					req := l.again(t, at)
					at.rig.coordinator.frameBegins(at.turn)
					if _, err := at.rig.coordinator.Launch(t.Context(), at.m, req); err != nil {
						t.Fatalf("Launch: %v", err)
					}
				} else if keeps(t, at.rig.coordinator, settled(at.rig, at.turn)) {
					t.Error("the box was kept")
				}
				if r, _ := at.store.record(at.box); !reflect.DeepEqual(r, before) {
					t.Errorf("the record is %+v, want it as the later build left it, %+v", r, before)
				}
			})
		})
	}
}

// writeLater has a later build write the record of box in store, for taker where it is not "".
func writeLater(t *testing.T, store NodeKeptBoxes, box, taker string) {
	t.Helper()
	switch s := store.(type) {
	case *keptStore:
		s.mu.Lock()
		defer s.mu.Unlock()
		r := s.boxes[box]
		r.Version, r.TakenBy = keptRecordVersion+1, cmp.Or(taker, r.TakenBy)
		s.boxes[box] = r
	case *KeptFiles:
		path := filepath.Join(s.dir, box+keptExt)
		raw, err := os.ReadFile(path)
		var record map[string]any
		if err == nil {
			err = json.Unmarshal(raw, &record)
		}
		if err != nil {
			t.Fatal(err)
		}
		record["Version"] = keptRecordVersion + 1
		if taker != "" {
			record["TakenBy"] = taker
		}
		if raw, err = json.Marshal(record); err == nil {
			err = os.WriteFile(path, raw, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("no later build writes a %T", store)
	}
}

// A TURN'S NEW BOX IS KEPT WHATEVER THE RECORD OF THE ONE IT COULD NOT TAKE SAYS: its end
// asks for the box it leaves, and no other.
//
// Mutation: ask for every record the turn took.
func TestATurnsNewBoxIsKeptBesideOneItCouldNotTake(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		if lost, err := store.Take(t.Context(), kept, "t3", boxSealed(t, rig, "box-other", deadLaunchs)); err != nil || lost != "" {
			t.Fatalf("Take = %q, %v", lost, err)
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, nextTurn(t, rig, logbook, "t3", base)); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		if got := rig.get("t3").SandboxID; got == kept.Box {
			t.Fatalf("the premise: the turn runs in %s, whose record does not open", got)
		}
		if !keeps(t, rig.coordinator, settled(rig, "t3")) {
			t.Error("the turn's new box was not kept")
		}
	})
}

// A NEW BOX'S SEED IS RECORDED FOR NO OTHER BOX: where the turn's last one is gone, what the
// new one is seeded with is not its record's to hold, nor its last job's.
//
// Mutations, each red: let the old box's record go once the new box is made, or its job.
func TestANewBoxsSeedIsNotRecordedForTheLastOne(t *testing.T) {
	t.Parallel()
	l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
	inBubble(t, func(t *testing.T) {
		at := l.ranIn(t, true)
		req := l.again(t, at)
		at.rig.coordinator.frameBegins(at.turn)
		at.rig.coordinator.pending = &joinsNth{PendingStore: at.rig.pending, at: func(n int32) error {
			if n > 1 {
				return errRefusedCall
			}
			// RECORDED FOR THE LAST BOX, which then goes, the login moving on: nothing more is
			// written on its record or beside its job.
			at.store.onHand = func(string) error { return errRefusedCall }
			writeFile(t, l.shared, `{"token":"refreshed-since"}`)
			return at.m.providers[Direct].Kill(t.Context(), at.box)
		}}
		if _, err := at.rig.coordinator.Launch(t.Context(), at.m, req); err != nil {
			t.Fatalf("Launch = %v, want it on in a new box", err)
		}
		if got := at.rig.get(at.turn).SandboxID; got == at.box {
			t.Errorf("the turn runs in %s, which is gone", got)
		}
	})
}

// A TURN GOES ON IN ITS OWN BOX, and writes nothing on the record of the one it could not take,
// though that record names it as the taker and opens; one that does not read ends no launch.
//
// Mutations: have a relaunch rejoin any record of its turn; end it for another box's record.
func TestARelaunchWritesNoOtherBoxsRecord(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, store, _, m := keepingNode(t, 32<<30)
		kept, base := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-b1", "b1's"))
		first := nextTurn(t, rig, logbook, "t3", base)
		if lost, err := store.Take(t.Context(), kept, "t3", boxSealed(t, rig, "box-other", deadLaunchs)); err != nil || lost != "" {
			t.Fatalf("Take = %q, %v", lost, err)
		}
		if _, err := rig.coordinator.Launch(t.Context(), m, first); err != nil {
			t.Fatalf("Launch: %v", err)
		}
		ran := rig.get("t3")
		if err := store.Change(t.Context(), recordedNow(t, store, kept.Box), handing(boxSealed(t, rig, kept.Box, deadLaunchs))); err != nil {
			t.Fatal(err)
		}
		before := recordedNow(t, store, kept.Box)
		rig.suspend("t3")
		if _, won, err := rig.pending.ClaimForResume(t.Context(), "t3", CompletionTail(ran.LaunchID), rigLease); err != nil || !won {
			t.Fatalf("ClaimForResume = %v, %v", won, err)
		}
		rig.coordinator.frameBegins("t3")
		defer rig.coordinator.frameEnds("t3")
		again := launchReq("t3")
		again.Spec, again.Given = first.Spec, gives(Given{Secrets: []string{thisLaunchs, "sk-of-the-relaunch"}})
		again.Continue = &Continuation{SessionID: "sess-own", Brief: savePointSameBox}
		store.mu.Lock()
		store.unread = "box-of-another"
		store.mu.Unlock()
		if _, err := rig.coordinator.Launch(t.Context(), m, again); err != nil {
			t.Fatalf("the relaunch: %v", err)
		}
		store.mu.Lock()
		store.unread = ""
		store.mu.Unlock()
		if got := rig.get("t3").SandboxID; ran.SandboxID == kept.Box || got != ran.SandboxID {
			t.Errorf("the relaunch runs in %s, want the turn's own box %s", got, ran.SandboxID)
		}
		if r := recordedNow(t, store, kept.Box); !reflect.DeepEqual(r, before) {
			t.Errorf("the other box's record is %+v, want it as it was, %+v", r, before)
		}
	})
}

// A BOX WHOSE LOGIN IS OUT TAKES NO FURTHER JOB where the next one cannot be recorded: the
// launch ends, and the turn goes on in a new box, since nothing in this one says any more
// which login its last job signed in by.
//
// Mutation: answer the login taken out as no change.
func TestABoxWhoseNextLoginIsRefusedIsNotContinuedIn(t *testing.T) {
	t.Parallel()
	for name, taken := range map[string]bool{"a box the turn made": false, "a box it took": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			source := filepath.Join(t.TempDir(), "other.json")
			writeFile(t, source, `{"token":"of-the-other-entry"}`)
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, taken)
				req, files := l.again(t, at), map[string]string{loginRel: source}
				at.rig.coordinator.frameBegins(at.turn)
				req.Spec.CredentialFiles, req.Spec.CredentialRules = files, testRules(files)
				given, _ := req.Given(t.Context())
				given.SignInID = "another-sign-in"
				req.Given = gives(given)
				joins := &joinsNth{PendingStore: at.rig.pending, at: func(n int32) error {
					switch n {
					case 2: // THE OLD LOGIN, named as it goes: the new one changes on the host meanwhile
						writeFile(t, source, `{"token":"moved-on-since"}`)
					case 3:
						return errRefusedCall
					}
					return nil
				}}
				at.rig.coordinator.pending = joins
				if _, err := at.rig.coordinator.Launch(t.Context(), at.m, req); !errors.Is(err, errUnrecorded) || joins.calls.Load() != 3 {
					t.Fatalf("Launch = %v after %d writes, want it ended by the third", err, joins.calls.Load())
				}
				if _, err := os.Stat(at.home); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the box is still there (%v), its login out and none in", err)
				}
			})
		})
	}
}

// A LOGIN THAT CANNOT BE READ HAS THE SET MARKED BEFORE IT IS TAKEN OUT, since nothing names
// what it held: refused, it stays.
//
// Mutation: tell the launch of the values alone.
func TestALoginThatCannotBeReadIsToldBeforeItGoes(t *testing.T) {
	t.Parallel()
	const other = "other.json"
	for name, refused := range map[string]error{"recorded": nil, "not recorded": errUnrecorded} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := movedBox(t, "true")
			writeHome(t, b, other, strings.Repeat("x", 2<<20)) // PAST WHAT A LOGIN'S READ TAKES
			told := false
			b.Sandbox.(loginHolder).TellLogins(func(_ context.Context, _ []string, unread error) error {
				if told = told || unread != nil; told && !inHome(b, other) {
					t.Error("the login is out before it is told")
				}
				return refused
			})
			_, err := b.Sandbox.(loginHolder).DropLogin(t.Context(), wholeFiles(other))
			if !errors.Is(err, refused) || !told || inHome(b, other) != (refused != nil) {
				t.Errorf("DropLogin = %v, told %v, the file there still %v", err, told, inHome(b, other))
			}
		})
	}
}

// A SET SHORT OF A LOGIN NOBODY COULD READ IS MARKED WHEREVER IT IS KEPT: no capture is
// scrubbed by it, and the box is not kept.
//
// Mutation: mark the run's alone, or the record's.
func TestASetShortOfAnUnreadLoginIsMarked(t *testing.T) {
	t.Parallel()
	l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
	inBubble(t, func(t *testing.T) {
		at := l.ranIn(t, true)
		run, h := at.rig.get(at.turn), &launchHanded{c: at.rig.coordinator}
		if err := h.rejoins(t.Context(), at.m, at.turn, PriorBox{SandboxID: at.box, Placement: string(Direct), Job: run.LaunchID}); err != nil {
			t.Fatal(err)
		}
		if err := h.login(t.Context(), nil, errors.New("too large")); err != nil {
			t.Fatalf("login: %v", err)
		}
		if _, err := at.rig.pending.Handed(t.Context(), run); !errors.Is(err, ErrHandedIncomplete) {
			t.Errorf("the run's set = %v, want it marked", err)
		}
		if r, _ := at.store.record(at.box); r.Handed != unheld {
			t.Errorf("the box's record holds %q, want it marked", r.Handed)
		}
		if keeps(t, at.rig.coordinator, settled(at.rig, at.turn)) {
			t.Error("the box was kept")
		}
	})
}

// WHAT A TURN'S END READS IN ITS BOX IS ON RECORD BEFORE THE LOGIN GOES, so that a keep begun
// again after an engine's end finds it.
//
// Mutation: hold what was read in memory alone.
func TestAKeepRecordsWhatItReadBeforeItTakesTheLoginOut(t *testing.T) {
	t.Parallel()
	l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
	inBubble(t, func(t *testing.T) {
		at := l.ranIn(t, false)
		refreshed, there := `{"token":"`+inBoxRefresh+`"}`, ""
		writeFile(t, filepath.Join(at.home, loginRel), refreshed)
		at.rig.coordinator.pending = &joinsNth{PendingStore: at.rig.pending, at: func(int32) error {
			there = readOr(t, filepath.Join(at.home, loginRel))
			return nil
		}}
		run := settled(at.rig, at.turn)
		if !keeps(t, at.rig.coordinator, run) {
			t.Fatal("the box was not kept")
		}
		sealed, err := at.rig.pending.Handed(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := at.rig.coordinator.keep.OpenHanded(at.turn, sealed)
		if err != nil {
			t.Fatal(err)
		}
		if set, err := decodeHanded(raw); err != nil || !slices.Contains(set.Values, inBoxRefresh) || there != refreshed {
			t.Errorf("the run's set %q (%v) was grown with the login %q in the box", set.Values, err, there)
		}
	})
}

// cutKeeper is a direct cell whose first keep is cut once the box's login is out of it.
type cutKeeper struct {
	*Local
	cut func() // what goes on until the next keep, nil once it was cut
}

func (k *cutKeeper) KeepBox(ctx context.Context, id string, secrets []string, handing Handing) (KeptFacts, error) {
	if k.cut == nil {
		return k.Local.KeepBox(ctx, id, secrets, handing)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	k.loginStep = func(step string) {
		if step == loginRecordRemoved {
			cancel()
		}
	}
	_, err := k.Local.KeepBox(ctx, id, secrets, handing)
	k.loginStep = nil
	k.cut()
	k.cut = nil
	return KeptFacts{}, Because(WhyProviderUnavailable, err)
}

// A LOGIN RENEWED AS THE KEEP BEGAN IS KNOWN TO THE KEEP MADE AGAIN: the box renews it after the
// turn's end read it, the login goes, and the keep is cut before its scan; the next keep still
// removes each copy of the renewed value, the host's login having moved on since or not.
//
// Mutation: leave what the login held as it went in the cut keep's memory.
func TestAKeepMadeAgainKnowsTheLoginTheLastOneTookOut(t *testing.T) {
	t.Parallel()
	const late = "renewed-as-the-keep-began"
	for name, moved := range map[string]bool{"the host's login as it was written back": false, "it moved on since": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLinkedLaunch(t, Direct, linkedLogins["no link"])
			inBubble(t, func(t *testing.T) {
				at := l.ranIn(t, false)
				cell := &cutKeeper{Local: at.m.providers[Direct].(*Local)}
				cell.cut = func() {
					if got := readOr(t, l.shared); !strings.Contains(got, late) {
						t.Errorf("the premise: the host's login is %q, not the one written back", got)
					}
					if moved {
						writeFile(t, l.shared, `{"token":"of-another-renewal"}`)
					}
				}
				at.m.providers[Direct] = cell
				copied := filepath.Join(at.home, "notes", "copy.txt")
				at.rig.coordinator.pending = &joinsNth{PendingStore: at.rig.pending, at: func(n int32) error {
					if n == 1 {
						writeFile(t, filepath.Join(at.home, loginRel), `{"token":"`+late+`"}`)
						writeFile(t, copied, "Authorization: Bearer "+late+"\n")
					}
					return nil
				}}
				run := settled(at.rig, at.turn)
				if kept, err := at.rig.coordinator.keepBox(t.Context(), run); kept || !errors.Is(err, errKeepUnlooked) {
					t.Fatalf("the premise: the first keep = %v, %v, want it cut", kept, err)
				}
				if _, err := os.Lstat(filepath.Join(at.home, loginRel)); !errors.Is(err, fs.ErrNotExist) || readOr(t, copied) == "" {
					t.Fatalf("the premise: the login is out (%v), and the copy of it still there", err)
				}
				if !keeps(t, at.rig.coordinator, run) {
					t.Fatal("the box was not kept")
				}
				if _, err := os.Lstat(copied); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the kept home has a copy of the login the cut keep took out (%v)", err)
				}
			})
		})
	}
}
