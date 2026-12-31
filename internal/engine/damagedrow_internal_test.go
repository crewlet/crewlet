package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// damagesRow leaves body under domain's trim row, as something other than the engine would.
func damagesRow(t *testing.T, back *Backends, domain, body string) {
	t.Helper()
	if _, err := rowsBucket(t, back).Put(t.Context(), coord.FloorKey(domain), []byte(body)); err != nil {
		t.Fatalf("damage %s's row: %v", domain, err)
	}
	if _, _, err := back.Fleet.Floor(t.Context(), domain); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Fatalf("the premise: %s's row reads (%v)", domain, err)
	}
}

// removesRow removes domain's trim row, as somebody would by hand.
func removesRow(t *testing.T, back *Backends, domain string) {
	t.Helper()
	if err := rowsBucket(t, back).Purge(t.Context(), coord.FloorKey(domain)); err != nil {
		t.Fatalf("remove %s's row: %v", domain, err)
	}
}

// trimsAs is a retention of e's under another name than its own loop's, so a row says which of them wrote it.
func trimsAs(e *Engine, node string) *retention {
	s := e.core.Load().log
	return onDutysClock(&retention{fleet: e.backends.Fleet, state: s, db: e.backends.Store, nodeID: node,
		estate: func() statelog.ReadEstate { return s.estate().Reader() }})
}

// ticksOne is r's tick on one log.
func ticksOne(t *testing.T, r *retention, running *runningLog) error {
	t.Helper()
	shared, err := r.read(t.Context())
	if err != nil {
		t.Fatalf("read the tick's inputs: %v", err)
	}
	return trimLog(t.Context(), r, running, shared)
}

// A NODE STARTS BESIDE A DAMAGED TRIM ROW, and its own first trim writes that row anew, with nobody's help: alone on a
// broker that opens no port, nobody could give any.
//
// Mutations: end the start over the row; have the trim refuse it.
func TestANodeAloneStartsBesideADamagedTrimRowAndMendsIt(t *testing.T) {
	t.Parallel()
	tracker, days := worklet.Domain{}.Name(), usage.Domain{}.Name()
	for name, tc := range map[string]struct{ domain, body string }{
		"no JSON":                   {tracker, `{"domain":`},
		"a field of another form":   {tracker, `{"domain":"tracker","floor":{"at":1}}`},
		"another log's row":         {tracker, `{"domain":"` + days + `","floor":7}`},
		"the usage log's, no JSON":  {days, `{`},
		"the usage log's, a list's": {days, `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			readsOne(t, e.core.Load().log.Domain(tracker))
			e.Stop(context.Background())
			damagesRow(t, n.back, tc.domain, tc.body)

			again, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
			if err != nil {
				t.Fatalf("the start ends: %v", err)
			}
			t.Cleanup(func() { again.Stop(context.Background()) })
			waitUntil(t, 60*time.Second, "the node to admit seats again", hydrated(t, again))
			waitUntil(t, 30*time.Second, "its trim to write the row anew", func() bool {
				row, found, err := n.back.Fleet.Floor(t.Context(), tc.domain)
				return err == nil && found && row.Domain == tc.domain && row.By == again.id
			})
		})
	}
}

// A NODE ALONE GOES ON BY ITSELF WHERE NO ROW SAYS WHAT WENT from the start of its usage log. Replaced or removed, it can't
// tell, so it asks for a snapshot; nobody has one, so within minutes it applies what the log holds. Its seats wait for none
// of it. The row its trim writes meanwhile dates nothing, by which the loop knows that no trim removed what it lacks.
//
// Mutations: wait for a snapshot while nobody has one; date the row; have the trim take no row for nothing
// removed.
func TestANodeAloneBehindALogNoRowSpeaksForGoesOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cut  bool
		body string
		days int
	}{
		"no row, and records only replaced":        {days: 3},
		"no row, and a cut":                        {cut: true, days: 5},
		"a damaged row, and records only replaced": {body: `{"domain":`, days: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			s := e.core.Load().log
			running := s.Domain(usage.Domain{}.Name())
			domain := running.domain.Name()
			for i, back := range []int{9, 8, 7} {
				publishTurns(t, running, s.nodeID, time.Now().UTC().AddDate(0, 0, -back).Format(time.DateOnly), i+1)
			}
			waitApplied(t, running)
			quietRetention(t, e)
			quietHeartbeat(s)
			s.haltApplier(domain)
			e.Stop(context.Background())
			first, last := uint64(0), uint64(0)
			if tc.cut {
				for i, back := range []int{6, 5, 4, 3} {
					first, last = last, writesDay(t, running, s.nodeID, back, 20+i)
				}
				if err := running.log.Purge(t.Context(), first); err != nil {
					t.Fatal(err)
				}
			} else {
				for i, back := range []int{9, 8, 7, 9, 8, 7} {
					last = writesDay(t, running, s.nodeID, back, 20+i)
				}
				first = last - 2
			}
			if tc.body != "" {
				damagesRow(t, n.back, domain, tc.body)
			} else if err := rowsBucket(t, n.back).Purge(t.Context(), coord.FloorKey(domain)); err != nil {
				t.Fatal(err)
			}
			if stats, err := running.log.Stats(t.Context()); err != nil || stats.FirstSeq != first || stats.LastSeq != last {
				t.Fatalf("the premise: the log holds %d to %d (%v), want %d to %d", stats.FirstSeq, stats.LastSeq, err, first, last)
			}

			again := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats again", hydrated(t, again))
			waitUntil(t, 60*time.Second, "its trim to write a row that dates nothing", func() bool {
				row, found, err := n.back.Fleet.Floor(t.Context(), domain)
				return err == nil && found && row.Removed == first && row.RemovedAt.IsZero()
			})
			on := again.core.Load().log.Domain(domain)
			// A MINUTE AND MORE OF REAL TIME: the loop gives up only past [statelog.StallGrace], by a clock no engine hands in,
			// and that a node alone gets there by its own asks is the case.
			waitUntil(t, 4*time.Minute, "the node to go on without a snapshot", func() bool { return on.runner.Committed().Seq >= last })
			if got := usageDays(t, again, s.nodeID); got != tc.days {
				t.Errorf("the node holds %d days, want the %d there are to have", got, tc.days)
			}
		})
	}
}

// writesDay puts a day of node's, so many days back, on running's usage log itself, as a publish whose node died before
// it applied it, and answers where it landed.
func writesDay(t *testing.T, running *runningLog, node string, back, turns int) uint64 {
	t.Helper()
	day := time.Now().UTC().AddDate(0, 0, -back).Format(time.DateOnly)
	rec := usage.Record{RecordEnvelope: usage.RecordEnvelope{OpID: fmt.Sprintf("usage-test-%s-%d", day, turns), Writer: node,
		Gen: running.runner.Committed().Generation, Subject: usage.Subject{Kind: usage.KindSeat, Node: node, Day: day, Seat: "seat-1"}},
		Handle: "alice", Turns: &usage.Turns{Count: int64(turns)}}
	body, err := rec.Encode()
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+rec.Subject.String(), rec.OpID, nil, running.signer.Seal(body))
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// A NODE THAT ITS LOG WAS CUT BEHIND STARTS BESIDE A DAMAGED ROW, and finds that it lacks records, as beside a whole one.
//
// Mutation: end the start over the row.
func TestANodeCutOffStartsBesideADamagedTrimRowAndKnowsIt(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"a whole row": "", "a damaged one": `{"domain":`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := openRejoinNode(t)
			e := n.start(t)
			waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
			running := e.core.Load().log.Domain(worklet.Domain{}.Name())
			readsOne(t, running)
			e.Stop(context.Background())
			var last uint64
			for range 3 {
				last = writesOne(t, running)
			}
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// In the generation of the node's rows: a row of a later one says that a peer re-anchored the log.
			if err := coordtest.SetFloor(t.Context(), n.back.Fleet, coord.TrimFloor{Domain: running.domain.Name(),
				Generation: running.runner.Committed().Generation, TrimTo: last, Floor: last, Removed: last,
				RemovedFrom: stats.CreatedAt.UTC(), At: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			if err := running.log.Purge(t.Context(), last); err != nil {
				t.Fatal(err)
			}
			if body != "" {
				damagesRow(t, n.back, running.domain.Name(), body)
			}

			again, err := New(t.Context(), Options{Bootstrap: &n.boot, Company: n.company, Backends: n.back})
			if err != nil {
				t.Fatalf("the start ends: %v", err)
			}
			t.Cleanup(func() { again.Stop(context.Background()) })
			s := again.core.Load().log
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Contains(need.behind, running.domain.Name()) {
				t.Errorf("the node, whose next two records are gone, finds itself behind on %v (%v)", need.behind, err)
			}
		})
	}
}

// A NODE BEHIND THE USAGE LOG'S CUT KNOWS IT, WHATEVER BECAME OF THE TRIM'S ROW: there, damaged, or removed by hand. That log
// alone asks the row, since a replaced record raises its start as well.
//
// Mutations: take no row for nothing removed, by a start or by the next trim.
func TestANodeBehindTheCutKnowsItWhateverTheTrimsRow(t *testing.T) {
	t.Parallel()
	f := bootUsageFleet(t)
	s, days := f.b.core.Load().log, f.onB.domain.Name()
	f.stagesShort(t, func() {
		f.publish(t, 6, 5, 4, 3)
		trimWithout(t, f.a, f.onA, "node-b")
		f.publish(t, 1, 0)
	})
	behind := func(what string) {
		t.Helper()
		need, err := s.replayable(t.Context(), s.openLogs())
		if err != nil || !slices.Contains(need.behind, days) {
			t.Errorf("%s: a start finds the node behind on %v (%v), want %s", what, need.behind, err, days)
		}
	}
	behind("the row as the trim left it")
	damagesRow(t, f.b.backends, days, `{"domain":`)
	behind("a damaged row")
	if err := rowsBucket(t, f.b.backends).Purge(t.Context(), coord.FloorKey(days)); err != nil {
		t.Fatal(err)
	}
	behind("no row")

	// THE NEXT TRIM SAYS IT TOO, whatever it permits itself, which hangs on when each node's position arrives: as the row
	// broke between the last one's row and its purge, or was removed.
	r := trimsAs(f.a, "node-t")
	for _, what := range []string{"no row", "a damaged row"} {
		if what == "a damaged row" {
			damagesRow(t, f.b.backends, days, `[]`)
		}
		if err := ticksOne(t, r, f.onA); err != nil {
			t.Fatalf("%s: the trim's tick: %v", what, err)
		}
		stats, err := f.onA.log.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		row, _, err := f.b.backends.Fleet.Floor(t.Context(), days)
		if err != nil || row.Removed != stats.FirstSeq || row.Floor != stats.FirstSeq || row.By != r.nodeID {
			t.Errorf("%s: the trim wrote %+v (%v), want one of its own with all below %d gone", what, row, err, stats.FirstSeq)
		}
		behind("the row written over " + what)
	}
}

// A NODE THAT A PEER RE-ANCHORED PAST TAKES THE PEER'S SNAPSHOT BESIDE A DAMAGED ROW. Where only this node can run the trim,
// nobody else writes that row, and its own trim can't before it stands on the peer's rows. Refused until the row reads, it
// waits for the row and the row for it.
//
// Mutation: refuse a copy while a row is damaged.
func TestANodePassedByAPeerAdoptsBesideADamagedRow(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	quietTheCollector(e)
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	name, stream := running.domain.Name(), running.spec.Name
	mustEvict(t, e, "a write before the rebuild", "op-before", "node-x")
	rows := copyEstate(t, back)
	js, err := natsjs.New(q.Conn())
	if err != nil {
		t.Fatal(err)
	}
	rebuildLog(t, js, worklet.Domain{}.Stream())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	live, next := stats.CreatedAt.UTC(), running.runner.Committed().Generation+1
	record := appendEviction(t, running, "op-peer", "node-z")
	damagesRow(t, back, name, `{"domain":`)
	at := coord.DomainPosition{Generation: next, Seq: record - 1, AppliedThrough: record - 1, StreamCreatedAt: live}
	standUpDonor(t, e, q, rows, statelog.Position{Stream: stream, Generation: next, Seq: at.Seq}, live)
	if err := back.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "donor", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{name: at}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 90*time.Second, "the node to adopt the peer's generation", func() bool {
		s.publishPositions(t.Context())
		on := running.runner.Committed()
		return running.runner.StreamIdentity() == nil && running.runner.Stopped() == nil && on.Generation == next && on.Seq >= record
	})
	quietRetention(t, e) // its own tick could write the row between this one's read and write
	if err := ticksOne(t, trimsAs(e, "node-t"), running); err != nil {
		t.Fatalf("on the peer's rows its trim answers %v", err)
	}
	if row, found, err := back.Fleet.Floor(t.Context(), name); err != nil || !found || row.Generation != next {
		t.Errorf("the row is %+v (%v, %v), want one of generation %d", row, found, err, next)
	}
}

// A NODE ALONE GOES BACK TO ITS OWN SNAPSHOT BESIDE A DAMAGED ROW, as it starts beside one: nobody else can help it, and its
// own trim purges nothing before its rows follow the log.
//
// Mutations: refuse it while what was trimmed of a log can't be read; count a log whose row is damaged as one it doesn't help.
func TestANodeAloneGoesBackToItsSnapshotBesideADamagedRow(t *testing.T) {
	t.Parallel()
	for _, domain := range []statelog.Domain{worklet.Domain{}, usage.Domain{}} {
		t.Run(domain.Name(), func(t *testing.T) {
			t.Parallel()
			n := readsPastACopy(t, "beside")
			e, back, beside := withoutItsRows(t, n, false, true)
			s := e.core.Load().log
			waitUntil(t, 20*time.Second, "a log to be read from its first record", func() bool {
				return slices.ContainsFunc(s.running(), func(r *runningLog) bool { return r.runner.Drained() && r.runner.Committed().Seq > 0 })
			})
			damagesRow(t, back, domain.Name(), `{"domain":`)
			beside.stops(t)
			if err := e.rejoin(t.Context(), s); err != nil || adoptions(t, back) != 1 {
				t.Fatalf("it answers %v and adopted %d, want its own snapshot", err, adoptions(t, back))
			}
			if title := taskState(t, e, "t-1").title; title != "before the snapshot" {
				t.Errorf("the task reads %q, want what the snapshot holds", title)
			}
		})
	}
}

// A TRIM PURGES ONLY UNDER THE ROW IT PUBLISHED. Between the two the row can break or go, and another holder's tick then writes
// one from a log that still has everything: "none removed". Purged after that, a node that lacks those records starts as
// complete, and no later row says otherwise.
//
// Mutation: purge without another look at the row.
func TestATrimPurgesOnlyUnderTheRowItPublished(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ damaged, removed, handedOver bool }{
		"the row is damaged":                           {damaged: true},
		"it is damaged, and another holder's tick ran": {damaged: true, handedOver: true},
		"it is removed, and another holder's tick ran": {removed: true, handedOver: true},
		"another holder's tick ran":                    {handedOver: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := bootUsageFleet(t)
			s, days := f.b.core.Load().log, f.onB.domain.Name()
			f.staysBehind(t, func() {
				f.publish(t, 6, 5, 4, 3)
				err := trimWithoutOver(t, f.a, f.onA, "node-b", &betweenPublishAndPurge{wrappedFleet: f.a.backends.Fleet, do: func() {
					if tc.damaged {
						damagesRow(t, f.a.backends, days, `{"domain":`)
					}
					if tc.removed {
						if err := rowsBucket(t, f.a.backends).Purge(t.Context(), coord.FloorKey(days)); err != nil {
							t.Error(err)
						}
					}
					if tc.handedOver {
						if err := ticksOne(t, trimsAs(f.a, "holder-2"), f.onA); err != nil {
							t.Errorf("the other holder's tick: %v", err)
						}
					}
				}})
				if err == nil || !strings.Contains(err.Error(), "nothing is purged") {
					t.Errorf("the tick answers %v, want that it purged nothing", err)
				}
				if err := ticksOne(t, trimsAs(f.a, "holder-3"), f.onA); err != nil {
					t.Errorf("the next tick: %v", err)
				}
				f.publish(t, 1, 0)
			})
			first, _, err := f.onB.log.Bounds(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			need, err := s.replayable(t.Context(), s.openLogs())
			if err != nil || first != 1 || slices.Contains(need.behind, days) {
				t.Errorf("the log starts at %d and node-b finds itself behind on %v (%v), want all of it there", first, need.behind, err)
			}
		})
	}
}

// betweenPublishAndPurge does do once, after a trim published its row and before it purges.
type betweenPublishAndPurge struct {
	wrappedFleet
	do  func()
	put bool
}

func (b *betweenPublishAndPurge) PutFloor(ctx context.Context, floor coord.TrimFloor) (bool, error) {
	b.put = true
	return b.wrappedFleet.PutFloor(ctx, floor)
}

func (b *betweenPublishAndPurge) Holds(ctx context.Context) ([]coord.TrimHold, error) {
	if b.put && b.do != nil {
		do := b.do
		b.do = nil
		do()
	}
	return b.wrappedFleet.Holds(ctx)
}

// A TRIM WRITES ITS ROW ONLY OVER THE ONE IT READ. Its duty can pass on while its tick runs: the next holder removes records
// and says so, and the late row, from a log that still had them, would say "none removed". A node that lacks those records then
// takes itself for complete, and no later row says otherwise.
//
// Mutations: write the row whatever stands there; read a damaged row's version as none; take the version of a deleted log's row
// for none.
func TestATrimWritesItsRowOnlyOverTheOneItRead(t *testing.T) {
	t.Parallel()
	for name, stands := range map[string]func(t *testing.T, f *usageFleet, days string){
		"a row stands": func(t *testing.T, f *usageFleet, _ string) {
			if err := ticksOne(t, trimsAs(f.a, "holder-1"), f.onA); err != nil {
				t.Fatalf("the first tick: %v", err)
			}
		},
		"there is none":      func(t *testing.T, f *usageFleet, days string) { removesRow(t, f.a.backends, days) },
		"the row is damaged": func(t *testing.T, f *usageFleet, days string) { damagesRow(t, f.a.backends, days, `{"domain":`) },
		"it is of a log deleted since": func(t *testing.T, f *usageFleet, days string) {
			trimSays(t, f.a.backends.Fleet, days, f.onA.runner.StreamCreatedAt().Add(-time.Hour), 900)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := bootUsageFleet(t)
			s, fleet, days := f.b.core.Load().log, f.a.backends.Fleet, f.onB.domain.Name()
			var said coord.TrimFloor
			f.stagesShort(t, func() {
				f.publish(t, 6, 5, 4, 3)
				stands(t, f, days)
				late := trimsAs(f.a, "holder-late")
				late.fleet = &beforePublish{wrappedFleet: fleet, do: func() {
					trimWithout(t, f.a, f.onA, "node-b")
					row, found, err := fleet.Floor(t.Context(), days)
					if err != nil || !found || row.Removed == 0 {
						t.Fatalf("the premise: the next holder's row is %+v (%v, %v), want one that says what it removed", row, found, err)
					}
					said = row
				}}
				if err := ticksOne(t, late, f.onA); err == nil || !strings.Contains(err.Error(), "changed since this tick read it") {
					t.Errorf("the late tick answers %v, want that the row changed since it was read", err)
				}
				if row, _, err := fleet.Floor(t.Context(), days); err != nil || row.Version != said.Version || row.By != said.By {
					t.Errorf("after the late tick the row is %+v (%v), want %+v", row, err, said)
				}
				if err := ticksOne(t, late, f.onA); err != nil {
					t.Errorf("its next tick: %v", err)
				}
				f.publish(t, 1, 0)
			})
			if row, _, err := fleet.Floor(t.Context(), days); err != nil || row.By != "holder-late" || row.Removed < said.Removed {
				t.Errorf("its next tick writes %+v (%v), want its own row, of all removed below %d", row, err, said.Removed)
			}
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || !slices.Contains(need.behind, days) {
				t.Errorf("node-b finds itself behind on %v (%v), want %s among them", need.behind, err, days)
			}
		})
	}
}

// beforePublish does do once, after a tick read its inputs and before it publishes its row.
type beforePublish struct {
	wrappedFleet
	do func()
}

func (b *beforePublish) PutFloor(ctx context.Context, floor coord.TrimFloor) (bool, error) {
	if do := b.do; do != nil {
		b.do = nil
		do()
	}
	return b.wrappedFleet.PutFloor(ctx, floor)
}

// A DAMAGED ROW ISN'T WRITTEN ANEW OVER A LATER GENERATION: a peer that opened one stands there, by the log alone where its own row
// is gone, and a floor of this node's would hide it. Its eviction is written beside that row, and then the row is.
//
// Mutations: leave out the guard; the look at who opened a generation; have the guard count an evicted node; hold the eviction to
// the damaged row.
func TestADamagedRowIsNotWrittenOverALaterGeneration(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	readsOne(t, running)
	s.publishPositions(t.Context())
	opensNext(t, running)
	damagesRow(t, n.back, name, `{"domain":`)

	r := trimsAs(e, "node-t")
	if err := ticksOne(t, r, running); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Errorf("beside a peer in the next generation the tick answers %v, want the damaged row's refusal", err)
	}
	if row, _, err := n.back.Fleet.Floor(t.Context(), name); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Errorf("beside a peer in the next generation the trim wrote %+v (%v)", row, err)
	}

	evictsX(t, e)
	lines := &stopLineBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(lines, nil))
	if err := ticksOne(t, r, running); err != nil {
		t.Fatalf("once that peer is evicted the tick answers %v", err)
	}
	if row, _, err := n.back.Fleet.Floor(t.Context(), name); err != nil || row.By != r.nodeID {
		t.Errorf("once that peer is evicted the row is %+v (%v), want this tick's", row, err)
	}
	if !slices.ContainsFunc(lines.records(t), func(line map[string]any) bool {
		return line["msg"] == "retention_trim_row_replaced" && line["key"] == coord.FloorKey(name)
	}) {
		t.Errorf("the trim doesn't say which row it wrote anew: %v", lines.records(t))
	}
}

// WITH EVERY NODE'S ROWS OFF THE LOG THE TRIM WAITS FOR THE REANCHOR, so the reanchor sends nobody to wait for the trim: its log was
// deleted and built again, no node is in service on it, and none writes the damaged row anew. The refusal says so and names the
// force flag, that goes through, and the next trim writes the row.
//
// Mutation: tell the operator to ask again once a trim has written the row.
func TestAReanchorOfARebuiltLogDoesNotWaitForTheTrimThatWaitsForIt(t *testing.T) {
	t.Parallel()
	e, back, q := bootRejoinNode(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	s := e.core.Load().log
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	name := running.domain.Name()
	mustEvict(t, e, "a write before the rebuild", "op-before", "node-x")
	js, err := natsjs.New(q.Conn())
	if err != nil {
		t.Fatal(err)
	}
	rebuildLog(t, js, worklet.Domain{}.Stream())
	damagesRow(t, back, name, `{"domain":`)
	waitUntil(t, 30*time.Second, "the node to find its log rebuilt", func() bool {
		s.publishPositions(t.Context())
		return errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated)
	})
	r := trimsAs(e, "node-t")
	if err := ticksOne(t, r, running); err == nil || !strings.Contains(err.Error(), "neither publishes a floor there nor purges") {
		t.Fatalf("the premise: the tick answers %v, want it to wait until the rows are on the live log", err)
	}
	reanchor := func(force bool) error {
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus: %v", err)
		}
		_, err = e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, Confirm: statelog.ConfirmationOf(view.CreatedAt),
			By: reanchorOperator, Discard: true, Force: force})
		return err
	}
	const says = "If none's are, no trim comes before this reanchor, so don't wait for one: re-run with the force flag"
	if err := reanchor(false); !errors.Is(err, statelog.ErrReanchorRefused) || !strings.Contains(err.Error(), says) {
		t.Fatalf("the plain reanchor answers %v, want a refusal that says %q", err, says)
	}
	if err := reanchor(true); err != nil {
		t.Fatalf("the forced reanchor answers %v", err)
	}
	waitApplied(t, running)
	if err := ticksOne(t, r, running); err != nil {
		t.Fatalf("the tick after the reanchor answers %v", err)
	}
	if row, _, err := back.Fleet.Floor(t.Context(), name); err != nil || row.By != r.nodeID {
		t.Errorf("after the reanchor the row is %+v (%v), want this tick's", row, err)
	}
}

// WHERE NOBODY CAN TELL WHICH GENERATION THE FLEET IS AT, a damaged row stays too, since it may be of a later one. But not the
// usage log's: each node re-anchors that for itself, so a later generation there hides nothing and would hold its row up for good.
//
// Mutations: take a fleet nobody could ask for one that is no further; hold the usage log to the guard.
func TestADamagedRowWaitsForAnUnknownGenerationButNotTheUsageLogs(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	tracker, days := worklet.Domain{}.Name(), usage.Domain{}.Name()
	r := trimsAs(e, "node-t")
	for _, name := range []string{tracker, days} {
		damagesRow(t, e.backends, name, `{"domain":`)
	}
	shared, err := r.read(t.Context())
	if err != nil {
		t.Fatalf("read the tick's inputs: %v", err)
	}
	for _, name := range []string{tracker, days} {
		if shared.damaged[name] == nil || shared.upTo[name] != s.Domain(name).runner.Committed().Generation {
			t.Fatalf("the premise: %s's row is damaged (%v) and its log at %d, this node's own generation", name, shared.damaged[name], shared.upTo[name])
		}
		shared.upTo[name] = statelog.MaxGeneration // what a fleet nobody could ask reads as
	}
	if err := trimLog(t.Context(), r, s.Domain(tracker), shared); !errors.Is(err, coord.ErrFloorUnreadable) {
		t.Errorf("with the fleet's generation unknown the tracker's tick answers %v, want the damaged row's refusal", err)
	}
	if err := trimLog(t.Context(), r, s.Domain(days), shared); err != nil {
		t.Errorf("the usage log's tick answers %v", err)
	}
	if row, _, err := e.backends.Fleet.Floor(t.Context(), days); err != nil || row.By != r.nodeID {
		t.Errorf("the usage log's row is %+v (%v), want this tick's", row, err)
	}
}

// A START SAYS WHICH ROW IS DAMAGED, once for each and by its key: it goes on, so nothing else there tells anybody. Not
// parallel: it reads the process's log.
//
// Mutation: no line.
func TestAStartNamesTheDamagedRowItGoesOnBeside(t *testing.T) {
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	name := worklet.Domain{}.Name()
	damagesRow(t, e.backends, name, `{"domain":`)
	logs := captureLogs(t)
	if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || len(need.behind) != 0 {
		t.Fatalf("beside a damaged row the start asks for %v (%v), want nothing: its rows hold the whole log", need.behind, err)
	}
	var keys []any
	for _, line := range logs.records(t) {
		if line["msg"] == "statelog_trim_row_damaged" {
			keys = append(keys, line["key"])
		}
	}
	if !slices.Equal(keys, []any{coord.FloorKey(name)}) {
		t.Errorf("the start names the damaged rows %v, want %s alone", keys, coord.FloorKey(name))
	}
}

// silentFloor is a store that doesn't answer for one log's row.
type silentFloor struct {
	wrappedFleet
	of string
}

func (f silentFloor) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if domain == f.of {
		return coord.TrimFloor{}, false, fmt.Errorf("%w: read the trim floor for %s", coord.ErrUnavailable, domain)
	}
	return f.wrappedFleet.Floor(ctx, domain)
}

// A STORE THAT DOESN'T ANSWER SAYS NOTHING OF A ROW: the start ends over it, and the trim writes nothing over a row that may be whole.
//
// Mutation: take every error for damage.
func TestARowNobodyCouldAskForIsNotADamagedOne(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	quietRetention(t, e)
	running := s.Domain(worklet.Domain{}.Name())
	was, _, err := e.backends.Fleet.Floor(t.Context(), running.domain.Name())
	if err != nil {
		t.Fatal(err)
	}
	silent := silentFloor{e.backends.Fleet, running.domain.Name()}
	asks := &stateLog{nodeID: s.nodeID, fleet: silent, db: s.db}
	if said, damaged := asks.readFloors(t.Context()).unsaid(); len(damaged) != 0 || !errors.Is(said.domains[running.domain.Name()].err, coord.ErrUnavailable) {
		t.Errorf("a silent store's row is taken for damaged: %v", damaged)
	}
	r := trimsAs(e, "node-t")
	r.fleet = silent
	if err := ticksOne(t, r, running); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("the trim's tick answers %v over a store that doesn't, want its refusal", err)
	}
	if now, _, err := e.backends.Fleet.Floor(t.Context(), running.domain.Name()); err != nil || now.By != was.By || !now.At.Equal(was.At) {
		t.Errorf("the trim wrote %+v (%v) over a row it couldn't read", now, err)
	}
}

// A ROW DAMAGED AS A NODE RUNS IS WRITTEN ANEW WITHIN BEATS, not at the trim's next quarter hour.
//
// Mutation: never wake the trim.
func TestARowDamagedAsANodeRunsIsWrittenAnewWithinBeats(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	e := n.start(t)
	waitUntil(t, 60*time.Second, "the node to admit seats", hydrated(t, e))
	name := worklet.Domain{}.Name()
	waitUntil(t, 30*time.Second, "its first trim", func() bool {
		_, found, err := n.back.Fleet.Floor(t.Context(), name)
		return err == nil && found
	})
	damagesRow(t, n.back, name, `{"domain":`)
	waitUntil(t, 4*statelog.AlarmInterval, "the row to be written anew", func() bool {
		_, found, err := n.back.Fleet.Floor(t.Context(), name)
		return err == nil && found
	})
}

// A ROW THAT STAYS DAMAGED WAKES THE TRIM ONCE A MINUTE, and one the store didn't answer for never does. The alarm says what
// mends it, and goes with the first beat that reads the row.
//
// Mutations: wake at every beat; for any unread floor; hand on the store's own words.
func TestADamagedRowWakesTheTrimOnceAMinuteAndSaysWhatMendsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		name := worklet.Domain{}.Name()
		source := &scriptedFloors{err: fmt.Errorf("%w: bytes", coord.ErrFloorUnreadable)}
		r := &retention{floors: newFloorWatch(source.read), wake: make(chan struct{}, 1)}
		beats := func(n int) (wakes int) {
			for range n {
				r.floors.observe(t.Context(), time.Now(), []floorSubject{{domain: worklet.Domain{}, generation: 1}})
				r.wakeOverDamage()
				select {
				case <-r.wake:
					wakes++
				default:
				}
				time.Sleep(statelog.AlarmInterval)
			}
			return wakes
		}
		perMinute := int(statelog.FloorCacheStale / statelog.AlarmInterval)
		if got := beats(3 * perMinute); got != 3 {
			t.Errorf("three minutes of a damaged row woke the trim %d times, want 3", got)
		}
		reading := floorReading(r.floors, name)
		const want = "Trim row floor.tracker can't be read as tracker's. The trim replaces it on its next run. If this lasts, no node can run the " +
			"trim, or a node in a later generation of the log keeps it from that: see \"An unreadable trim floor\" in docs/guides/retention.md"
		if reading.FloorUnknownCause != want {
			t.Errorf("the alarm's cause reads %q, want %q", reading.FloorUnknownCause, want)
		}
		if !fired(statelog.Evaluate(reading), statelog.KindFloorUnknown) {
			t.Error("three minutes of a damaged row raise no floor_unknown")
		}
		source.err = fmt.Errorf("%w: no answer", coord.ErrUnavailable)
		if got := beats(2 * perMinute); got != 0 {
			t.Errorf("a store that doesn't answer woke the trim %d times", got)
		}
		source.err = nil
		beats(1)
		if reading = floorReading(r.floors, name); reading.FloorUnknownFor != 0 || strings.Contains(reading.FloorUnknownCause, "Trim row") {
			t.Errorf("once the row reads the alarm still says %+v", reading)
		}
	})
}
