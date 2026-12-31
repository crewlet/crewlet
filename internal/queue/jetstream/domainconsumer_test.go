package jetstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EVERY NODE READS THE WHOLE LOG, which is what makes N identical copies.
//
// This is not a work queue: a shared consumer would deliver each record to
// exactly one node, and two nodes' tracker tables would quietly disagree.
func TestEveryNodeReadsEveryRecord(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_TEST_LOG", "crewlet.test.log")
	for i := range 5 {
		if _, _, err := log.Append(t.Context(), "crewlet.test.log.task."+id(i),
			"", nil, []byte(`{"n":`+itoa(i)+`}`)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	for _, node := range []string{"node-a", "node-b"} {
		cons, err := q.DomainConsumer(t.Context(), "CREWLET_TEST_LOG", node, 0)
		if err != nil {
			t.Fatalf("open %s's consumer: %v", node, err)
		}
		got := fetchAll(t, cons, 5)
		if len(got) != 5 {
			t.Fatalf("%s received %d of 5 records — a shared consumer would "+
				"deliver each record to exactly one node, which is the "+
				"opposite of replication", node, len(got))
		}
		for i, msg := range got {
			if msg.Seq != uint64(i+1) {
				t.Fatalf("%s received sequence %d at position %d",
					node, msg.Seq, i)
			}
			if msg.StoredAt.IsZero() {
				t.Fatal("a record arrived with no broker timestamp, which is " +
					"the instant every node must read identically")
			}
		}
	}
}

// A NEW CONSUMER RESUMES FROM THE ROWS, not from the head and not from zero.
//
// One created at the head skips every earlier record the node has not
// applied; one created at the beginning redelivers everything it has applied.
// The SQL checkpoint is the only durable statement of where the node is.
func TestAConsumerResumesFromTheCheckpoint(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_RESUME_LOG", "crewlet.resume.log")
	for i := range 6 {
		if _, _, err := log.Append(t.Context(), "crewlet.resume.log.task."+id(i),
			"", nil, []byte(`{}`)); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_RESUME_LOG", "node-a", 4)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	got := fetchAll(t, cons, 2)
	if len(got) != 2 || got[0].Seq != 5 {
		t.Fatalf("a consumer resuming after 4 received %d record(s) starting "+
			"at %d, want 2 starting at 5", len(got), seqOf(got))
	}
	if pending, err := cons.Pending(t.Context()); err != nil || pending != 0 {
		t.Fatalf("Pending = (%d, %v) after draining", pending, err)
	}
}

// A CONSUMER THAT AGREES WITH THE ROWS IS KEPT.
//
// The ordinary restart: the consumer's next delivery is already the record
// after the checkpoint, so a rebuild is a replicated delete and create on
// every boot of every node, for nothing. The delivery count says it was kept:
// a kept consumer has made the last run's four and the next record's, a
// rebuilt one only the next record's. The last run's acknowledgements are
// awaited at the BROKER first ([awaitAcknowledged] says why).
func TestAConsumerThatAgreesWithTheRowsIsKept(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_KEEP_LOG", "crewlet.keep.log")
	appendN(t, log, "crewlet.keep.log.task.a", 4)
	first, err := q.DomainConsumer(t.Context(), "CREWLET_KEEP_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got := fetchAll(t, first, 4); len(got) != 4 {
		t.Fatalf("the first run received %d of 4 records", len(got))
	}
	awaitAcknowledged(t, first, 4)

	again, err := q.DomainConsumer(t.Context(), "CREWLET_KEEP_LOG", "node-a", 4)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	appendN(t, log, "crewlet.keep.log.task.a", 1)
	if got := fetchAll(t, again, 1); len(got) != 1 || got[0].Seq != 5 {
		t.Fatalf("the kept consumer delivered %v, want the next record, 5", seqsOf(got))
	}
	info, err := consumerInfo(t, again)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Delivered.Consumer != 5 {
		t.Fatalf("the consumer's delivery count is %d after the last run's four and the "+
			"next record, want 5: a consumer that had delivered and acknowledged exactly "+
			"through the checkpoint was rebuilt — a replicated delete and create on every "+
			"ordinary restart", info.Delivered.Consumer)
	}
}

// A CONSUMER AHEAD OF THE ROWS IS REBUILT AT THEM, and the node replays what
// its reader had already given away.
//
// The node's replicated database went BACKWARDS under the same node id while
// the broker kept its consumer: acknowledged records are never handed over
// again (a node that never hydrates), delivered ones only after the ack
// window. Asserted from a checkpoint of nothing and from one partway, off the
// delivery count, which every delivery moves, a redelivery included: a
// rebuilt consumer has made exactly the replay's, a kept one five and more.
//
// Mutation: keep a consumer ahead of the rows, and the records are not handed
// over, or under a one-second ack window take ten deliveries for five.
func TestAConsumerAheadOfTheRowsIsRebuiltAtThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ack   bool
		after uint64
	}{
		{"acknowledged, rows gone", true, 0},
		{"acknowledged, rows older", true, 2},
		{"delivered only, rows gone", false, 0},
		{"delivered only, rows older", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stream := "CREWLET_AHEAD_" + strings.ToUpper(strings.NewReplacer(
				" ", "_", ",", "").Replace(tc.name))
			prefix := "crewlet.ahead." + strings.NewReplacer(" ", "", ",", "").Replace(tc.name)
			q, log := openDomain(t, stream, prefix)
			appendN(t, log, prefix+".task.a", 5)

			// THE LAST RUN: every record handed over and, in the
			// acknowledged cases, acknowledged as a committing applier does.
			first, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			var handed []statelog.Message
			if tc.ack {
				handed = fetchAll(t, first, 5)
			} else {
				handed = fetchUnacked(t, first, 5)
			}
			if len(handed) != 5 {
				t.Fatalf("the last run was handed %d of 5 records", len(handed))
			}
			// THE STAGING IS CONFIRMED AT THE BROKER: acknowledgements
			// still queued there read as deliveries in flight, so an
			// acknowledged case reopened early would test the delivered one.
			if tc.ack {
				awaitAcknowledged(t, first, 5)
			} else if info, err := consumerInfo(t, first); err != nil {
				t.Fatalf("info: %v", err)
			} else if info.Delivered.Stream != 5 || info.AckFloor.Stream != 0 ||
				info.NumAckPending != 5 {
				t.Fatalf("the staging left the consumer delivered through %d, "+
					"acknowledged through %d with %d in flight, want 5, 0 and 5",
					info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending)
			}

			// THE ROWS WENT BACKWARDS: this run's checkpoint is below
			// what the consumer delivered.
			again, err := q.DomainConsumer(t.Context(), stream, "node-a", tc.after)
			if err != nil {
				t.Fatalf("reopen at %d: %v", tc.after, err)
			}
			want := 5 - int(tc.after)
			got := fetchAll(t, again, want)
			if len(got) != want || got[0].Seq != tc.after+1 {
				t.Fatalf("a node whose rows are at %d was handed %v by a consumer "+
					"that had already delivered through 5 — the records it is "+
					"missing are ones the broker will not hand over again "+
					"(acknowledged) or not before the %s ack window (delivered)",
					tc.after, seqsOf(got), domainConsumerAckWait)
			}
			// REBUILT, AND REPLAYED BY WHAT WAS REBUILT: its delivery count
			// is exactly the missing records, each once; a kept consumer
			// had already made five and counts on from there.
			info, err := consumerInfo(t, again)
			if err != nil {
				t.Fatalf("info: %v", err)
			}
			if info.Delivered.Consumer != uint64(want) {
				t.Fatalf("the replay of %d record(s) took %d deliveries of the consumer "+
					"the reopen left — a consumer that had delivered through 5 kept for "+
					"a node whose rows are at %d, a record handed over again once the "+
					"%s ack window ran out, rather than by a rebuild",
					want, info.Delivered.Consumer, tc.after, domainConsumerAckWait)
			}
		})
	}
}

// A CONSUMER HOLDING A CEILING OF DEAD DELIVERIES IS REBUILT.
//
// The last run committed its whole pull and died before acknowledging it: the
// checkpoint matches the delivered position, but every in-flight slot is held
// for a dead reader, so nothing new arrives until the ack window frees them.
func TestAConsumerHoldingACeilingOfDeadDeliveriesIsRebuilt(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_CEILING_LOG", "crewlet.ceiling.log")
	const ceiling = domainConsumerMaxAckPending
	body := make([]byte, 16)
	for i := range ceiling + 1 {
		if _, _, err := log.Append(t.Context(), "crewlet.ceiling.log.task.x", "", nil, body); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	first, err := q.DomainConsumer(t.Context(), "CREWLET_CEILING_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if handed := fetchUnacked(t, first, ceiling); len(handed) != ceiling {
		t.Fatalf("the last run was handed %d of %d records", len(handed), ceiling)
	}
	info, err := consumerInfo(t, first)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.NumAckPending != ceiling || info.Delivered.Stream != ceiling {
		t.Fatalf("the staging left %d in flight through %d, want the whole "+
			"ceiling of %d — without it this proves nothing about a full one",
			info.NumAckPending, info.Delivered.Stream, ceiling)
	}

	again, err := q.DomainConsumer(t.Context(), "CREWLET_CEILING_LOG", "node-a", ceiling)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got := fetchAll(t, again, 1)
	if len(got) != 1 || got[0].Seq != ceiling+1 {
		t.Fatalf("a node whose rows are at %d was handed %v, want %d at once — a "+
			"consumer whose in-flight ceiling is full of a dead reader's "+
			"deliveries hands over nothing for the whole %s ack window",
			ceiling, seqsOf(got), ceiling+1, domainConsumerAckWait)
	}
}

// A CONSUMER BEHIND THE ROWS IS MOVED UP TO THEM.
//
// Correct if left, but it costs the redeliveries between for the applier to
// drop: after a node ADOPTS a snapshot at boot, the artefact's whole span,
// since each consumer is opened below a checkpoint that just moved.
func TestAConsumerBehindTheRowsIsMovedUpToThem(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_BEHIND_LOG", "crewlet.behind.log")
	appendN(t, log, "crewlet.behind.log.task.a", 4)
	if _, err := q.DomainConsumer(t.Context(), "CREWLET_BEHIND_LOG", "node-a", 0); err != nil {
		t.Fatalf("open: %v", err)
	}
	again, err := q.DomainConsumer(t.Context(), "CREWLET_BEHIND_LOG", "node-a", 3)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got := fetchAll(t, again, 1)
	if len(got) != 1 || got[0].Seq != 4 {
		t.Fatalf("reopening at 3 left the consumer below the rows: it delivered "+
			"%v, want 4 alone", seqsOf(got))
	}
}

// A CONSUMER THE BROKER PLACED AT THE FIRST SURVIVOR IS KEPT.
//
// A node below the trim floor with no donor resumes at its checkpoint plus
// one, which the stream no longer holds. The broker places the consumer at the
// first survivor, delivered AND acknowledged through its predecessor: past the
// checkpoint in raw numbers, yet handing over the same record next, so a
// rebuild would repeat on every boot below the floor. A consumer created after
// the purge is placed there; one that existed is moved there by the purge
// itself, the commoner case. Kept is read off the broker's create
// announcements ([consumerCreates]): no delivery preceded the reopen, so the
// delivery count cannot tell.
func TestAConsumerPlacedAtTheFirstSurvivorIsKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// openedBeforeThePurge stages the consumer that existed when the
		// trim ran, rather than one created after it.
		openedBeforeThePurge bool
	}{
		{"created after the purge", false},
		{"moved by the purge", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stream := "CREWLET_TRIMMED_" + strings.ToUpper(strings.ReplaceAll(tc.name, " ", "_"))
			prefix := "crewlet.trimmed." + strings.ReplaceAll(tc.name, " ", "")
			q, log := openDomain(t, stream, prefix)
			appendN(t, log, prefix+".task.a", 6)

			// A NODE WHOSE ROWS ARE AT 2, below the floor once the purge
			// has run, with nobody to donate.
			var first *DomainConsumer
			open := func() {
				var err error
				if first, err = q.DomainConsumer(t.Context(), stream, "node-a", 2); err != nil {
					t.Fatalf("open: %v", err)
				}
			}
			if tc.openedBeforeThePurge {
				open()
			}
			// Everything below 5 goes, so 5 is the first survivor.
			if err := log.Purge(t.Context(), 5); err != nil {
				t.Fatalf("purge: %v", err)
			}
			if !tc.openedBeforeThePurge {
				open()
			}
			info, err := consumerInfo(t, first)
			if err != nil {
				t.Fatalf("info: %v", err)
			}
			if info.Delivered.Stream != 4 || info.AckFloor.Stream != 4 ||
				info.NumAckPending != 0 {
				t.Fatalf("the broker reports the consumer delivered through %d and "+
					"acknowledged through %d with %d in flight, want 4, 4 and none "+
					"— without its placement at the first survivor this case stages "+
					"nothing", info.Delivered.Stream, info.AckFloor.Stream,
					info.NumAckPending)
			}

			// ITS NEXT BOOT, still below the floor.
			creates := consumerCreates(t, q, stream)
			again, err := q.DomainConsumer(t.Context(), stream, "node-a", 2)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			if n := creates(again.name); n != 0 {
				t.Fatalf("the broker announced %d create(s) of the consumer on the reopen, "+
					"want none: a consumer the broker placed at the stream's first survivor "+
					"was rebuilt — into the place it already was, and again on every boot "+
					"below the floor", n)
			}
			if got := fetchAll(t, again, 2); len(got) != 2 || got[0].Seq != 5 {
				t.Fatalf("the kept consumer delivered %v, want 5 and 6", seqsOf(got))
			}
		})
	}
}

// WHICH CONSUMERS ARE KEPT, as arithmetic: every boundary of the judgement,
// including ones a broker would need a trim and a crash to stage. The order of
// the checks is pinned too: a consumer both ahead and holding deliveries is
// reported as the worse of the two.
func TestWhichConsumersAreKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                       string
		delivered, ackFloor, first uint64
		inFlight                   int
		after                      uint64
		want                       consumerDrift
	}{
		{"exactly at the checkpoint", 10, 10, 1, 0, 10, driftNone},
		{"an empty stream, a fresh consumer", 0, 0, 0, 0, 0, driftNone},
		{"acknowledged past, rows gone", 10, 10, 1, 0, 0, driftAcknowledged},
		{"acknowledged past, rows older", 10, 10, 1, 0, 7, driftAcknowledged},
		{"acknowledged past and still holding some", 12, 10, 1, 2, 7, driftAcknowledged},
		{"delivered past, acknowledged to the checkpoint", 12, 7, 1, 5, 7, driftDelivered},
		{"delivered past, nothing acknowledged", 5, 0, 1, 5, 0, driftDelivered},
		{"delivered past only what was trimmed, still held", 10, 3, 11, 7, 4, driftInFlight},
		{"in flight at the checkpoint", 10, 6, 1, 4, 10, driftInFlight},
		{"in flight below the checkpoint", 8, 6, 1, 2, 10, driftInFlight},
		{"behind", 3, 3, 1, 0, 10, driftBehind},
		{"behind a trimmed stream's survivor", 3, 3, 8, 0, 10, driftBehind},
		{"behind only what was trimmed", 3, 3, 11, 0, 10, driftNone},
		{"placed at the first survivor by the broker", 10, 10, 11, 0, 4, driftNone},
		{"ahead of a survivor the checkpoint is below", 12, 12, 11, 0, 4, driftAcknowledged},
		{"a purged-all stream, both before its first", 0, 0, 21, 0, 5, driftNone},
		{"unknown first, raw positions compared", 3, 3, 0, 0, 10, driftBehind},
	} {
		if got := driftOf(tc.delivered, tc.ackFloor, tc.inFlight, tc.first, tc.after); got != tc.want {
			t.Errorf("%s: delivered %d, ack floor %d, %d in flight, first %d, "+
				"checkpoint %d — judged %q, want %q", tc.name, tc.delivered,
				tc.ackFloor, tc.inFlight, tc.first, tc.after, got, tc.want)
		}
	}
}

// A CONSUMER IS KEPT EXACTLY WHERE IT HANDS OVER WHAT A FRESH ONE WOULD, and warned of as
// acknowledged past only where a record past the checkpoint was: over every state of a small
// log that keeps one record a subject, any of its records but the newest gone.
//
// The broker's floor steps over a record that is gone as over an acknowledged one, so the
// numbers alone say neither. Mutation: judge from the first record past the CHECKPOINT, and a
// consumer behind it is kept over records between the two; from the stream's first record, and
// one in place is rebuilt and warned of.
func TestAConsumerIsKeptWhereItHandsOverWhatAFreshOneWould(t *testing.T) {
	t.Parallel()
	const last = 6
	states, kept, acknowledged := 0, 0, 0
	for gone := range 1 << (last - 1) {
		held := func(past uint64) uint64 {
			for seq := past + 1; seq < last; seq++ {
				if gone&(1<<(seq-1)) == 0 {
					return seq
				}
			}
			return max(past+1, last)
		}
		for delivered := range uint64(last + 1) {
			var live []uint64
			for seq := held(0); seq <= delivered; seq = held(seq) {
				live = append(live, seq)
			}
			// Each delivered record still held is acknowledged or in flight.
			for acks := range 1 << len(live) {
				floor, newest, inFlight := delivered, uint64(0), 0
				for i, seq := range live {
					switch {
					case acks&(1<<i) != 0:
						newest = seq
					case inFlight == 0:
						floor, inFlight = seq-1, 1
					default:
						inFlight++
					}
				}
				for after := range uint64(last + 1) {
					drift, _, _ := driftWhere(delivered, floor, inFlight, after,
						func(past uint64) (uint64, error) { return held(past), nil })
					states++
					inPlace := inFlight == 0 && held(delivered) == held(after)
					if inPlace {
						kept++
					}
					if (drift == driftNone) != inPlace {
						t.Errorf("delivered %d, ack floor %d, %d in flight, checkpoint %d, holding %v: judged %q, "+
							"and it would hand over %d next where a fresh one hands over %d", delivered, floor,
							inFlight, after, live, drift, held(delivered), held(after))
					}
					if drift == driftAcknowledged {
						acknowledged++
						if newest <= after {
							t.Errorf("delivered %d, ack floor %d, %d in flight, checkpoint %d, holding %v: judged %q, "+
								"and no record past the checkpoint was acknowledged", delivered, floor, inFlight,
								after, live, drift)
						}
					}
				}
			}
		}
	}
	if kept == 0 || acknowledged == 0 || kept == states {
		t.Fatalf("of %d states %d are in place and %d judged acknowledged past, so this sweep says nothing",
			states, kept, acknowledged)
	}
}

// WHAT THE STREAM HOLDS IS READ EXACTLY WHEN IT CAN CHANGE THE ANSWER.
//
// An open reads the first record held only for the drifts
// [consumerDrift.firstMatters] names, held against [driftOf] both ways over
// every consumer state of a small stream:
//
//   - a drift the gate skips is one NO first record changes, or the open
//     acts on an answer the read would have overturned;
//   - a drift the gate reads for is one SOME first record changes, or the
//     open spends a metadata request on a fleet's boot path for nothing.
func TestTheFirstRecordHeldIsReadOnlyWhenItCanChangeTheAnswer(t *testing.T) {
	t.Parallel()
	const top = 7
	changes := map[consumerDrift]bool{}
	seen := map[consumerDrift]bool{}
	for delivered := uint64(0); delivered <= top; delivered++ {
		for ackFloor := uint64(0); ackFloor <= delivered; ackFloor++ {
			// A delivery above the floor is either in flight or was
			// acknowledged on its own, so at most that many are held.
			for inFlight := 0; inFlight <= int(delivered-ackFloor); inFlight++ {
				for after := uint64(0); after <= top; after++ {
					raw := driftOf(delivered, ackFloor, inFlight, 0, after)
					seen[raw] = true
					for first := uint64(1); first <= top+2; first++ {
						judged := driftOf(delivered, ackFloor, inFlight, first, after)
						if judged == raw {
							continue
						}
						changes[raw] = true
						if !raw.firstMatters() {
							t.Errorf("delivered %d, ack floor %d, %d in flight, "+
								"checkpoint %d: judged %q on raw positions and %q "+
								"with a first record of %d, but the open does not "+
								"read the first record for %q", delivered, ackFloor,
								inFlight, after, raw, judged, first, raw)
						}
					}
				}
			}
		}
	}
	for _, d := range []consumerDrift{driftNone, driftAcknowledged,
		driftDelivered, driftInFlight, driftBehind} {
		if !seen[d] {
			t.Fatalf("no state judged %q on raw positions, so this sweep says "+
				"nothing about it — widen the stream", d)
		}
		if d.firstMatters() && !changes[d] {
			t.Errorf("the open reads the first record held for %q, which no first "+
				"record changes — a metadata request on the boot path for "+
				"nothing", d)
		}
	}
}

// ---- the fixtures ----------------------------------------------------- //

func openDomain(t *testing.T, stream, prefix string) (*Queue, *DomainLog) {
	t.Helper()
	q := domainQueue(t, DomainStream{
		Name: stream, Subjects: []string{prefix + ".>"},
		MaxBytes: 16 << 20, Duplicates: time.Minute,
	})
	log, err := q.DomainLog(t.Context(), stream)
	if err != nil {
		t.Fatalf("open %s: %v", stream, err)
	}
	return q, log
}

// openLeafDomain is [openDomain] on a member that SERVES LEAVES, as a data node does in a
// fleet with non-data nodes: such a server serves a request under two seconds old without
// asking whether anybody still listens for its answer.
func openLeafDomain(t *testing.T, stream, prefix string) (*Queue, *DomainLog) {
	t.Helper()
	q := newQueueWith(t, Config{
		ServerName: "member", LeafHost: "127.0.0.1", LeafPort: AnyPort,
		StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: testFleetAuth(),
	})
	if err := q.EnsureDomainStream(t.Context(), DomainStream{
		Name: stream, Subjects: []string{prefix + ".>"},
		MaxBytes: 16 << 20, Duplicates: time.Minute,
	}); err != nil {
		t.Fatalf("EnsureDomainStream: %v", err)
	}
	log, err := q.DomainLog(t.Context(), stream)
	if err != nil {
		t.Fatalf("open %s: %v", stream, err)
	}
	return q, log
}

func fetchAll(t *testing.T, c *DomainConsumer, want int) []statelog.Message {
	t.Helper()
	var out []statelog.Message
	for range 10 {
		batch, err := c.Fetch(t.Context(), want-len(out), 0, 500*time.Millisecond)
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		for _, msg := range batch {
			if err := msg.Ack(); err != nil {
				t.Fatalf("ack: %v", err)
			}
		}
		out = append(out, batch...)
		if len(out) >= want {
			break
		}
	}
	return out
}

// fetchUnacked is what a process that died before acknowledging was handed:
// the records are DELIVERED, and the broker holds each one against the
// in-flight ceiling until its ack window expires.
func fetchUnacked(t *testing.T, c *DomainConsumer, want int) []statelog.Message {
	t.Helper()
	var out []statelog.Message
	for range 10 {
		batch, err := c.Fetch(t.Context(), want-len(out), 0, 500*time.Millisecond)
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		out = append(out, batch...)
		if len(out) >= want {
			break
		}
	}
	return out
}

// awaitAcknowledged waits until the BROKER reports this consumer's
// acknowledgements applied through `through`, with nothing in flight, and
// fails the case if it never does.
//
// Sending them is not the same thing: [statelog.Message.Ack] is
// fire-and-forget, the server QUEUES each for the consumer's own goroutine,
// and a consumer lookup is answered by a separate API worker, so a reopen
// straight after a pull can judge the state from before they landed and
// rebuild. The deadline only bounds a broker that never applies them.
func awaitAcknowledged(t *testing.T, c *DomainConsumer, through uint64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		info, err := consumerInfo(t, c)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		if info.AckFloor.Stream == through && info.NumAckPending == 0 {
			return
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the broker never applied the last run's acknowledgements: "+
				"acknowledged through %d with %d in flight, want through %d with "+
				"none — without them this case is not the state it claims to "+
				"stage", info.AckFloor.Stream, info.NumAckPending, through)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

func appendN(t *testing.T, log *DomainLog, subject string, n int) {
	t.Helper()
	for i := range n {
		if _, _, err := log.Append(t.Context(), subject, "", nil, []byte(`{}`)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
}

// consumerCreates watches the broker announce the consumers it creates on
// stream: call it before the step that may rebuild one, and the returned
// function after it, for how often the consumer named name was created in
// between. A create is the broker's own RECORD of a rebuild; the creation
// instant is not, since two creates inside one clock tick stamp alike.
//
// The subscription is flushed before the step, as the broker announces only
// to a subject somebody listens on. One stream's announcements leave through
// one outbound queue in creation order, so the count ends at a fence consumer
// created after the step; the read's bound is liveness only.
func consumerCreates(t *testing.T, q *Queue, stream string) func(name string) int {
	t.Helper()
	prefix := server.JSAdvisoryConsumerCreatedPre + "." + stream + "."
	sub, err := q.nc.SubscribeSync(prefix + "*")
	if err != nil {
		t.Fatalf("subscribe to %s's consumer creates: %v", stream, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := q.nc.Flush(); err != nil {
		t.Fatalf("flush the subscription to %s's consumer creates: %v", stream, err)
	}
	return func(name string) int {
		t.Helper()
		fence := "fence-" + name
		if _, err := q.js.CreateConsumer(t.Context(), stream, jetstream.ConsumerConfig{Durable: fence}); err != nil {
			t.Fatalf("create the fence consumer on %s: %v", stream, err)
		}
		t.Cleanup(func() { _ = q.js.DeleteConsumer(context.WithoutCancel(t.Context()), stream, fence) })
		creates := 0
		for {
			msg, err := sub.NextMsg(10 * time.Second)
			if err != nil {
				t.Fatalf("the broker never announced the fence consumer it created on %s: %v", stream, err)
			}
			switch strings.TrimPrefix(msg.Subject, prefix) {
			case fence:
				return creates
			case name:
				creates++
			}
		}
	}
}

func seqOf(msgs []statelog.Message) uint64 {
	if len(msgs) == 0 {
		return 0
	}
	return msgs[0].Seq
}

func id(i int) string   { return string(rune('a' + i)) }
func itoa(i int) string { return string(rune('0' + i)) }

// A CANCELLED CONTEXT ENDS A GROUP'S BLOCKING READ, as a stop.
//
// [jetstream.MessagesContext.Next] takes no context and blocks until a message
// arrives or the iterator stops, so on a quiet log a reader that only
// cancelled waits for ever; the tracker's wake feed sits in this call for the
// node's life, and shutdown joins it. The wall clock is the assertion, since
// the hang is the symptom.
//
// The cancellation reaches the iterator two ways at once (the watcher's Drain
// and the read failing under it), and either must end in a nil delivery and a
// nil error: that is how the change feed tells a shutdown from a failure, and
// an error here is an error line on every clean stop.
func TestAGroupsBlockingReadEndsWithItsContext(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_GROUP_CANCEL", "crewlet.groupcancel")
	defer func() { _ = q.Stop(context.Background()) }()

	ctx, cancel := context.WithCancel(t.Context())
	group, _, err := log.Group(ctx, "waker", 0)
	if err != nil {
		t.Fatalf("open the group: %v", err)
	}
	// NOTHING IS PUBLISHED: an empty log, a company's usual state, is where
	// the blocking read never returns on its own.
	done := make(chan struct{})
	var readErr error
	go func() {
		defer close(done)
		for {
			delivery, err := group.Next(ctx)
			if err != nil || delivery == nil {
				readErr = err
				return
			}
		}
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("a group's blocking read outlived its cancelled context, so " +
			"anything joining it waits for ever")
	}
	if readErr != nil {
		t.Errorf("a cancelled read reported %v, want no error — the caller is "+
			"shutting down, and a shutdown reported as a failure is an error "+
			"line on every clean stop", readErr)
	}

	// AN EXPLICIT STOP IS THE SAME STOP, so a caller that also stops does
	// not panic on a second close.
	if err := group.Stop(); err != nil {
		t.Errorf("stopping an already-cancelled group: %v", err)
	}
	if err := group.Stop(); err != nil {
		t.Errorf("stopping twice: %v", err)
	}
}

// A RECORD THAT REACHES AN ABANDONED PULL GOES TO THE NEXT READER AT ONCE, not
// after the ack window.
//
// A fetch whose context ends leaves its pull request standing on the server
// for the rest of its wait, and a record appended then is delivered to it.
// Over a connection that stays open the next pull would wait out the ack
// window for it, and a read barrier appended then refuses every linearizable
// read as behind. The delivery lands in the handle's buffer, and the next
// fetch must hand it over waiting for nothing and asking for nothing.
//
// Mutation: drop a record that reaches no running fetch, and it never reaches
// the buffer.
func TestARecordReachingAnAbandonedPullIsHandedBack(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_ABANDON_LOG", "crewlet.abandon.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_ABANDON_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// THE ABANDONED PULL: a long wait, given up on almost at once.
	drain, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got, err := cons.Fetch(drain, 1, 0, 20*time.Second); len(got) != 0 {
		t.Fatalf("an empty log answered %d record(s) (%v)", len(got), err)
	}
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	// A record the standing pull is still asking for.
	appendN(t, log, "crewlet.abandon.log.task", 1)

	// DELIVERED TO THE PULL NOBODY IS RUNNING, and held for the next reader.
	// A delivery dropped on its way there is in flight until the ack window,
	// past the abandoned request's twenty seconds, so it never arrives.
	waitUntil(t, "the record delivered to the abandoned pull to be held for the "+
		"next fetch", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered) == 1
	})
	p.mu.Lock()
	sentBefore := p.sent
	p.mu.Unlock()
	got, err := cons.Fetch(t.Context(), 1, 0, 0)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("a fetch that waits for nothing took %d record(s) from %d, want "+
			"sequence 1 — the record delivered to the abandoned pull was held, and "+
			"not handed to the next reader at once", len(got), seqOf(got))
	}
	p.mu.Lock()
	asked := p.sent - sentBefore
	p.mu.Unlock()
	if asked != 0 {
		t.Errorf("a fetch holding the record sent the broker %d request(s) before "+
			"handing it over — what it already held was asked for again", asked)
	}
}

// A CLOSED HANDLE TAKES NOTHING THE NEXT READER OF ITS CONSUMER NEEDS.
//
// A stopped reader's last pull stands at the broker for the rest of its wait,
// and the broker serves the oldest request first, so over a connection that
// outlives the reader a record appended then would sit in the stopped
// reader's inbox until the ack window. Closing the handle drops the inbox, and
// the broker, finding no interest, serves the next reader's request.
//
// Read off whose buffer the record reaches, never the clock. Mutation: close
// the handle without releasing its pull, and the closed reader's buffer takes
// the record.
func TestAClosedHandleTakesNothingTheNextReaderNeeds(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_CLOSED_LOG", "crewlet.closed.log")
	first, err := q.DomainConsumer(t.Context(), "CREWLET_CLOSED_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	// THE STOPPED READER'S PULL: a long wait, given up on almost at once.
	drain, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got, err := first.Fetch(drain, 1, 0, 20*time.Second); len(got) != 0 {
		t.Fatalf("an empty log answered %d record(s) (%v)", len(got), err)
	}
	waitStanding(t, first)
	closed, err := first.standing()
	if err != nil {
		t.Fatalf("the stopped reader's pull: %v", err)
	}
	first.Close()

	// THE NEXT READER of the same consumer, which agrees with the rows and
	// is therefore kept rather than rebuilt, and its own request.
	second, err := q.DomainConsumer(t.Context(), "CREWLET_CLOSED_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(second.Close)
	next, err := second.standing()
	if err != nil {
		t.Fatalf("the next reader's pull: %v", err)
	}
	next.mu.Lock()
	_, err = next.request(1, 0, 20*time.Second)
	next.mu.Unlock()
	if err != nil {
		t.Fatalf("the next reader's request: %v", err)
	}
	appendN(t, log, "crewlet.closed.log.task", 1)

	held := func(p *puller) int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered)
	}
	waitUntil(t, "the record to reach one of the two readers", func() bool {
		return held(closed)+held(next) > 0
	})
	if n := held(closed); n != 0 {
		t.Fatalf("the closed reader's pull holds %d record(s): the broker delivered "+
			"the record to its standing request, where nobody reads it until the "+
			"ack window", n)
	}
	next.mu.Lock()
	sentBefore := next.sent
	next.mu.Unlock()
	got, err := second.Fetch(t.Context(), 1, 0, 0)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("a fetch that waits for nothing took %d record(s) from %d, want "+
			"sequence 1 — the record delivered to the next reader's request was "+
			"not handed over at once", len(got), seqOf(got))
	}
	next.mu.Lock()
	asked := next.sent - sentBefore
	next.mu.Unlock()
	if asked != 0 {
		t.Errorf("a fetch holding the record sent the broker %d request(s) before "+
			"handing it over — what it already held was asked for again", asked)
	}
}

// A RECORD DELIVERED TO A REQUEST THE CLIENT GAVE UP ON IS TAKEN BY THE NEXT
// FETCH — at once, never after the ack window.
//
// Client and server each end a request on their own clock, so under load the
// server serves one the client counts as over; made here directly, as a server
// running later than [pullGrace] looks. The record is awaited in the handle's
// buffer, and the next fetch must hand it over without asking the broker,
// which would answer that the consumer has nothing.
//
// Mutation: drop a delivery that answers a request the client no longer
// counts, and it never reaches the buffer; hand over the buffer only under a
// request of the fetch's own, and it asks the broker for what it holds.
func TestARecordDeliveredToARequestTheClientGaveUpOnIsTakenByTheNext(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_LATE_LOG", "crewlet.late.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_LATE_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got, err := cons.Fetch(t.Context(), 1, 0, 10*time.Millisecond); err != nil || len(got) != 0 {
		t.Fatalf("an empty log answered %d record(s), %v", len(got), err)
	}
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	p.mu.Lock()
	if _, err := p.request(1, 0, 20*time.Second); err != nil {
		p.mu.Unlock()
		t.Fatalf("a long request: %v", err)
	}
	// THE CLIENT HAS STOPPED COUNTING IT; the server has not.
	p.requests[len(p.requests)-1].until = time.Now().Add(-time.Second)
	p.mu.Unlock()
	waitStanding(t, cons)
	appendN(t, log, "crewlet.late.log.task", 1)

	// DELIVERED BEFORE THE FETCH BEGINS, into the buffer it takes from. A
	// dropped delivery is in flight until the ack window, past the
	// request's twenty seconds, so it never arrives.
	waitUntil(t, "the record delivered to the request the client gave up on to be "+
		"held for the next fetch", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered) == 1
	})
	p.mu.Lock()
	sentBefore := p.sent
	p.mu.Unlock()
	got, err := cons.Fetch(t.Context(), 1, 0, 0)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("a fetch that waits for nothing took %d record(s) from %d, want "+
			"sequence 1 — the record the server delivered to a request the client "+
			"had given up on was held, and not handed over at once",
			len(got), seqOf(got))
	}
	p.mu.Lock()
	asked := p.sent - sentBefore
	p.mu.Unlock()
	if asked != 0 {
		t.Errorf("a fetch holding the record sent the broker %d request(s) before "+
			"handing it over — what it already held was asked for again", asked)
	}
}

// A STATUS ENDS ONLY THE REQUEST IT NAMES, never the request standing after it.
//
// A finished request's status (`409 Batch Completed`, a `408`) can arrive
// after the client stopped counting it; counted against the oldest request it
// ends the next one, and the server serves one more than the client counts.
// Made here under the pull's lock: a no-wait request sent and counted out, the
// next sent, so the first's `404` comes once the second stands, which must
// still be counted and serve the next record. A fence behind it, once no
// longer counted, proves the first's status taken: the callback runs in order.
//
// Mutation: count a status against the oldest request, and the `404` ends the
// one standing; let a status end nothing, and the fence is never taken.
func TestAStatusEndsOnlyTheRequestItNames(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_NAMED_LOG", "crewlet.named.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_NAMED_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got, err := cons.Fetch(t.Context(), 1, 0, 10*time.Millisecond); err != nil || len(got) != 0 {
		t.Fatalf("an empty log answered %d record(s), %v", len(got), err)
	}
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	statusesBefore, err := p.sub.Delivered()
	if err != nil {
		t.Fatalf("the inbox's count: %v", err)
	}
	p.mu.Lock()
	// A request the server ends at once with a `404`, counted out here
	// before that status arrives...
	if _, err := p.request(1, 0, 0); err != nil {
		p.mu.Unlock()
		t.Fatalf("a no-wait request: %v", err)
	}
	p.requests = p.requests[:len(p.requests)-1]
	// ...and the request that follows it, standing when the status lands.
	if _, err := p.request(1, 0, 20*time.Second); err != nil {
		p.mu.Unlock()
		t.Fatalf("the next request: %v", err)
	}
	next := p.requests[len(p.requests)-1]
	// The `404` is at the inbox, its callback waiting on the lock held here.
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending, _, err := p.sub.Pending()
		if err != nil {
			p.mu.Unlock()
			t.Fatalf("the inbox's pending count: %v", err)
		}
		delivered, err := p.sub.Delivered()
		if err != nil {
			p.mu.Unlock()
			t.Fatalf("the inbox's count: %v", err)
		}
		if pending > 0 || delivered > statusesBefore {
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			p.mu.Unlock()
			t.Fatal("the server's 404 for a no-wait request never reached the inbox")
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	// THE FENCE, behind the first's `404` at the inbox.
	if _, err := p.request(1, 0, 0); err != nil {
		p.mu.Unlock()
		t.Fatalf("the fence: %v", err)
	}
	fence := p.requests[len(p.requests)-1]
	p.mu.Unlock()
	waitUntil(t, "the fence's own 404 to end it, behind the first's", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !slices.Contains(p.requests, fence)
	})
	p.mu.Lock()
	standing := len(p.requests) == 1 && p.requests[0] == next
	counted := len(p.requests)
	p.mu.Unlock()
	if !standing {
		t.Fatalf("the client counts %d request(s) after a status for one it had "+
			"already counted out — the status ended the request standing after "+
			"it, so the next fetch sends another while the server still serves "+
			"this one", counted)
	}

	appendN(t, log, "crewlet.named.log.task", 2)
	got, err := cons.Fetch(t.Context(), 1, 0, 5*time.Second)
	if err != nil || len(got) != 1 || seqOf(got) != 1 {
		t.Fatalf("the next fetch returned %d record(s) from %d, %v, want sequence 1",
			len(got), seqOf(got), err)
	}
	info, err := consumerInfo(t, cons)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	if info.NumAckPending != 1 {
		t.Fatalf("the consumer holds %d records in flight after a fetch that "+
			"returned 1 — a second request was sent beside the one standing",
			info.NumAckPending)
	}
}

// standPhantom makes the client count a request the server never received, as
// after a dropped connection or a lost ending status: only the client's own
// presumption ever ends it.
func standPhantom(t *testing.T, cons *DomainConsumer, until time.Duration) {
	t.Helper()
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	p.mu.Lock()
	p.requests = append(p.requests, &standingRequest{batch: 1, until: time.Now().Add(until)})
	p.mu.Unlock()
}

// A FETCH IS BOUNDED BY ITS WAIT AND THE GRACE even when the request it is
// waiting on never ends.
//
// The ending status is not guaranteed: a dropped connection loses the server's
// copy of a request, and a slow consumer's inbox drops a status like any
// message. A fetch that rechecks its deadline only when a delivery wakes it
// waits on nothing, and its applier applies nothing. The error discriminates:
// a fetch honouring the presumption returns nothing, cleanly, well inside the
// context's ten seconds.
func TestAFetchIsBoundedEvenWhenItsRequestNeverEnds(t *testing.T) {
	t.Parallel()
	q, _ := openDomain(t, "CREWLET_LOST_LOG", "crewlet.lost.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_LOST_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	standPhantom(t, cons, 300*time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := cons.Fetch(ctx, 1, 0, 50*time.Millisecond)
	if err != nil || len(got) != 0 {
		t.Fatalf("a fetch waiting on a request nothing serves answered %d record(s), "+
			"%v — want nothing, once the request is presumed gone", len(got), err)
	}
}

// A REQUEST LEFT STANDING DOES NOT KEEP THE NEXT FETCH FROM ASKING once it is
// presumed gone.
//
// A fetch sends a request only when none stands, so it waits on one an earlier
// fetch left behind; if that one never ends, only the presumption lets this
// fetch send its own. The fetch waits an hour, so one that asks only once its
// wait has passed never asks inside [waitStanding]'s or the case's bounds.
//
// Mutation: presume a request gone only on a wake, and the fetch does not ask
// until its hour has passed; never presume one gone, and it does not ask at
// all.
func TestARequestLeftStandingDoesNotKeepTheNextFetchFromAsking(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_LEFT_LOG", "crewlet.left.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_LEFT_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	standPhantom(t, cons, 200*time.Millisecond)
	type fetched struct {
		got []statelog.Message
		err error
	}
	done := make(chan fetched, 1)
	go func() {
		got, err := cons.Fetch(t.Context(), 1, 0, time.Hour)
		done <- fetched{got, err}
	}()
	waitStanding(t, cons)
	appendN(t, log, "crewlet.left.log.task", 1)
	select {
	case f := <-done:
		if f.err != nil || len(f.got) != 1 || seqOf(f.got) != 1 {
			t.Fatalf("the fetch returned %d record(s) from %d, %v, want sequence 1",
				len(f.got), seqOf(f.got), f.err)
		}
	// LIVENESS: a passing fetch returns once the record arrives, a failing
	// one in an hour; this only ends that wait.
	case <-time.After(15 * time.Second): //fixedwait:liveness
		t.Fatal("a record appended into a fetch's own request was not handed over")
	}
}

// standLong sends a request the server serves for twenty seconds through a
// handle's standing pull, and waits until the server holds it — what an
// engine's last fetch leaves behind when the engine stops.
func standLong(t *testing.T, cons *DomainConsumer, batch int) *puller {
	t.Helper()
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	p.mu.Lock()
	_, err = p.request(batch, 0, 20*time.Second)
	p.mu.Unlock()
	if err != nil {
		t.Fatalf("a long request: %v", err)
	}
	waitWaiting(t, cons, 1)
	return p
}

// waitWaiting waits until the server holds n requests on the consumer.
func waitWaiting(t *testing.T, cons *DomainConsumer, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := consumerInfo(t, cons)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		if info.NumWaiting >= n {
			return
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the server holds %d request(s) on %s, want %d — a request "+
				"did not reach it", info.NumWaiting, cons.name, n)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// A CLOSED HANDLE HANDS BACK WHAT IT HELD, to the next handle on the consumer
// at once.
//
// An engine stopped and another started over the same backends opens its own
// handle, and nobody reads the first one's buffer; the second fetch's twenty
// seconds end inside the thirty-second ack window, so a record left there is
// never handed over.
func TestAClosedHandleHandsBackWhatItHeld(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_HELD_LOG", "crewlet.held.log")
	first, err := q.DomainConsumer(t.Context(), "CREWLET_HELD_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	p := standLong(t, first, 1)
	// THE SUCCESSOR OPENS while nothing has been delivered, so the consumer
	// is kept: a rebuild would hand everything over again regardless.
	second, err := q.DomainConsumer(t.Context(), "CREWLET_HELD_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open the successor: %v", err)
	}
	appendN(t, log, "crewlet.held.log.task", 1)
	waitUntil(t, "the first handle to hold the record", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered) == 1
	})
	first.Close()
	got, err := second.Fetch(t.Context(), 1, 0, 20*time.Second)
	if err != nil || len(got) != 1 || seqOf(got) != 1 {
		t.Fatalf("the successor's fetch returned %d record(s) from %d, %v, want "+
			"sequence 1 — the record the closed handle held was not handed back",
			len(got), seqOf(got), err)
	}
	if _, err := first.Fetch(t.Context(), 1, 0, time.Millisecond); !errors.Is(err, errHandleClosed) {
		t.Errorf("a fetch through the closed handle answered %v, want it refused", err)
	}
}

// A CLOSED HANDLE'S STANDING REQUEST DOES NOT TAKE THE SUCCESSOR'S NEXT
// RECORD.
//
// The server serves a consumer's requests oldest first, so the closed handle's
// still-standing request would be served before the successor's: a read
// barrier of the second engine delivered to the first one's inbox. Run on a
// member that SERVES LEAVES, as a data node does in a fleet with non-data
// nodes, since such a server finds a request's reply across a link too.
func TestAClosedHandlesStandingRequestDoesNotTakeTheNextRecord(t *testing.T) {
	t.Parallel()
	q, log := openLeafDomain(t, "CREWLET_LATER_LOG", "crewlet.later.log")
	first, err := q.DomainConsumer(t.Context(), "CREWLET_LATER_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	p := standLong(t, first, 1)
	second, err := q.DomainConsumer(t.Context(), "CREWLET_LATER_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open the successor: %v", err)
	}
	first.Close()
	type fetched struct {
		got []statelog.Message
		err error
	}
	done := make(chan fetched, 1)
	go func() {
		got, err := second.Fetch(t.Context(), 1, 0, 20*time.Second)
		done <- fetched{got, err}
	}()
	waitWaiting(t, second, 2)
	appendN(t, log, "crewlet.later.log.task", 1)
	select {
	case f := <-done:
		if f.err != nil || len(f.got) != 1 || seqOf(f.got) != 1 {
			t.Fatalf("the successor's fetch returned %d record(s) from %d, %v, want "+
				"sequence 1 — the closed handle's request was served it",
				len(f.got), seqOf(f.got), f.err)
		}
	case <-time.After(25 * time.Second): //fixedwait:liveness
		t.Fatal("the successor's fetch did not return")
	}
	// AND THE INBOX IS GONE, so nothing the server still sends it can
	// reach it.
	waitUntil(t, "the closed handle's inbox to be drained", func() bool {
		return !p.sub.IsValid()
	})
}

// A RECORD IS HANDED OVER WITH ITS BURST, not at the end of the wait.
//
// One record does not end a pull request, so a fetch that read its request
// until it ended would hold a record for the rest of the wait.
// [statelog.Fetcher] waits for the FIRST record; the runner decides whether a
// partial run is worth another fetch. The fetch waits an hour, so one holding
// its records for its wait is still holding them when the case gives up.
//
// Mutation: hand the buffer over only once the request has ended or the wait
// has run out, never when the newest delivery says nothing follows it, and the
// fetch holds its records for the hour.
func TestARecordIsHandedOverWithItsBurst(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_BURST_LOG", "crewlet.burst.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_BURST_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	type fetched struct {
		got []statelog.Message
		err error
	}
	done := make(chan fetched, 1)
	go func() {
		got, err := cons.Fetch(t.Context(), statelog.FetchMessages, statelog.FetchBytes,
			time.Hour)
		done <- fetched{got, err}
	}()
	waitStanding(t, cons)
	appendN(t, log, "crewlet.burst.log.task", 3)
	select {
	case f := <-done:
		if f.err != nil || len(f.got) == 0 || seqOf(f.got) != 1 {
			t.Fatalf("the fetch returned %d record(s) from %d, %v", len(f.got), seqOf(f.got), f.err)
		}
	// LIVENESS: a passing fetch returns once the records arrive, a failing
	// one in an hour; this only ends that wait.
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("a fetch holding appended records was still holding them twenty " +
			"seconds in — it holds them for its wait of an hour")
	}
}

// waitStanding waits until the server holds a request for this consumer, so a
// record appended next is delivered to it rather than waiting for a request.
func waitStanding(t *testing.T, cons *DomainConsumer) {
	t.Helper()
	waitWaiting(t, cons, 1)
}

// waitUntil waits up to five seconds for cond, naming what it waited for.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("waited five seconds for %s", what)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
}

// idlePullBudget is the most one pull of an EMPTY log may allocate, heap
// bytes, whatever the bounds it carries.
//
// 64 KiB: an idle applier pulls twice a second ([statelog.FetchWait]), so
// ≤ 128 KiB/s of garbage per idle domain. The pull needs about 6.5 KiB (the
// server's side included, in this process), so this is ten times that and
// still below BOTH client-library fetches: the byte-bounded one's 32 MiB and
// the count-only one's ≈ 172 KiB at the applier's four thousand. A figure that
// grows with the BATCH a pull may receive is the defect.
const idlePullBudget = 64 << 10

// AN IDLE PULL ALLOCATES FOR WHAT IT RECEIVED, never for the batch it was
// allowed.
//
// The client library's fetches size two channels by the batch on every call
// ([idlePullBudget] has the figures), and the applier pulls every half second
// per domain for the node's life. It is no leak, so only the allocation rate
// shows it, and for a few hundred consumers that rate is an OOM kill.
//
// NOT PARALLEL: the measurement is the process's own allocation counter, which
// a concurrent case would add to.
func TestAnIdlePullAllocatesForWhatItReceived(t *testing.T) {
	q, _ := openDomain(t, "CREWLET_IDLE_PULL", "crewlet.idlepull")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_IDLE_PULL", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	pull := func() {
		got, err := cons.Fetch(t.Context(), statelog.FetchMessages,
			statelog.FetchBytes, 20*time.Millisecond)
		if err != nil || len(got) != 0 {
			t.Fatalf("an idle pull answered %d record(s), %v", len(got), err)
		}
	}
	pull() // the connection's first request warms its own buffers
	const pulls = 20
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range pulls {
		pull()
	}
	runtime.ReadMemStats(&after)
	per := (after.TotalAlloc - before.TotalAlloc) / pulls
	t.Logf("an idle pull allocated %d bytes", per)
	if per > idlePullBudget {
		t.Fatalf("an idle pull allocated %d KiB, and the budget is %d KiB — a "+
			"pull that sizes its buffers by the batch it MAY receive allocates "+
			"that on every call of an idle applier, twice a second per domain",
			per>>10, idlePullBudget>>10)
	}
}

// ONE PULL HONOURS BOTH OF ITS BOUNDS, and nothing past either is delivered.
//
// The applier asks for a count AND a byte total on every pull, one
// transaction's worth. Asserted at the BROKER, not on the returned slice: a
// record delivered and not returned is held in flight until the ack window,
// so the ack-pending count must equal what came back.
func TestAPullHonoursBothOfItsBounds(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_BOUNDS_LOG", "crewlet.bounds.log")
	body := []byte(`{"pad":"` + strings.Repeat("x", 1000) + `"}`)
	for i := range 6 {
		if _, _, err := log.Append(t.Context(), "crewlet.bounds.log.task", "", nil, body); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_BOUNDS_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	inFlight := func() int {
		t.Helper()
		info, err := consumerInfo(t, cons)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		return info.NumAckPending
	}

	// THE COUNT BINDS, under a byte bound that would admit all six.
	got, err := cons.Fetch(t.Context(), 3, 1<<20, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got) != 3 || seqOf(got) != 1 {
		t.Fatalf("a pull for 3 records under a 1 MiB bound returned %d from %d, "+
			"want 3 from 1", len(got), seqOf(got))
	}
	if n := inFlight(); n != 3 {
		t.Fatalf("the consumer holds %d records in flight after a pull that "+
			"returned 3 — the count was not the request's, so the broker "+
			"delivered past it", n)
	}

	// THE BYTES BIND, under a count that would admit all the rest: a
	// record here is a kilobyte and its envelope, so fifteen hundred bytes
	// holds one and not two.
	got, err = cons.Fetch(t.Context(), 100, 1500, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(got) != 1 || seqOf(got) != 4 {
		t.Fatalf("a pull bounded at 1500 bytes returned %d record(s) from %d, "+
			"want 1 from 4", len(got), seqOf(got))
	}
	if n := inFlight(); n != 4 {
		t.Fatalf("the consumer holds %d records in flight after pulls that "+
			"returned 4", n)
	}
}

// A PULL THE SERVER ENDS AS A FAILURE IS AN ERROR, never an empty batch.
//
// A wait running out or a bound met says nothing is there; a consumer deleted
// under a standing request says nothing CAN be, and an applier told the first
// would sit on a log it no longer reads and report itself caught up. It is
// reported when it comes: the fetch waits an hour, so one not woken by the
// failure is still waiting when the case gives up.
//
// Mutation: record a refusing status as an ordinary end, and the fetch asks
// the deleted consumer again rather than reporting anything; record it
// without waking the fetch, and the fetch reports it an hour later.
func TestAPullEndedAsAFailureReportsIt(t *testing.T) {
	t.Parallel()
	q, _ := openDomain(t, "CREWLET_REFUSED_LOG", "crewlet.refused.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_REFUSED_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := cons.Fetch(t.Context(), 10, 1<<20, time.Hour)
		done <- err
	}()
	// THE REQUEST MUST BE STANDING before the consumer goes, or the
	// deletion is a pull addressed to nothing rather than one cut off.
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := consumerInfo(t, cons)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		if info.NumWaiting > 0 {
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatal("the pull never reached the server")
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
	if err := q.JetStream().DeleteConsumer(t.Context(), "CREWLET_REFUSED_LOG", cons.Name()); err != nil {
		t.Fatalf("delete the consumer: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, jsapi.ErrPullRefused) {
			t.Fatalf("a pull whose consumer was deleted under it returned %v, "+
				"want the refusal — an empty answer reads as a quiet log", err)
		}
	// LIVENESS: a passing fetch returns once the failure arrives, a failing
	// one in an hour; this only ends that wait.
	case <-time.After(20 * time.Second): //fixedwait:liveness
		t.Fatal("a pull whose consumer was deleted under it went on waiting " +
			"for its whole expiry")
	}
}

// A PULL THAT FAILS DROPS WHAT IT HELD, never handing it to the fetch after it.
//
// The applier reads a failed fetch as the point after which the log may be another
// history (a broker restored under a running node ends its pulls); a record the pull's
// buffer kept would reach it as though delivered after. Staged with one buffered for a
// request outliving its fetch, the consumer recreated from the start: the next fetch
// fails too, at the new consumer's own count, where a kept record would be its answer.
//
// Mutations: leave what the failed fetch held for the next, and that hands over the
// record from before; record no failure from a refusing status, and the pull is never
// told.
func TestAFailedPullDropsWhatItHeld(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_HANDBACK_LOG"
	q, log := openDomain(t, stream, "crewlet.handback.log")
	cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	appendOne := func(i int) {
		t.Helper()
		if _, _, err := log.Append(t.Context(), "crewlet.handback.log.task."+id(i),
			"", nil, []byte(`{"n":`+itoa(i)+`}`)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	// THE FIRST RECORD, taken by a fetch whose request stands on after it
	// returns, with room for nine more.
	appendOne(1)
	got, err := cons.Fetch(t.Context(), 10, 1<<20, 10*time.Second)
	if err != nil || len(got) != 1 || seqOf(got) != 1 {
		t.Fatalf("the first fetch returned %d record(s) from %d (%v), want 1 from 1",
			len(got), seqOf(got), err)
	}
	// THE SECOND, delivered to that standing request with no fetch running:
	// the pull's buffer holds it.
	appendOne(2)
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := consumerInfo(t, cons)
		if err != nil {
			t.Fatalf("consumer info: %v", err)
		}
		if info.NumAckPending == 2 && info.NumWaiting > 0 {
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("the second record never reached the standing request: %d "+
				"in flight, %d waiting", info.NumAckPending, info.NumWaiting)
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}

	// THE FAILURE: the case waits for the PULL to be told, not for the
	// delete to return. The server answers the delete on the pull's inbox
	// (`409`) and on the delete's reply, dispatched on two goroutines nothing
	// orders, so a fetch as the delete returns could rightly hand the record
	// over before any failure. In the pull's inbox the record precedes the
	// status, so a pull told of its failure still holds the record.
	if err := q.JetStream().DeleteConsumer(t.Context(), stream, cons.Name()); err != nil {
		t.Fatalf("delete the consumer: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		failed, held := pullFailure(cons)
		if failed {
			if held != 1 {
				t.Fatalf("the pull was told of its failure holding %d record(s), "+
					"want the one delivered before it", held)
			}
			break
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatal("the pull was never told its consumer went")
		}
		time.Sleep(5 * time.Millisecond) //fixedwait:liveness
	}
	if _, err := cons.Fetch(t.Context(), 10, 1<<20, 5*time.Second); !errors.Is(err, jsapi.ErrPullRefused) {
		t.Fatalf("the fetch after the consumer went returned %v, want the refusal", err)
	}

	// THE BROKER AS IT NOW IS: the consumer again, from the start.
	if _, err := q.JetStream().CreateConsumer(t.Context(), stream,
		domainConsumerConfig(cons.Name(), 0)); err != nil {
		t.Fatalf("create the consumer again: %v", err)
	}
	// ONE MORE FAILED FETCH: nobody put this reader back, so to it the new consumer is
	// one that counts 1 after 2, and may stand past records it never had. A record the
	// pull held across its failure would be handed over here instead.
	if got, err := cons.Fetch(t.Context(), 10, 1<<20, 5*time.Second); !errors.Is(err, jsapi.ErrDeliveryLost) {
		t.Fatalf("the first fetch from a consumer made anew under its reader answered %v and %v, "+
			"want it refused", seqsOf(got), err)
	}
	// PUT BACK, as the loop puts it before it fetches again: both are delivered as they are now.
	if err := cons.ResumeAt(t.Context(), 0); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	if again := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(again, []uint64{1, 2}) {
		t.Fatalf("a reader put back at the start was handed %v, want 1 and 2", again)
	}
}

// pullFailure is whether c's standing pull has been told of a failure no fetch
// has reported yet, and how many records its buffer holds.
func pullFailure(c *DomainConsumer) (failed bool, held int) {
	c.mu.Lock()
	p := c.pull
	c.mu.Unlock()
	if p == nil {
		return false, 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.failure != nil, len(p.buffered)
}

// BenchmarkAnIdlePull is what one pull of an empty log costs, B/op being the
// figure [TestAnIdlePullAllocatesForWhatItReceived] bounds: ≈ 6.5 KiB here,
// against 32 MiB through the client library's byte-bounded fetch and
// ≈ 136 KiB through its count-only one.
func BenchmarkAnIdlePull(b *testing.B) {
	q, err := Open(b.Context(), Config{})
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	b.Cleanup(func() { _ = q.Stop(context.WithoutCancel(b.Context())) })
	if err := q.EnsureDomainStream(b.Context(), DomainStream{
		Name: "CREWLET_IDLE_BENCH", Subjects: []string{"crewlet.idlebench.>"},
		MaxBytes: 16 << 20, Duplicates: time.Minute,
	}); err != nil {
		b.Fatalf("stream: %v", err)
	}
	cons, err := q.DomainConsumer(b.Context(), "CREWLET_IDLE_BENCH", "node-a", 0)
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := cons.Fetch(b.Context(), statelog.FetchMessages,
			statelog.FetchBytes, time.Millisecond); err != nil {
			b.Fatalf("fetch: %v", err)
		}
	}
}

// A GROUP CREATED FROM A START BEGINS THERE, AND ONE THAT EXISTS WHERE IT
// STANDS. The start is the caller's record of where the group had got to, for
// the one case the durable position cannot answer: the consumer is gone.
// Created at the log's first record instead, a wake feed's group replays the
// whole retention as wakes. An existing group is the fleet's position, which a
// start never moves.
func TestAGroupCreatedFromAStartBeginsThereAndAnExistingOneWhereItStands(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_GROUP_START", "crewlet.groupstart")
	defer func() { _ = q.Stop(context.Background()) }()
	for i := range 8 {
		if _, _, err := log.Append(t.Context(), "crewlet.groupstart.task."+id(i), "", nil,
			[]byte(`{"n":`+itoa(i)+`}`)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	next := func(g *DomainGroup) *DomainDelivery {
		t.Helper()
		d, err := g.Next(t.Context())
		if err != nil || d == nil {
			t.Fatalf("read the group: %v, %v", d, err)
		}
		return d
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, created, err := log.Group(ctx, "waker", 6)
	if err != nil || !created {
		t.Fatalf("create the group from 6 = created %v, %v", created, err)
	}
	for want := uint64(6); want <= 8; want++ {
		d := next(started)
		if d.Seq != want {
			t.Fatalf("a group created from 6 delivered %d, want %d", d.Seq, want)
		}
		if err := d.Ack(); err != nil {
			t.Fatalf("ack: %v", err)
		}
	}
	if err := started.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	// ONE RECORD AFTER THE STOP, so the reopened group has exactly one to
	// hand over if it stands where it was, and the log's first if it was
	// moved back.
	if _, _, err := log.Append(t.Context(), "crewlet.groupstart.task.late", "", nil,
		[]byte(`{"n":9}`)); err != nil {
		t.Fatalf("append: %v", err)
	}

	again, created, err := log.Group(ctx, "waker", 1)
	if err != nil || created {
		t.Fatalf("open the existing group = created %v, %v; want it opened as it stands", created, err)
	}
	if d := next(again); d.Seq != 9 {
		t.Fatalf("an existing group asked to start at 1 delivered %d, want 9 where it stood", d.Seq)
	}
	_ = again.Stop()

	fresh, created, err := log.Group(ctx, "other", 0)
	if err != nil || !created {
		t.Fatalf("create a group with no start = created %v, %v", created, err)
	}
	defer func() { _ = fresh.Stop() }()
	if d := next(fresh); d.Seq != 1 {
		t.Fatalf("a group created with no start delivered %d first, want the log's first record", d.Seq)
	}
}

// A READER PUT BACK AT ITS CHECKPOINT HANDS OVER EVERYTHING PAST IT IN LOG ORDER, though
// some of it was delivered and held while a request already had the newer records. One
// never read from since it was placed is left alone.
//
// Mutations: the consumer kept as it is, and the records come back behind 5; the
// placement always rebuilt, and every boot pays a delete and a create a log.
func TestAReaderPutBackHandsOverInLogOrder(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_RESUME_LOG", "crewlet.resume.log")
	appendN(t, log, "crewlet.resume.log.task", 3)
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_RESUME_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	creates := consumerCreates(t, q, "CREWLET_RESUME_LOG")
	if err := cons.ResumeAt(t.Context(), 0); err != nil {
		t.Fatalf("ResumeAt on a consumer nobody read: %v", err)
	}
	if n := creates(cons.Name()); n != 0 {
		t.Fatalf("a consumer nobody read was rebuilt %d time(s) where it stood", n)
	}

	fetchUnacked(t, cons, 3)
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got, fetchErr := cons.Fetch(short, 10, 0, 20*time.Second); len(got) != 0 {
		t.Fatalf("a drained log answered %d record(s) (%v)", len(got), fetchErr)
	}
	appendN(t, log, "crewlet.resume.log.task", 2)
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	waitUntil(t, "the newer records to reach the pull's buffer", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered) == 2
	})
	if err := cons.ResumeAt(t.Context(), 1); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	if got := seqsOf(fetchAll(t, cons, 4)); !slices.Equal(got, []uint64{2, 3, 4, 5}) {
		t.Fatalf("a reader put back at 1 was handed %v, want 2 to 5 in order", got)
	}
	cons.Close()
	if err := cons.ResumeAt(t.Context(), 1); !errors.Is(err, errHandleClosed) {
		t.Fatalf("a closed handle was placed (%v)", err)
	}
}

// A DELIVERY THAT NEVER ARRIVED FAILS THE FETCH, with nothing newer handed over: the
// broker sends it again only once its ack window ends, and by then the reader of a log
// with gaps would have passed it. Put back at its checkpoint, the reader has them all.
//
// Mutations: no count, and the fetch answers 2 and 3; the count from the open left out,
// and a first delivery lost on a consumer that had delivered before is not noticed.
func TestADeliveryThatNeverArrivedFailsTheFetch(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]int{"a fresh consumer's first": 0, "a later one": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, "CREWLET_LOST_LOG", "crewlet.lost.log")
			cons, err := q.DomainConsumer(t.Context(), "CREWLET_LOST_LOG", "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.lost.log.task", before)
			fetchAll(t, cons, before)
			short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			if got, fetchErr := cons.Fetch(short, 10, 0, 20*time.Second); len(got) != 0 {
				t.Fatalf("a drained log answered %d record(s) (%v)", len(got), fetchErr)
			}
			p, err := cons.standing()
			if err != nil {
				t.Fatalf("the standing pull: %v", err)
			}

			// THE FIRST OF THREE IS LOST on the way: this pull never hears of it.
			var lost atomic.Bool
			heard := p.sub
			if p.sub, err = q.nc.Subscribe(p.inbox+".*", func(m *nats.Msg) {
				if lost.CompareAndSwap(false, true) {
					return
				}
				p.deliver(m)
			}); err != nil {
				t.Fatalf("listen in the pull's place: %v", err)
			}
			if err := heard.Unsubscribe(); err != nil {
				t.Fatalf("end the pull's own subscription: %v", err)
			}
			appendN(t, log, "crewlet.lost.log.task", 3)
			waitUntil(t, "the two after it to reach the pull's buffer", func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return len(p.buffered) == 2
			})
			if got, fetchErr := cons.Fetch(t.Context(), 10, 0, 0); !errors.Is(fetchErr, jsapi.ErrDeliveryLost) {
				t.Fatalf("the fetch after a lost delivery answered %v and %v", seqsOf(got), fetchErr)
			}
			if err := cons.ResumeAt(t.Context(), uint64(before)); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			want := []uint64{uint64(before) + 1, uint64(before) + 2, uint64(before) + 3}
			if got := seqsOf(fetchAll(t, cons, 3)); !slices.Equal(got, want) {
				t.Fatalf("a reader put back at %d was handed %v, want %v", before, got, want)
			}
		})
	}
}

// A CONSUMER MADE ANEW UNDER ITS READER FAILS THE FETCH: another handle placed it at 8,
// past records this reader never had, and its count starts again. Put back at its
// checkpoint, the reader has them all.
//
// Mutation: take only a step up for a loss, and the fetch answers 9 and 10 after 3.
func TestAConsumerMadeAnewUnderItsReaderFailsTheFetch(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_ANEW_LOG", "crewlet.anew.log")
	appendN(t, log, "crewlet.anew.log.task", 10)
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_ANEW_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got := seqsOf(fetchAll(t, cons, 3)); !slices.Equal(got, []uint64{1, 2, 3}) {
		t.Fatalf("the reader was handed %v, want 1 to 3", got)
	}
	if _, err := q.DomainConsumer(t.Context(), "CREWLET_ANEW_LOG", "node-a", 8); err != nil {
		t.Fatalf("place the consumer through another handle: %v", err)
	}
	if got, fetchErr := cons.Fetch(t.Context(), 10, 0, 0); !errors.Is(fetchErr, jsapi.ErrDeliveryLost) {
		t.Fatalf("a reader standing at 3 was handed %v (%v) by a consumer placed at 8", seqsOf(got), fetchErr)
	}
	if err := cons.ResumeAt(t.Context(), 3); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	if got := seqsOf(fetchAll(t, cons, 7)); !slices.Equal(got, []uint64{4, 5, 6, 7, 8, 9, 10}) {
		t.Fatalf("a reader put back at 3 was handed %v, want 4 to 10", got)
	}
}

// A READER AT ITS CHECKPOINT IS LEFT ALONE, its pull and its count with it: a pull ends
// whenever the consumer's leader moves, on every idle log at once. One that owes the
// reader anything is moved by its own leader, and hands it over. Only a place below what the
// reader acknowledged costs the metadata group a delete and a create: one still on its way
// would count for the record handed over again.
//
// Mutations: put back whatever it holds, and the first case pays for it; the state the
// broker answers not asked for, and each of the others stands until the ack window ends;
// what it acknowledged not looked at, or forgotten at a move, and the last ones are asked to
// move.
func TestAReaderAtItsCheckpointIsLeftAlone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// owe has the broker hold something of the reader's, which has 1 to 3.
		owe func(t *testing.T, log *DomainLog, cons *DomainConsumer)
		// opened is the checkpoint the consumer was made for, and after the one it goes
		// back to; reopened has another handle read it from 3 on, as a domain started again
		// in one process does.
		opened, after  uint64
		reopened       bool
		moved, rebuilt int
		want           []uint64
	}{
		"nothing owed": {
			owe:   func(*testing.T, *DomainLog, *DomainConsumer) {},
			after: 3, want: []uint64{4},
		},
		"a record it was handed and did not consume": {
			owe: func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
				appendN(t, log, "crewlet.alone.log.task", 1)
				fetchUnacked(t, cons, 1)
			},
			moved: 1, after: 3, want: []uint64{4, 5},
		},
		"a record that never arrived": {
			owe: func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
				appendN(t, log, "crewlet.alone.log.task", 1)
				other, err := cons.q.js.Consumer(t.Context(), cons.stream, cons.name)
				if err != nil {
					t.Fatalf("look the consumer up: %v", err)
				}
				if _, err := other.Next(jetstream.FetchMaxWait(10 * time.Second)); err != nil {
					t.Fatalf("take the delivery to lose: %v", err)
				}
			},
			moved: 1, after: 3, want: []uint64{4, 5},
		},
		"the log's last record, consumed and not acknowledged": {
			owe: func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
				appendN(t, log, "crewlet.alone.log.task", 1)
				fetchUnacked(t, cons, 1)
			},
			moved: 1, after: 4, want: []uint64{5},
		},
		"records it consumed past where it goes back to": {
			owe:     func(*testing.T, *DomainLog, *DomainConsumer) {},
			rebuilt: 1, after: 1, want: []uint64{2, 3, 4},
		},
		"records it consumed before it was last moved": {
			owe: func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
				appendN(t, log, "crewlet.alone.log.task", 1)
				fetchUnacked(t, cons, 1)
				if err := cons.ResumeAt(t.Context(), 3); err != nil {
					t.Fatalf("the move before: %v", err)
				}
			},
			rebuilt: 1, after: 1, want: []uint64{2, 3, 4, 5},
		},
		"records from before the consumer's start": {
			owe:    func(*testing.T, *DomainLog, *DomainConsumer) {},
			opened: 2, rebuilt: 1, after: 1, want: []uint64{2, 3, 4},
		},
		"records consumed through the handle before": {
			owe:      func(*testing.T, *DomainLog, *DomainConsumer) {},
			reopened: true, rebuilt: 1, after: 1, want: []uint64{2, 3, 4},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, "CREWLET_ALONE_LOG", "crewlet.alone.log")
			appendN(t, log, "crewlet.alone.log.task", 3)
			cons, err := q.DomainConsumer(t.Context(), "CREWLET_ALONE_LOG", "node-a", tc.opened)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			fetchAll(t, cons, 3-int(tc.opened))
			awaitAcknowledged(t, cons, 3)
			if tc.reopened {
				if cons, err = q.DomainConsumer(t.Context(), "CREWLET_ALONE_LOG", "node-a", 3); err != nil {
					t.Fatalf("open again: %v", err)
				}
			}
			tc.owe(t, log, cons)

			asked := &askedJS{JetStream: q.js}
			q.js = asked
			creates := consumerCreates(t, q, "CREWLET_ALONE_LOG")
			if err := cons.ResumeAt(t.Context(), tc.after); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			if n := creates(cons.Name()); n != tc.rebuilt || asked.moves != tc.moved {
				t.Errorf("the consumer was made anew %d time(s) and asked to move %d time(s), want %d and %d",
					n, asked.moves, tc.rebuilt, tc.moved)
			}
			appendN(t, log, "crewlet.alone.log.task", 1)
			if got := seqsOf(fetchAll(t, cons, len(tc.want))); !slices.Equal(got, tc.want) {
				t.Errorf("a reader put back at %d was handed %v, want %v", tc.after, got, tc.want)
			}
		})
	}
}

// A GAP ABOVE THE CHECKPOINT IS NOT AN ACKNOWLEDGEMENT. On a log that keeps one record a
// subject the broker's floor steps over a replaced record, to the one in flight behind it,
// so it stands past a checkpoint nothing was acknowledged past, and the reader is moved.
//
// Mutation: take the broker's floor for what the reader acknowledged, and it is made anew.
func TestAReaderBehindAGapIsMoved(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_GAPPED_LOG"
	q := domainQueue(t, DomainStream{
		Name: stream, Subjects: []string{"crewlet.gapped.log.>"},
		MaxBytes: 16 << 20, Duplicates: time.Minute, MaxPerSubject: 1,
	})
	log, err := q.DomainLog(t.Context(), stream)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	appendN(t, log, "crewlet.gapped.log.kept", 1)
	kept := fetchUnacked(t, cons, 1)
	appendN(t, log, "crewlet.gapped.log.replaced", 2)
	if got := seqsOf(fetchUnacked(t, cons, 1)); !slices.Equal(got, []uint64{3}) {
		t.Fatalf("the reader was handed %v behind the gap at 2, want 3", got)
	}
	if err := kept[0].Ack(); err != nil {
		t.Fatalf("acknowledge 1: %v", err)
	}
	waitUntil(t, "the broker's floor to pass the gap", func() bool {
		info, err := consumerInfo(t, cons)
		return err == nil && info.AckFloor.Stream == 2
	})

	asked := &askedJS{JetStream: q.js}
	q.js = asked
	creates := consumerCreates(t, q, stream)
	if err := cons.ResumeAt(t.Context(), 1); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	if n := creates(cons.Name()); n != 0 || asked.moves != 1 {
		t.Errorf("the consumer was made anew %d time(s) and asked to move %d time(s), want 0 and 1", n, asked.moves)
	}
	appendN(t, log, "crewlet.gapped.log.next", 1)
	if got := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(got, []uint64{3, 4}) {
		t.Errorf("a reader put back at 1 was handed %v, want 3 and 4", got)
	}
}

// askedJS counts the moves a consumer's leader is asked for. The first is carried out by
// nobody where unheard, as by a server that does not know it, and every one is answered with
// the consumer as it is and not carried out where stays.
type askedJS struct {
	jetstream.JetStream
	moves          int
	unheard, stays bool
}

func (f *askedJS) ResetConsumerToSequence(ctx context.Context, stream, consumer string,
	seq uint64) (*jetstream.ConsumerResetResponse, error) {

	f.moves++
	switch {
	case f.moves == 1 && f.unheard:
		return nil, nats.ErrTimeout
	case f.stays:
		cons, err := f.JetStream.Consumer(ctx, stream, consumer)
		if err != nil {
			return nil, err
		}
		return &jetstream.ConsumerResetResponse{ConsumerInfo: cons.CachedInfo(), ResetSeq: seq}, nil
	}
	return f.JetStream.ResetConsumerToSequence(ctx, stream, consumer, seq)
}

// A NODE'S READER ON A LOG WITH GAPS IS JUDGED BY WHAT THE LOG STILL HOLDS, on a real broker.
//
// The usage log keeps one record a subject, and the broker counts a record that a
// newer one replaced as handled, also while the node is down. So a floor past the checkpoint is
// what a restored database leaves, or what any restart does: the first is warned of, the
// second is not, and a reader that already stands in the right place is not made anew.
//
// Mutation: judge by the stream's first record, and five of them are warned of; from the first
// record past the checkpoint, and the last is kept, to hand over two records again.
func TestAReaderOnALogWithGapsIsJudgedByWhatTheLogHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before is written, a record a name, and take of it handed over, of which the
		// first acked are acknowledged; down is written once that reader is gone.
		before, down []string
		take, acked  int
		closed       bool
		// left is what the broker then says of it: delivered, floor, in flight.
		left  [3]uint64
		after uint64
		// drift and level are the line's the reopen writes, none for a reader it keeps;
		// next is what it hands over, up to a record written after it.
		drift consumerDrift
		level string
		next  []uint64
	}{
		{name: "one replaced before it was delivered", before: []string{"kept", "a", "a"}, take: 2, acked: 1,
			left: [3]uint64{3, 2, 1}, after: 1, drift: driftDelivered, level: "INFO", next: []uint64{3, 4}},
		{name: "all in flight replaced", before: []string{"kept", "a", "b"}, take: 3, acked: 1,
			down: []string{"a", "b"}, left: [3]uint64{3, 3, 0}, after: 1, next: []uint64{4, 5, 6}},
		{name: "all in flight replaced after a clean close", before: []string{"kept", "a", "b"}, take: 3, acked: 1,
			closed: true, down: []string{"a", "b"}, left: [3]uint64{3, 3, 0}, after: 1, next: []uint64{4, 5, 6}},
		{name: "one of two in flight replaced", before: []string{"kept", "a", "b"}, take: 3, acked: 1,
			down: []string{"a"}, left: [3]uint64{3, 2, 1}, after: 1, drift: driftDelivered, level: "INFO",
			next: []uint64{3, 4, 5}},
		{name: "acknowledged, the rows older", before: []string{"kept", "a", "b"}, take: 3, acked: 3,
			left: [3]uint64{3, 3, 0}, after: 1, drift: driftAcknowledged, level: "WARN", next: []uint64{2, 3, 4}},
		{name: "acknowledged and all replaced, the rows older", before: []string{"kept", "a", "b"}, take: 3, acked: 3,
			down: []string{"a", "b"}, left: [3]uint64{3, 3, 0}, after: 1, next: []uint64{4, 5, 6}},
		{name: "behind only what was replaced", before: []string{"kept"}, take: 1, acked: 1,
			down: []string{"a", "a"}, left: [3]uint64{1, 1, 0}, after: 2, next: []uint64{3, 4}},
		{name: "behind records still held", before: []string{"kept"}, take: 1, acked: 1,
			down: []string{"a", "b", "a"}, left: [3]uint64{1, 1, 0}, after: 4, drift: driftBehind, level: "INFO",
			next: []uint64{5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const stream, prefix = "CREWLET_REPLACED_LOG", "crewlet.replaced.log."
			q := domainQueue(t, DomainStream{
				Name: stream, Subjects: []string{prefix + ">"},
				MaxBytes: 16 << 20, Duplicates: time.Minute, MaxPerSubject: 1,
			})
			log, err := q.DomainLog(t.Context(), stream)
			if err != nil {
				t.Fatalf("open the log: %v", err)
			}
			last, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			write := func(names ...string) {
				for _, name := range names {
					appendN(t, log, prefix+name, 1)
				}
			}
			write(tc.before...)
			for _, msg := range fetchUnacked(t, last, tc.take)[:tc.acked] {
				if err := msg.Ack(); err != nil {
					t.Fatalf("acknowledge %d: %v", msg.Seq, err)
				}
			}
			left, err := last.placed()
			if err != nil {
				t.Fatalf("the last run's reader: %v", err)
			}
			if tc.closed {
				last.Close()
			}
			write(tc.down...)
			waitUntil(t, "the broker to count what the last run left", func() bool {
				info, err := left.Info(t.Context())
				return err == nil && [3]uint64{info.Delivered.Stream, info.AckFloor.Stream,
					uint64(info.NumAckPending)} == tc.left
			})

			// THE NEXT PROCESS'S QUEUE, whose lines the case reads.
			var logged bytes.Buffer
			next := &Queue{js: q.js, nc: q.nc, cfg: q.cfg, log: slog.New(slog.NewTextHandler(&logged, nil))}
			creates := consumerCreates(t, q, stream)
			again, err := next.DomainConsumer(t.Context(), stream, "node-a", tc.after)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			n := creates(again.Name())
			switch {
			case tc.drift == driftNone:
				if n != 0 || logged.Len() != 0 {
					t.Errorf("a reader in the right place was made anew %d time(s), saying %q", n, logged.String())
				}
			case n != 1:
				t.Errorf("the reader was made anew %d time(s), want once", n)
			default:
				line := logLine(t, &logged, "jetstream_domain_consumer_rebuilt")
				if !strings.Contains(line, "drift="+string(tc.drift)+" ") || !strings.Contains(line, "level="+tc.level+" ") {
					t.Errorf("want %s at %s, and the line is %s", tc.drift, tc.level, line)
				}
			}
			write("later")
			if got := seqsOf(fetchAll(t, again, len(tc.next))); !slices.Equal(got, tc.next) {
				t.Errorf("the reader at %d handed over %v, want %v", tc.after, got, tc.next)
			}
		})
	}
}

// THE FIRST RECORD HELD IS THE LOG'S OWN, whether the ones before it were trimmed, replaced or
// deleted, and the leader is asked for a record, whose payload comes with it, only by a log with
// gaps: a strict log's may be megabytes. The fleet's own logs refuse a delete, so this is on a
// stream without that rule.
//
// WHILE THE LOG HAS NO LEADER a member's word of its two ends does.
//
// Mutations: ask the leader without a gap, and the first read waits for an answer nobody gives; take
// a leader's word alone for the ends.
func TestTheFirstRecordHeldIsTheLogsOwn(t *testing.T) {
	t.Parallel()
	const name, prefix = "CREWLET_DELETABLE_LOG", "crewlet.deletable.log."
	ns, q := accountQueue(t, probeDomain())
	stream, err := q.js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: name, Subjects: []string{prefix + ">"}, MaxMsgsPerSubject: 1,
	})
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	log, err := q.DomainLog(t.Context(), name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	holds := func(state string, past, want uint64) {
		t.Helper()
		if got, err := q.firstHeld(t.Context(), name, past); err != nil || got != want {
			t.Errorf("%s: the first record held past %d is %d (%v), want %d", state, past, got, err, want)
		}
	}
	for _, record := range []string{"kept", "a", "b"} {
		appendN(t, log, prefix+record, 1)
	}
	subject := jsapitest.MsgGet(name)
	held := jsapitest.Hold(t, ns, subject, nats.Token(leaderReadsToken))
	holds("no gap", 1, 2)
	holds("no gap", 3, 4)
	appendN(t, log, prefix+"a", 1)
	holds("2 replaced by 4", 0, 1)
	holds("2 replaced by 4", 7, 8)
	if n := heldBefore(t, q, held, subject); n != 0 {
		t.Errorf("the leader was asked for %d record(s) where the stream's info says it all, want none", n)
	}
	held.Release()
	nobody := jsapitest.UnledAll(t, ns, jsapitest.StreamInfo(name), nats.Token(leaderReadsToken))
	holds("no leader", 0, 1)
	nobody.Release()

	holds("2 replaced by 4", 1, 3)
	if err := stream.DeleteMsg(t.Context(), 4); err != nil {
		t.Fatalf("delete the last record: %v", err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if s := info.State; s.FirstSeq != 1 || s.LastSeq != 4 || s.Msgs != 2 {
		t.Fatalf("the log holds %d records from %d to %d, want 1 and 3 with its end still at 4: the premise fails",
			s.Msgs, s.FirstSeq, s.LastSeq)
	}
	holds("4 deleted, the last", 1, 3)
	// Not past the log's end, which a leader's "none" is not taken for ([Queue.firstHeld]).
	holds("4 deleted, the last", 3, 4)

	// ACROSS A LEAF'S LINK, whose server closes it on a reply as large as this log's largest
	// record could make, the headers alone say it.
	held = jsapitest.Hold(t, ns, subject, nats.Token(leaderReadsToken))
	q.link.leaf = true
	holds("4 deleted, across a leaf's link", 1, 3)
	holds("4 deleted, across a leaf's link", 3, 4)
	q.link.leaf = false
	if n := heldBefore(t, q, held, subject); n != 0 {
		t.Errorf("the leader was asked for %d record(s) whose reply could close a leaf's link, want none", n)
	}
	held.Release()
	if err := log.Purge(t.Context(), 3); err != nil {
		t.Fatalf("trim: %v", err)
	}
	holds("trimmed to 3", 0, 3)
}

// A LEADER'S "NO MESSAGE FOUND" KEEPS NO READER: the server answers it for every error of its
// store, so of a log that still holds records past the checkpoint too. The reader had
// acknowledged them and the rows are older, so kept, it would never hand them over.
//
// Mutation: take the answer ([jsapi.ErrUnread], as the index still names them) for the
// log's end, and the reader is kept.
func TestALeadersNoMessageFoundKeepsNoReader(t *testing.T) {
	t.Parallel()
	spec := probeDomain()
	spec.MaxPerSubject = 1
	ns, q := accountQueue(t, spec)
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	for _, record := range []string{"kept", "a", "b", "a"} {
		appendN(t, log, "crewlet.probe.log."+record, 1)
	}
	last, err := q.DomainConsumer(t.Context(), spec.Name, "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got := seqsOf(fetchAll(t, last, 3)); !slices.Equal(got, []uint64{1, 3, 4}) {
		t.Fatalf("the last run was handed %v, want 1, 3 and 4", got)
	}
	waitUntil(t, "the broker to count them acknowledged", func() bool {
		info, err := consumerInfo(t, last)
		return err == nil && info.AckFloor.Stream == 4
	})

	held := jsapitest.Hold(t, ns, jsapitest.MsgGet(spec.Name), nats.Token(leaderReadsToken))
	go func() {
		for {
			read, err := held.Next(t.Context())
			if err != nil {
				return
			}
			if err := read.Refuse(server.NewJSNoMessageFoundError()); err != nil {
				t.Errorf("answer the read: %v", err)
			}
		}
	}()
	again, err := q.DomainConsumer(t.Context(), spec.Name, "node-a", 1)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if held.Count() == 0 {
		t.Fatal("the leader was never asked, so nothing here was answered")
	}
	info, err := consumerInfo(t, again)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	if info.Delivered.Stream != 1 {
		t.Fatalf("the reader stands at %d for rows at 1: 3 and 4 are held, and it never hands them over",
			info.Delivered.Stream)
	}
	if got := seqsOf(fetchAll(t, again, 2)); !slices.Equal(got, []uint64{3, 4}) {
		t.Errorf("the reader at 1 handed over %v, want 3 and 4", got)
	}
}

// A LEADER THAT GOES SILENT BETWEEN THE TWO READS HOLDS AN OPEN NO LONGER THAN ONE READ
// MAY TAKE, and the reader is then judged on the positions alone, which has it rebuilt.
//
// The info comes after two thirds of the lookup's ceiling, from a stub, as no broker's answer
// may reach a bubble; the leader's read is held where the broker would take it.
//
// Mutation: give the second read a ceiling of its own, and the two take longer than one may.
func TestALeaderSilentAfterItsInfoHoldsAnOpenNoLonger(t *testing.T) {
	t.Parallel()
	ns, q := accountQueue(t, probeDomain())
	subject := jsapitest.MsgGet(probeDomain().Name)
	held := jsapitest.Hold(t, ns, subject, nats.Token(leaderReadsToken))
	ceiling := q.provisioning().Lookup
	slow := &Queue{nc: q.nc, cfg: q.cfg, log: q.log, js: slowInfoJS{JetStream: q.js, takes: ceiling * 2 / 3,
		state: jetstream.StreamState{FirstSeq: 1, LastSeq: 5, Msgs: 3}}}
	cons := &DomainConsumer{q: slow, stream: probeDomain().Name, name: "reader"}
	inBubble(t, func(t *testing.T) {
		start := time.Now()
		drift, _, err := cons.driftFrom(context.Background(), &jetstream.ConsumerInfo{
			Delivered: jetstream.SequenceInfo{Stream: 3}, AckFloor: jetstream.SequenceInfo{Stream: 3}}, 1)
		if err == nil || drift != driftAcknowledged {
			t.Errorf("judged %q with the error %v, want the positions' own %q and the read's failure", drift, err,
				driftAcknowledged)
		}
		if took := time.Since(start); took != ceiling {
			t.Errorf("the two reads took %v, want the %v one may take", took, ceiling)
		}
	})
	if n := heldBefore(t, q, held, subject); n == 0 {
		t.Error("the leader was never asked, so nothing here was silent")
	}
}

// slowInfoJS answers a stream's info with state, once takes has passed.
type slowInfoJS struct {
	jetstream.JetStream
	takes time.Duration
	state jetstream.StreamState
}

func (f slowInfoJS) RequestWithContext(ctx context.Context, subject string, req []byte) (*nats.Msg, error) {
	if !strings.Contains(subject, ".STREAM.INFO.") {
		return f.Conn().RequestWithContext(ctx, subject, req)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(f.takes): //fixedwait:simulated the time a stream's info takes
		return reply(&jetstream.StreamInfo{State: f.state})
	}
}

// A PLACE THE LOG HAS NOT REACHED IS WAITED FOR, by a reader moved there as by one made
// there: what is written below it is never handed over, so a node whose rows are past the
// log's end refuses their reads ([statelog.Health.Established]).
func TestAPlaceTheLogHasNotReachedIsWaitedFor(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_AHEAD_LOG"
	for name, place := range map[string]func(t *testing.T, q *Queue, cons *DomainConsumer) *DomainConsumer{
		"moved there": func(t *testing.T, q *Queue, cons *DomainConsumer) *DomainConsumer {
			asked := &askedJS{JetStream: q.js}
			q.js = asked
			if err := cons.ResumeAt(t.Context(), 5); err != nil || asked.moves != 1 {
				t.Fatalf("ResumeAt past the log's end answered %v after %d move(s), want 1", err, asked.moves)
			}
			return cons
		},
		"made there": func(t *testing.T, q *Queue, _ *DomainConsumer) *DomainConsumer {
			cons, err := q.DomainConsumer(t.Context(), stream, "node-b", 5)
			if err != nil {
				t.Fatalf("open past the log's end: %v", err)
			}
			return cons
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, stream, "crewlet.ahead.log")
			cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.ahead.log.task", 3)
			fetchUnacked(t, cons, 3)
			cons = place(t, q, cons)
			appendN(t, log, "crewlet.ahead.log.task", 4)
			if got := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(got, []uint64{6, 7}) {
				t.Errorf("a reader placed after 5 on a log that ended at 3 was handed %v, want 6 and 7", got)
			}
		})
	}
}

// A READER IS MOVED ONLY ONCE NO REQUEST OF ITS OLD PULL STANDS. The broker serves that one
// first, so it would take the records put back to an inbox nobody reads, and the reader
// would have none of them before the ack window ends. A request that stands longer than an
// applier's has the reader rebuilt, which ends it.
//
// Mutation: the move asked for at once, and the next fetch of each case fails: the records
// put back went to the old request, and what follows them is out of the new pull's count.
func TestAReaderIsMovedOnceItsOldRequestEnded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stands         time.Duration
		moved, rebuilt int
	}{
		"the applier's":          {stands: statelog.FetchWait, moved: 1},
		"one that stands longer": {stands: 20 * time.Second, rebuilt: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openLeafDomain(t, "CREWLET_OLDPULL_LOG", "crewlet.oldpull.log")
			cons, err := q.DomainConsumer(t.Context(), "CREWLET_OLDPULL_LOG", "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.oldpull.log.task", 3)
			fetchUnacked(t, cons, 3)
			asked := &askedJS{JetStream: q.js}
			q.js = asked
			creates := consumerCreates(t, q, "CREWLET_OLDPULL_LOG")

			p, err := cons.standing()
			if err != nil {
				t.Fatalf("the standing pull: %v", err)
			}
			p.mu.Lock()
			_, err = p.request(10, 0, tc.stands)
			p.mu.Unlock()
			if err != nil {
				t.Fatalf("leave a request standing: %v", err)
			}
			if err := cons.ResumeAt(t.Context(), 0); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			if got := seqsOf(fetchAll(t, cons, 3)); !slices.Equal(got, []uint64{1, 2, 3}) {
				t.Errorf("the reader was handed %v once put back at 0, want 1 to 3", got)
			}
			if n := creates(cons.Name()); n != tc.rebuilt || asked.moves != tc.moved {
				t.Errorf("the consumer was made anew %d time(s) and asked to move %d time(s), want %d and %d",
					n, asked.moves, tc.rebuilt, tc.moved)
			}
		})
	}
}

// A REQUEST HAS ENDED ONCE ITS STATUS SAYS SO, or, where none comes, [lateEnd] past its own
// wait. One that stands longer than its caller waits has not, and a caller that stops hears
// so at once.
//
// Mutation: the wait taken for the end, and the second case leaves before a status that is
// only a round trip late.
func TestAnOldRequestIsWaitedOut(t *testing.T) {
	t.Parallel()
	const beat = 100 * time.Millisecond
	for name, tc := range map[string]struct {
		stands time.Duration
		// status is when the server says the request ended, and stops when the caller
		// does; zero is never.
		status, stops time.Duration
		ended         bool
		took          time.Duration
	}{
		"its status comes":        {stands: statelog.FetchWait, status: beat, ended: true, took: beat},
		"no status comes":         {stands: statelog.FetchWait, ended: true, took: statelog.FetchWait + lateEnd},
		"it stands longer":        {stands: 20 * time.Second, took: requestsEnd},
		"the caller stops before": {stands: statelog.FetchWait, stops: beat, took: beat},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				p := &puller{inbox: "_INBOX.old", wake: make(chan struct{}, 1),
					send: func(string, string, []byte) error { return nil }}
				p.mu.Lock()
				r, err := p.request(10, 0, tc.stands)
				p.mu.Unlock()
				if err != nil {
					t.Fatalf("request: %v", err)
				}
				if tc.status > 0 {
					time.AfterFunc(tc.status, func() {
						p.deliver(&nats.Msg{Subject: r.reply, Header: nats.Header{"Status": {"408"}}})
					})
				}
				ctx := t.Context()
				if tc.stops > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.stops)
					defer cancel()
				}
				began := time.Now()
				if ended := p.ended(ctx, requestsEnd); ended != tc.ended {
					t.Errorf("the request had ended: %t, want %t", ended, tc.ended)
				}
				if took := time.Since(began); took != tc.took {
					t.Errorf("it was waited for %s, want %s", took, tc.took)
				}
			})
		})
	}
}

// ONE LOSS MOVES ITS READER ONCE. A reader that a move left with nothing in order is made
// anew, whatever its server answered: moved again and again, it would never go on. A move
// that handed records over is done, and the next loss has its own.
//
// Mutations: a move after a move that brought nothing, and the second case makes none anew;
// a move never forgotten, and the first case does; the pull's count taken from the move's
// answer, and the second is handed 3 with 1 and 2 missing.
func TestALossMovesItsReaderOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		stays          bool
		moved, rebuilt int
	}{
		"each move places it":                            {moved: 2},
		"its server answers a move and carries out none": {stays: true, moved: 1, rebuilt: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, "CREWLET_ONCE_LOG", "crewlet.once.log")
			cons, err := q.DomainConsumer(t.Context(), "CREWLET_ONCE_LOG", "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.once.log.task", 5)
			fetchUnacked(t, cons, 2)
			asked := &askedJS{JetStream: q.js, stays: tc.stays}
			q.js = asked
			creates := consumerCreates(t, q, "CREWLET_ONCE_LOG")

			if err := cons.ResumeAt(t.Context(), 0); err != nil {
				t.Fatalf("ResumeAt after the first loss: %v", err)
			}
			got, fetchErr := cons.Fetch(t.Context(), 2, 0, 10*time.Second)
			if tc.stays && !errors.Is(fetchErr, jsapi.ErrDeliveryLost) {
				t.Fatalf("a reader that was not moved was handed %v (%v)", seqsOf(got), fetchErr)
			}
			if !tc.stays {
				if fetchErr != nil || !slices.Equal(seqsOf(got), []uint64{1, 2}) {
					t.Fatalf("a reader moved back to 0 was handed %v (%v), want 1 and 2", seqsOf(got), fetchErr)
				}
				other, err := cons.q.js.Consumer(t.Context(), cons.stream, cons.name)
				if err != nil {
					t.Fatalf("look the consumer up: %v", err)
				}
				if _, err := other.Next(jetstream.FetchMaxWait(10 * time.Second)); err != nil {
					t.Fatalf("take the delivery to lose: %v", err)
				}
				if got, err := cons.Fetch(t.Context(), 1, 0, 10*time.Second); !errors.Is(err, jsapi.ErrDeliveryLost) {
					t.Fatalf("the fetch behind the second loss answered %v (%v)", seqsOf(got), err)
				}
			}
			if err := cons.ResumeAt(t.Context(), 0); err != nil {
				t.Fatalf("ResumeAt after the second loss: %v", err)
			}
			if got := seqsOf(fetchAll(t, cons, 5)); !slices.Equal(got, []uint64{1, 2, 3, 4, 5}) {
				t.Errorf("the reader was handed %v once put back at 0, want 1 to 5", got)
			}
			if n := creates(cons.Name()); n != tc.rebuilt || asked.moves != tc.moved {
				t.Errorf("the consumer was made anew %d time(s) and asked to move %d time(s), want %d and %d",
					n, asked.moves, tc.rebuilt, tc.moved)
			}
		})
	}
}

// A FETCH THAT FAILS OTHERWISE SAYS NOTHING AGAINST THE MOVE: a leader that changes ends the
// first pull after one, and may take a delivery with it. The reader is moved again, where a
// rebuild would wait for the metadata group.
//
// Mutation: count every failed fetch against the move, and the consumer is made anew.
func TestALeaderChangeAfterAMoveIsMovedAgain(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_ENDED_LOG", "crewlet.ended.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_ENDED_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	appendN(t, log, "crewlet.ended.log.task", 2)
	fetchUnacked(t, cons, 2)
	asked := &askedJS{JetStream: q.js}
	q.js = asked
	creates := consumerCreates(t, q, "CREWLET_ENDED_LOG")
	if err := cons.ResumeAt(t.Context(), 0); err != nil {
		t.Fatalf("ResumeAt after the first loss: %v", err)
	}

	other, err := q.js.Consumer(t.Context(), cons.stream, cons.name)
	if err != nil {
		t.Fatalf("look the consumer up: %v", err)
	}
	if _, err := other.Next(jetstream.FetchMaxWait(10 * time.Second)); err != nil {
		t.Fatalf("take the delivery to lose: %v", err)
	}
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	p.deliver(&nats.Msg{Subject: p.inbox + ".0", Header: nats.Header{
		"Status": {"409"}, "Description": {"Leadership Change"}}})
	if got, err := cons.Fetch(t.Context(), 2, 0, 10*time.Second); err == nil || errors.Is(err, jsapi.ErrDeliveryLost) {
		t.Fatalf("the fetch its leader's change ended answered %v (%v)", seqsOf(got), err)
	}
	if err := cons.ResumeAt(t.Context(), 0); err != nil {
		t.Fatalf("ResumeAt after the leader's change: %v", err)
	}
	if got := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(got, []uint64{1, 2}) {
		t.Errorf("the reader was handed %v once put back at 0, want 1 and 2", got)
	}
	if n := creates(cons.Name()); n != 0 || asked.moves != 2 {
		t.Errorf("the consumer was made anew %d time(s) and asked to move %d time(s), want 0 and 2",
			n, asked.moves)
	}
}

// AN ANSWER OLDER THAN WHAT THE READER HOLDS DOES NOT KEEP ITS CONSUMER: a member that
// lags the leader answers for a consumer standing at the checkpoint, though it has handed
// over the record behind it, which the reader dropped and nothing would deliver again
// before newer ones.
//
// Mutation: judge the answer alone, and the consumer is taken for one in place.
func TestAnOlderAnswerDoesNotKeepAReadersConsumer(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_OLDER_LOG", "crewlet.older.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_OLDER_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	appendN(t, log, "crewlet.older.log.task", 2)
	fetchAll(t, cons, 2)
	awaitAcknowledged(t, cons, 2)
	older, err := consumerInfo(t, cons)
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	if drift, _, err := cons.standsAt(t.Context(), older, p, 2); err != nil || drift != driftNone {
		t.Fatalf("a drained reader's consumer does not stand at its checkpoint: %q (%v)", drift, err)
	}
	appendN(t, log, "crewlet.older.log.task", 1)
	fetchUnacked(t, cons, 1)
	if drift, _, err := cons.standsAt(t.Context(), older, p, 2); err != nil || drift != driftMiscounted {
		t.Fatalf("an answer from before the third record was judged %q (%v), want %q", drift, err, driftMiscounted)
	}
}

// A READER KEPT ON AN ANSWER THAT WAS OLD GOES BACK AT THE NEXT DELIVERY. A member that has
// just lost the lead can answer for the consumer as it was, standing at the checkpoint,
// while the one that leads now delivered a record nobody received, lost the consumer, or
// goes on from an earlier place. Nothing then stands still longer than it takes a record
// to be written, or the ack window to end: the last case's, a second long here.
//
// Mutation: a delivery out of the pull's count taken as it comes, and the reader is handed
// 5 with 4 missing, or 2 again.
func TestAReaderKeptOnAnOldAnswerGoesBackAtTheNextDelivery(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_OLD_LOG"
	lost := func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
		appendN(t, log, "crewlet.old.log.task", 1)
		other, err := cons.q.js.Consumer(t.Context(), cons.stream, cons.name)
		if err != nil {
			t.Fatalf("look the consumer up: %v", err)
		}
		if _, err := other.Next(jetstream.FetchMaxWait(10 * time.Second)); err != nil {
			t.Fatalf("take the delivery to lose: %v", err)
		}
	}
	for name, tc := range map[string]struct {
		since func(t *testing.T, log *DomainLog, cons *DomainConsumer)
		// idle has nothing written after it.
		idle bool
	}{
		"a record nobody received":                       {since: lost},
		"a record nobody received, and nothing after it": {since: lost, idle: true},
		"the consumer lost": {since: func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
			appendN(t, log, "crewlet.old.log.task", 1)
			if err := cons.q.js.DeleteConsumer(t.Context(), cons.stream, cons.name); err != nil {
				t.Fatalf("delete the consumer: %v", err)
			}
		}},
		"the consumer at an earlier place": {since: func(t *testing.T, log *DomainLog, cons *DomainConsumer) {
			appendN(t, log, "crewlet.old.log.task", 1)
			if err := cons.q.js.DeleteConsumer(t.Context(), cons.stream, cons.name); err != nil {
				t.Fatalf("delete the consumer: %v", err)
			}
			if _, err := cons.q.js.CreateConsumer(t.Context(), cons.stream,
				domainConsumerConfig(cons.name, 1)); err != nil {
				t.Fatalf("make the consumer at an earlier place: %v", err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, stream, "crewlet.old.log")
			cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.old.log.task", 3)
			fetchAll(t, cons, 3)
			awaitAcknowledged(t, cons, 3)
			if tc.idle {
				window := domainConsumerConfig(cons.Name(), 0)
				window.AckWait = time.Second
				if _, err := q.js.UpdateConsumer(t.Context(), stream, window); err != nil {
					t.Fatalf("shorten the consumer's ack window: %v", err)
				}
			}
			old, err := q.js.Consumer(t.Context(), stream, cons.Name())
			if err != nil {
				t.Fatalf("look the consumer up: %v", err)
			}
			tc.since(t, log, cons)

			live := q.js
			q.js = oldAnswerJS{JetStream: live, old: old}
			creates := consumerCreates(t, q, stream)
			if err := cons.ResumeAt(t.Context(), 3); err != nil {
				t.Fatalf("ResumeAt on the old answer: %v", err)
			}
			if n := creates(cons.Name()); n != 0 {
				t.Fatalf("the consumer was made anew %d time(s) on an answer that has it in place", n)
			}
			q.js = live

			want := []uint64{4}
			if !tc.idle {
				appendN(t, log, "crewlet.old.log.task", 1)
				want = append(want, 5)
			}
			if got, fetchErr := cons.Fetch(t.Context(), 10, 0, 10*time.Second); fetchErr == nil {
				t.Fatalf("a reader kept where its consumer no longer stood was handed %v, want the "+
					"fetch to fail", seqsOf(got))
			}
			if err := cons.ResumeAt(t.Context(), 3); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			if got := seqsOf(fetchAll(t, cons, len(want))); !slices.Equal(got, want) {
				t.Errorf("the reader was handed %v once put back at 3, want %v", got, want)
			}
		})
	}
}

// oldAnswerJS answers every consumer lookup with old, whatever the broker holds since.
type oldAnswerJS struct {
	jetstream.JetStream
	old jetstream.Consumer
}

func (f oldAnswerJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	return f.old, nil
}

// A WRITE THAT LANDS LATE COSTS ITS READER ONE FAILED FETCH: a move or a delete nobody
// answered is followed by another, and the first, held up on its way, then moves or deletes
// the consumer the reader went on with.
//
// Mutations: a refused fetch taken for a consumer in place, and none after the late delete
// is served; the pull's count not held to the consumer's, and the late move hands over 2
// and 3 again as if they were new.
func TestAWriteOfAReadersConsumerThatLandsLateIsHealed(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_LATE_LOG"
	for name, late := range map[string]func(t *testing.T, js jetstream.JetStream, consumer string){
		"the delete": func(t *testing.T, js jetstream.JetStream, consumer string) {
			if err := js.DeleteConsumer(t.Context(), stream, consumer); err != nil {
				t.Fatalf("land the first delete: %v", err)
			}
		},
		"the move": func(t *testing.T, js jetstream.JetStream, consumer string) {
			if _, err := js.ResetConsumerToSequence(t.Context(), stream, consumer, 2); err != nil {
				t.Fatalf("land the first move: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, stream, "crewlet.late.log")
			cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.late.log.task", 3)
			fetchUnacked(t, cons, 3)

			live := q.js
			held := &heldDeleteJS{JetStream: &askedJS{JetStream: live, unheard: true}}
			q.js = held
			creates := consumerCreates(t, q, stream)
			if err := cons.ResumeAt(t.Context(), 1); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			if n := creates(cons.Name()); held.asked != 2 || n != 1 {
				t.Fatalf("the reset asked for its delete %d time(s) and made the consumer %d time(s), "+
					"want 2 and 1", held.asked, n)
			}
			q.js = live
			if got := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(got, []uint64{2, 3}) {
				t.Fatalf("the reader was handed %v once put back at 1, want 2 and 3", got)
			}
			awaitAcknowledged(t, cons, 3)
			late(t, live, cons.Name())

			appendN(t, log, "crewlet.late.log.task", 1)
			if got, fetchErr := cons.Fetch(t.Context(), 10, 0, 10*time.Second); fetchErr == nil {
				t.Fatalf("a fetch from a consumer changed under its reader handed over %v, want it "+
					"to fail", seqsOf(got))
			}
			if err := cons.ResumeAt(t.Context(), 3); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			if got := seqsOf(fetchAll(t, cons, 1)); !slices.Equal(got, []uint64{4}) {
				t.Errorf("the reader was handed %v once put back at 3, want 4", got)
			}
		})
	}
}

// heldDeleteJS holds up the first delete it is asked for, which its caller hears nothing
// of, and carries out the rest.
type heldDeleteJS struct {
	jetstream.JetStream
	asked int
}

func (f *heldDeleteJS) DeleteConsumer(ctx context.Context, stream, consumer string) error {
	if f.asked++; f.asked == 1 {
		return nats.ErrTimeout
	}
	return f.JetStream.DeleteConsumer(ctx, stream, consumer)
}

// A MOVE NOBODY ANSWERED MAY LAND BEHIND THE NEXT ONE, with a rebuild that failed between
// the two. A loop that applies the record after its checkpoint, drops those before it and
// puts its reader back at a failure then has some records twice, skips none, and is through
// after one more failure.
//
// Mutation: the pull's count not held to the consumer's, and what the late move set back is
// handed over again with nothing said.
func TestAMoveThatLandsBehindTheNextOneIsHealed(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_OVERTAKEN_LOG"
	for name, tc := range map[string]struct {
		// applied is the checkpoint the first move lands at, and failures the fetches that
		// fail for it.
		applied  uint64
		failures int
	}{
		"before a record is handed over": {applied: 1},
		"with one applied":               {applied: 2, failures: 1},
		"with all but the last applied":  {applied: 4, failures: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q, log := openDomain(t, stream, "crewlet.overtaken.log")
			cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			appendN(t, log, "crewlet.overtaken.log.task", 5)
			fetchUnacked(t, cons, 5)

			live := q.js
			asked := &askedJS{JetStream: live, unheard: true}
			q.js = refusedDeleteJS{asked}
			if err := cons.ResumeAt(t.Context(), 1); err == nil {
				t.Fatal("ResumeAt reported a reader neither moved nor rebuilt")
			}
			if err := cons.ResumeAt(t.Context(), 1); err != nil || asked.moves != 2 {
				t.Fatalf("the second ResumeAt answered %v after %d move(s), want 2", err, asked.moves)
			}
			q.js = live

			cursor, failures, landed := uint64(1), 0, false
			for cursor < 5 {
				if cursor == tc.applied && !landed {
					if _, err := live.ResetConsumerToSequence(t.Context(), stream, cons.Name(), 2); err != nil {
						t.Fatalf("land the first move: %v", err)
					}
					landed = true
				}
				batch, fetchErr := cons.Fetch(t.Context(), 1, 0, 10*time.Second)
				if fetchErr != nil {
					if failures++; failures > tc.failures {
						t.Fatalf("fetch failure %d at %d, want %d: %v", failures, cursor, tc.failures, fetchErr)
					}
					if err := cons.ResumeAt(t.Context(), cursor); err != nil {
						t.Fatalf("ResumeAt: %v", err)
					}
				}
				for _, msg := range batch {
					if msg.Seq > cursor+1 {
						t.Fatalf("the reader was handed %d at %d", msg.Seq, cursor)
					}
					cursor = max(cursor, msg.Seq)
					if err := msg.Ack(); err != nil {
						t.Fatalf("ack: %v", err)
					}
				}
			}
			if failures != tc.failures {
				t.Errorf("%d fetch(es) failed for the move that landed late, want %d", failures, tc.failures)
			}
		})
	}
}

// refusedDeleteJS refuses every delete of a consumer, which stays.
type refusedDeleteJS struct{ jetstream.JetStream }

func (refusedDeleteJS) DeleteConsumer(context.Context, string, string) error {
	return &jetstream.APIError{Code: 500, ErrorCode: jetstream.ErrorCode(server.JSStreamGeneralErrorF),
		Description: "consumer delete failed"}
}

// A READER ITS OPEN COULD NOT REBUILD IS PLACED AS THE APPLIER STARTS: the open keeps it
// where it stood, below the checkpoint, and nothing is fetched from there.
//
// Mutation: take the kept one for a reader in place, and it hands over 1 to 3.
func TestAReaderItsOpenCouldNotRebuildIsPlacedAtTheStart(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_KEPT_LOG"
	q, log := openDomain(t, stream, "crewlet.kept.log")
	if _, err := q.DomainConsumer(t.Context(), stream, "node-a", 0); err != nil {
		t.Fatalf("open: %v", err)
	}
	appendN(t, log, "crewlet.kept.log.task", 3)
	live := q.js
	q.js = refusedDeleteJS{live}
	cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 3)
	if err != nil {
		t.Fatalf("open again at 3, the rebuild refused: %v", err)
	}
	q.js = live
	if err := cons.ResumeAt(t.Context(), 3); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	appendN(t, log, "crewlet.kept.log.task", 1)
	if got := seqsOf(fetchAll(t, cons, 1)); !slices.Equal(got, []uint64{4}) {
		t.Errorf("a reader kept below the checkpoint was handed %v once started at 3, want 4", got)
	}
}

// A MOVE NOBODY ANSWERED THAT LANDED IS FOUND BY THE NEXT CALL, which keeps the consumer:
// the reader's own pull and count went with the first, so nothing says it stands elsewhere.
//
// Mutation: the pull kept until the move is answered, and the reader is put back again.
func TestAMoveThatLandedUnheardIsKept(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_UNHEARD_LOG"
	q, log := openDomain(t, stream, "crewlet.unheard.log")
	cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	appendN(t, log, "crewlet.unheard.log.task", 3)
	fetchUnacked(t, cons, 3)

	live := q.js
	ctx, cancel := context.WithCancel(t.Context())
	q.js = &unheardMoveJS{JetStream: live, landed: cancel}
	if err := cons.ResumeAt(ctx, 1); err == nil {
		t.Fatal("ResumeAt reported a move nobody answered")
	}
	asked := &askedJS{JetStream: live}
	q.js = asked
	if err := cons.ResumeAt(t.Context(), 1); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	if asked.moves != 0 {
		t.Errorf("a consumer that had moved was asked to again %d time(s)", asked.moves)
	}
	if got := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(got, []uint64{2, 3}) {
		t.Errorf("the reader was handed %v once put back at 1, want 2 and 3", got)
	}
}

// unheardMoveJS carries a move out and ends its caller's wait in place of an answer.
type unheardMoveJS struct {
	jetstream.JetStream
	landed context.CancelFunc
}

func (f *unheardMoveJS) ResetConsumerToSequence(ctx context.Context, stream, consumer string,
	seq uint64) (*jetstream.ConsumerResetResponse, error) {

	if _, err := f.JetStream.ResetConsumerToSequence(ctx, stream, consumer, seq); err != nil {
		return nil, err
	}
	f.landed()
	return nil, ctx.Err()
}

// NO ANSWER DECIDES NOTHING: a reader the broker says nothing of is neither kept nor made
// anew. A rebuild is a write of the metadata group, which may be what doesn't answer, and
// the loop asks again. An answer decides, whichever it is; one from a consumer that stands
// elsewhere and is not moved, refused or unheard, has it made anew. Each move and each
// rebuild is a line of the log that says why, a warning where the rows went backwards.
//
// Mutations: no answer taken for a consumer that is gone, and the refused lookup deletes and
// creates; taken for one in place, and none of them says so; an unheard move waited for as
// long as the call may take, and its rebuild has no time left; a reader put back unsaid.
func TestNoAnswerNeitherKeepsNorRebuildsAReader(t *testing.T) {
	t.Parallel()
	at := func(delivered, acknowledged uint64) *jetstream.ConsumerInfo {
		return &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: delivered},
			AckFloor: jetstream.SequenceInfo{Stream: acknowledged}}
	}
	noLeader := &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
	refused := &jetstream.APIError{Code: 500, ErrorCode: jetstream.ErrorCode(server.JSStreamGeneralErrorF), Description: "failed"}
	for name, tc := range map[string]struct {
		js *silentJS
		// acked is the newest record the reader acknowledged.
		acked          uint64
		decides        bool
		moved, rebuilt int
		// says is what the one line the reader is put back under holds; none is no line.
		says []string
	}{
		"the lookup is never answered":            {js: &silentJS{lookup: nats.ErrTimeout}},
		"the lookup is refused":                   {js: &silentJS{lookup: refused}},
		"the first record held is refused":        {js: &silentJS{held: at(5, 3), first: refused}},
		"the lookup's group has no leader":        {js: &silentJS{lookup: noLeader}},
		"the first record held is never answered": {js: &silentJS{held: at(5, 3), first: nats.ErrTimeout}},
		"the consumer stands at the checkpoint":   {js: &silentJS{held: at(3, 3)}, decides: true},
		"the consumer stands past it": {js: &silentJS{held: at(5, 3)}, decides: true, moved: 1,
			says: []string{"jetstream_domain_consumer_moved", "INFO", "delivered_past_checkpoint"}},
		"past it, and its move is refused": {js: &silentJS{held: at(5, 3), move: jetstream.ErrConsumerInvalidReset},
			decides: true, moved: 1, rebuilt: 1,
			says: []string{"jetstream_domain_consumer_rebuilt", "INFO", "delivered_past_checkpoint", "invalid reset"}},
		"past it, and nobody answers its move": {js: &silentJS{held: at(5, 3), move: nats.ErrTimeout},
			decides: true, moved: 1, rebuilt: 1,
			says: []string{"jetstream_domain_consumer_rebuilt", "INFO", "did not move it: context deadline exceeded"}},
		"past it, and the reader acknowledged it": {js: &silentJS{held: at(5, 5)}, acked: 5, decides: true, rebuilt: 1,
			says: []string{"jetstream_domain_consumer_rebuilt", "WARN", "acknowledged_past_checkpoint", "past there, through 5"}},
		"past it, and only the broker's floor is": {js: &silentJS{held: at(5, 4)}, acked: 3, decides: true, moved: 1,
			says: []string{"jetstream_domain_consumer_moved", "INFO", "delivered_past_checkpoint", "ack_floor=4"}},
		"the broker says the consumer isn't its": {js: &silentJS{lookup: jetstream.ErrConsumerNotFound}, decides: true, rebuilt: 1,
			says: []string{"jetstream_domain_consumer_rebuilt", "INFO", "consumer_gone"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				var logged bytes.Buffer
				q := &Queue{js: tc.js, cfg: Config{ClusterName: "crewlet-test"},
					log: slog.New(slog.NewTextHandler(&logged, nil))}
				c := &DomainConsumer{q: q, stream: "CREWLET_PAGES_LOG", name: "statelog__silent"}
				c.noteAcked(tc.acked)
				err := c.ResumeAt(t.Context(), 3)
				if decided := err == nil; decided != tc.decides {
					t.Errorf("ResumeAt answered %v, want decided %v", err, tc.decides)
				}
				if tc.js.moves != tc.moved || tc.js.deletes != tc.rebuilt || tc.js.creates != tc.rebuilt {
					t.Errorf("the consumer was asked to move %d time(s), deleted %d and made %d, want %d, %d and %d",
						tc.js.moves, tc.js.deletes, tc.js.creates, tc.moved, tc.rebuilt, tc.rebuilt)
				}
				if tc.says == nil && logged.Len() > 0 {
					t.Errorf("a reader left as it was is a line of the log: %s", logged.String())
				}
				for _, said := range tc.says {
					if line := logLine(t, &logged, tc.says[0]); !strings.Contains(line, said) {
						t.Errorf("the line the reader was put back under lacks %q: %s", said, line)
					}
				}
			})
		})
	}
}

// A READER IS PUT BACK WHILE THE METADATA GROUP HAS NO LEADER, by its own group's. One that
// only a rebuild can put back is there soon after a leader stands: a write sent before is
// dropped, and the loop, which fetches nothing meanwhile, asks again long before the ack
// window it is there to undercut.
//
// Mutations: every reader rebuilt, and the first waits for the election; no bound on one
// attempt, and the second is back sixteen seconds in, at the term the first delete is
// asked again after.
func TestAReaderIsPutBackThoughTheMetadataGroupLostItsLeader(t *testing.T) {
	t.Parallel()
	const election = 6 * time.Second
	for name, tc := range map[string]struct {
		move    error
		within  time.Duration
		creates int
	}{
		"moved by its own leader": {},
		"a place its own leader refuses": {move: jetstream.ErrConsumerInvalidReset,
			within: election + resumeBound + statelog.ApplyRetryBeat, creates: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				began := time.Now()
				js := &silentJS{held: &jetstream.ConsumerInfo{Delivered: jetstream.SequenceInfo{Stream: 5}},
					move: tc.move, leaderless: func() bool { return time.Since(began) < election }}
				q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.Default()}
				c := &DomainConsumer{q: q, stream: "CREWLET_PAGES_LOG", name: "statelog__leaderless"}
				for c.ResumeAt(t.Context(), 3) != nil {
					time.Sleep(statelog.ApplyRetryBeat) // as the loop paces its first retry
				}
				if took := time.Since(began); took > tc.within {
					t.Errorf("the reader was put back %s in, want within %s: a leader stood after %s",
						took, tc.within, election)
				}
				if js.creates != tc.creates {
					t.Errorf("the consumer was made %d time(s), want %d", js.creates, tc.creates)
				}
			})
		})
	}
}

// silentJS is a broker holding one consumer, which may answer its lookup, its stream's or
// its move with an error alone. A move that times out is one nobody answers.
type silentJS struct {
	ledFake
	held                    *jetstream.ConsumerInfo
	lookup, first, move     error
	moves, deletes, creates int

	// leaderless, when set, is whether the metadata group has no leader, and drops the
	// writes it is sent.
	leaderless func() bool
}

// write is one write of the metadata group: 150 ms, about what it takes on a loaded fleet of
// three, or no answer at all while the group has no leader.
func (f *silentJS) write(ctx context.Context) error {
	if f.leaderless != nil && f.leaderless() {
		<-ctx.Done()
		return ctx.Err()
	}
	written, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	<-written.Done()
	return ctx.Err()
}

func (f *silentJS) Consumer(context.Context, string, string) (jetstream.Consumer, error) {
	if f.lookup != nil {
		return nil, f.lookup
	}
	return reportingConsumer{info: f.held}, nil
}

func (f *silentJS) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	if f.first != nil {
		return nil, f.first
	}
	return holdsFrom(1)
}

func (f *silentJS) ResetConsumerToSequence(ctx context.Context, _, _ string,
	seq uint64) (*jetstream.ConsumerResetResponse, error) {

	f.moves++
	if errors.Is(f.move, nats.ErrTimeout) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.move != nil {
		return nil, f.move
	}
	return &jetstream.ConsumerResetResponse{ConsumerInfo: &jetstream.ConsumerInfo{
		Delivered: jetstream.SequenceInfo{Stream: seq - 1}}, ResetSeq: seq}, nil
}

func (f *silentJS) DeleteConsumer(ctx context.Context, _, _ string) error {
	if err := f.write(ctx); err != nil {
		return err
	}
	f.deletes++
	return nil
}

func (f *silentJS) CreateConsumer(ctx context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	if err := f.write(ctx); err != nil {
		return nil, err
	}
	f.creates++
	return reportingConsumer{info: madeFrom(cfg)}, nil
}

// A READER MADE AGAIN RIGHT AFTER ITS DELETE STARTS WHERE IT WAS ASKED TO, whatever the
// deleted one left on the broker's disk: its state file, which the broker takes for the new
// one's, or a write of it still under way, over which the create fails. Each is laid there
// as the first delete is answered, and the broker is the real one.
//
// Mutations: the create's answer not judged, and the reader made over the state file skips 2
// to 4; [jsprovision.Timing.Remake] left at the first create, and the other is refused.
func TestAReaderMadeOverWhatTheDeletedOneLeftStartsAtItsPlace(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_LEFT_LOG"
	for name, leave := range map[string]func(dir string, state []byte) error{
		"its state": func(dir string, state []byte) error {
			return os.WriteFile(filepath.Join(dir, "o.dat"), state, 0o600)
		},
		"a write under way": func(dir string, _ []byte) error {
			return os.Mkdir(filepath.Join(dir, "o.dat.tmp"), 0o700)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := newQueueWith(t, Config{StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes})
			if err := q.EnsureDomainStream(t.Context(), DomainStream{Name: stream,
				Subjects: []string{"crewlet.left.log.>"}, MaxBytes: 16 << 20, Duplicates: time.Minute}); err != nil {
				t.Fatalf("EnsureDomainStream: %v", err)
			}
			log, err := q.DomainLog(t.Context(), stream)
			if err != nil {
				t.Fatalf("open the log: %v", err)
			}
			cons, err := q.DomainConsumer(t.Context(), stream, "node-a", 0)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			dir := filepath.Join(q.cfg.StoreDir, "jetstream", "$G", "streams", stream, "obs", cons.Name())
			made, err := os.ReadFile(filepath.Join(dir, "o.dat"))
			if err != nil {
				t.Fatalf("read the state the broker made the consumer with: %v", err)
			}
			appendN(t, log, "crewlet.left.log.task", 4)
			fetchAll(t, cons, 4)
			awaitAcknowledged(t, cons, 4)
			var state []byte
			waitUntil(t, "the broker to write what the reader read", func() bool {
				state, err = os.ReadFile(filepath.Join(dir, "o.dat"))
				return err == nil && !bytes.Equal(state, made)
			})

			js := &leavingJS{JetStream: q.js, leave: func() error {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return err
				}
				return leave(dir, state)
			}}
			q.js = js
			if err := cons.Reset(t.Context(), 1); err != nil {
				t.Fatalf("Reset: %v", err)
			}
			if js.deletes != 2 {
				t.Errorf("the consumer was deleted %d time(s), want 2: once more for what the first left", js.deletes)
			}
			if got := seqsOf(fetchAll(t, cons, 3)); !slices.Equal(got, []uint64{2, 3, 4}) {
				t.Errorf("a reader made again at 1 was handed %v, want 2 to 4", got)
			}
		})
	}
}

// leavingJS has leave run as the first delete it is asked for is answered.
type leavingJS struct {
	jetstream.JetStream
	leave   func() error
	deletes int
}

func (f *leavingJS) DeleteConsumer(ctx context.Context, stream, consumer string) error {
	err := f.JetStream.DeleteConsumer(ctx, stream, consumer)
	if f.deletes++; f.deletes == 1 && err == nil {
		return f.leave()
	}
	return err
}

// A RESET'S DELETE OUTLIVES ITS CALLER until it is answered, for [resumeBound] at most: a
// loop halted while it rebuilds its reader is followed by a reset of the same reader, whose
// create must not meet the first delete still at work.
//
// So does each later one, after a create the deleted reader's files failed.
//
// Mutations: the delete on the caller's own context, and it is given up as the caller is;
// the first alone outliving it, and the third case is; no bound, and the second waits the
// provisioning budget out.
func TestAResetsDeleteOutlivesItsCaller(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// halted is the delete the caller is halted in.
		halted  int
		answers bool
		waits   time.Duration
	}{
		"answered":       {halted: 1, answers: true},
		"never answered": {halted: 1, waits: resumeBound},
		"never answered, after a create that failed": {halted: 2,
			waits: jsprovision.Clustered(true).Timing().PlacementRetry + resumeBound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				js := &haltedDeleteJS{halt: cancel, halted: tc.halted, answers: tc.answers}
				q := &Queue{js: js, cfg: Config{ClusterName: "crewlet-test"}, log: slog.Default()}
				c := &DomainConsumer{q: q, stream: "CREWLET_PAGES_LOG", name: "statelog__halted"}
				began := time.Now()
				if err := c.Reset(ctx, 3); !errors.Is(err, context.Canceled) {
					t.Errorf("a reset whose caller was halted answered %v, want that it was canceled", err)
				}
				if took := time.Since(began); took != tc.waits {
					t.Errorf("the reset waited %s for its delete, want %s", took, tc.waits)
				}
				if js.givenUp == tc.answers {
					t.Errorf("the delete was given up: %v, want %v", js.givenUp, !tc.answers)
				}
			})
		})
	}
}

// haltedDeleteJS has the caller halted while it waits for a delete's answer.
type haltedDeleteJS struct {
	jetstream.JetStream
	halt             context.CancelFunc
	halted           int
	answers          bool
	givenUp          bool
	deletes, creates int
}

func (f *haltedDeleteJS) DeleteConsumer(ctx context.Context, _, _ string) error {
	if f.deletes++; f.deletes != f.halted {
		return nil
	}
	f.halt()
	if !f.answers {
		<-ctx.Done()
	}
	f.givenUp = ctx.Err() != nil
	return ctx.Err()
}

func (f *haltedDeleteJS) CreateConsumer(ctx context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	if f.creates++; f.creates < f.halted {
		return nil, &jetstream.APIError{Code: 500, ErrorCode: jetstream.JSErrCodeConsumerCreate,
			Description: "error creating store for consumer"}
	}
	return reportingConsumer{info: madeFrom(cfg)}, ctx.Err()
}

// A DELETE STILL AT WORK WHEN ITS WAIT RUNS OUT is what the next reset meets: the reader is
// gone by name and its state is not, so every create takes the old place until the files
// go. The reset ends at the place it was asked for, or, where they never go, in an error
// naming the reader, that place and the one the broker answers.
//
// Mutation: the create's answer not judged, and both cases end at once, past the checkpoint.
func TestAResetBesideADeleteStillAtWorkEndsAtItsPlaceOrSaysWhere(t *testing.T) {
	t.Parallel()
	const name = "statelog__slow"
	for title, tc := range map[string]struct {
		// ends is how long the first delete is at work.
		ends time.Duration
		says []string
	}{
		"the files go after the wait": {ends: resumeBound + 2*time.Second},
		"the files never go": {ends: time.Hour, says: []string{name, "at 1:", "delivered through 4",
			"acknowledged through 4"}},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				until := time.Now().Add(tc.ends)
				js := &slowDeleteJS{gone: func() bool { return !time.Now().Before(until) }}
				q := &Queue{js: js, log: slog.Default()}
				c := &DomainConsumer{q: q, stream: "CREWLET_PAGES_LOG", name: name}
				halted, halt := context.WithCancel(t.Context())
				js.halt = halt
				if err := c.Reset(halted, 1); !errors.Is(err, context.Canceled) {
					t.Fatalf("the halted loop's reset answered %v, want that it was canceled", err)
				}

				err := c.Reset(t.Context(), 1)
				if tc.says == nil {
					if err != nil || c.place != 2 || c.cons.CachedInfo().Delivered.Stream != 1 {
						t.Fatalf("the reset beside it answered %v with the reader at %d, want it at 2", err, c.place)
					}
					if js.creates < 2 {
						t.Errorf("the reader was made %d time(s): it never met the old state, so the case is empty", js.creates)
					}
					return
				}
				if !errors.Is(err, jsprovision.ErrLeftover) || c.cons != nil {
					t.Fatalf("the reset answered %v and holds %v, want the leftover said and no reader", err, c.cons)
				}
				for _, said := range tc.says {
					if !strings.Contains(err.Error(), said) {
						t.Errorf("the error lacks %q: %v", said, err)
					}
				}
			})
		})
	}
}

// slowDeleteJS is a broker whose first delete takes the consumer off its stream at once and
// is at its files until they are gone, which a create meanwhile takes for its own.
type slowDeleteJS struct {
	ledFake
	gone             func() bool
	halt             context.CancelFunc
	deletes, creates int
}

func (f *slowDeleteJS) DeleteConsumer(ctx context.Context, _, _ string) error {
	if f.deletes++; f.deletes > 1 {
		return jetstream.ErrConsumerNotFound
	}
	f.halt()
	<-ctx.Done()
	return ctx.Err()
}

func (f *slowDeleteJS) CreateConsumer(_ context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.creates++
	info := madeFrom(cfg)
	if !f.gone() {
		info.Delivered.Stream, info.AckFloor.Stream = 4, 4
	}
	return reportingConsumer{info: info}, nil
}

func (f *slowDeleteJS) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	return holdsFrom(1)
}

// A READER WHOSE PLACE COULD NOT BE JUDGED IS MADE ONCE AND LOOKED AT AGAIN: on a trimmed log
// the broker starts it at the first record held, past the checkpoint, which is sound only
// where that record was read. Unread, a reset says the read's error, an open comes up on
// it, and the loop's next start finds it in place without making it again.
//
// Mutations: the read's error dropped, and it is made again until the budget ends; its
// place taken for the one asked for, and the start never looks.
func TestAReaderWhosePlaceIsUnreadIsMadeOnceAndLookedAtAgain(t *testing.T) {
	t.Parallel()
	unreadable := errors.New("stream info refused")
	for _, opened := range []bool{false, true} {
		t.Run(fmt.Sprintf("opened %t", opened), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				js := &trimmedJS{unreadable: unreadable}
				var logged bytes.Buffer
				q := &Queue{js: js, log: slog.New(slog.NewTextHandler(&logged, nil))}
				c := &DomainConsumer{q: q, stream: "CREWLET_PAGES_LOG", name: "statelog__trimmed"}
				var err error
				if opened {
					if c, err = q.DomainConsumer(t.Context(), "CREWLET_PAGES_LOG", "node-0", 1); err != nil {
						t.Fatalf("a reader whose place was unread failed the open: %v", err)
					}
					if line := logLine(t, &logged, "jetstream_domain_consumer_rebuilt"); !strings.Contains(line,
						"the applier's start looks again") {
						t.Errorf("the open does not say the new reader's place is unread: %s", line)
					}
				} else if err = c.Reset(t.Context(), 1); !errors.Is(err, unreadable) ||
					errors.Is(err, jsprovision.ErrLeftover) {
					t.Fatalf("Reset answered %v, want the read's error and nothing of a leftover", err)
				}
				if js.deletes != 1 || js.creates != 1 {
					t.Errorf("the reader was deleted %d time(s) and made %d, want once each", js.deletes, js.creates)
				}

				js.unreadable = nil
				reads := js.reads
				if err := c.ResumeAt(t.Context(), 1); err != nil || c.place != 2 {
					t.Fatalf("the loop's start answered %v with the reader at %d, want it at 2", err, c.place)
				}
				if js.reads == reads || js.deletes != 1 {
					t.Errorf("the start read the log %d time(s) and had %d delete(s) in all, want a look and no more "+
						"than the first", js.reads-reads, js.deletes)
				}
			})
		})
	}
}

// trimmedJS is a broker whose log holds nothing below 5, which a reader made there starts
// at, and which answers what it holds once unreadable is nil.
type trimmedJS struct {
	ledFake
	unreadable              error
	deletes, creates, reads int
}

func (f *trimmedJS) at4(cfg jetstream.ConsumerConfig) jetstream.Consumer {
	info := madeFrom(cfg)
	info.Delivered.Stream, info.AckFloor.Stream = 4, 4
	return reportingConsumer{info: info}
}

func (f *trimmedJS) Consumer(_ context.Context, _, name string) (jetstream.Consumer, error) {
	return f.at4(domainConsumerConfig(name, 1)), nil
}

func (f *trimmedJS) DeleteConsumer(context.Context, string, string) error {
	f.deletes++
	return nil
}

func (f *trimmedJS) CreateConsumer(_ context.Context, _ string,
	cfg jetstream.ConsumerConfig) (jetstream.Consumer, error) {

	f.creates++
	return f.at4(cfg), nil
}

func (f *trimmedJS) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	if f.reads++; f.unreadable != nil {
		return nil, f.unreadable
	}
	return holdsFrom(5)
}

// A CONSUMER LOST BEFORE IT DELIVERED ANYTHING COMES BACK: its reader's pull is refused
// as one not yet reachable is, so putting the reader back asks the broker which it is.
//
// Mutation: take a pull nothing arrived on for a consumer in place, and every fetch after
// it is refused for good.
func TestAConsumerLostBeforeItsFirstDeliveryComesBack(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_GONE_LOG", "crewlet.gone.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_GONE_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := q.JetStream().DeleteConsumer(t.Context(), "CREWLET_GONE_LOG", cons.Name()); err != nil {
		t.Fatalf("delete the consumer: %v", err)
	}
	appendN(t, log, "crewlet.gone.log.task", 2)
	if got, fetchErr := cons.Fetch(t.Context(), 10, 0, 5*time.Second); !errors.Is(fetchErr, jsapi.ErrPullRefused) {
		t.Fatalf("a fetch from a consumer the broker lost answered %v and %v, want it refused", seqsOf(got), fetchErr)
	}
	if err := cons.ResumeAt(t.Context(), 0); err != nil {
		t.Fatalf("ResumeAt: %v", err)
	}
	if got := seqsOf(fetchAll(t, cons, 2)); !slices.Equal(got, []uint64{1, 2}) {
		t.Fatalf("a reader put back at the start was handed %v, want 1 and 2", got)
	}
}

// WHAT A PULL HANDED OVER REACHES ITS CALLER, also when the caller's context has ended
// since: neither the buffer nor the broker holds it for the next fetch, so dropped here
// it is in flight until the ack window ends.
//
// Mutation: answer the ended context first, and the record comes back half a minute later.
func TestARecordHandedOverAsTheContextEndsIsNotDropped(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_ENDED_LOG", "crewlet.ended.log")
	cons, err := q.DomainConsumer(t.Context(), "CREWLET_ENDED_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	drain, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got, fetchErr := cons.Fetch(drain, 1, 0, 20*time.Second); len(got) != 0 {
		t.Fatalf("an empty log answered %d record(s) (%v)", len(got), fetchErr)
	}
	p, err := cons.standing()
	if err != nil {
		t.Fatalf("the standing pull: %v", err)
	}
	appendN(t, log, "crewlet.ended.log.task", 1)
	waitUntil(t, "the record to reach the pull's buffer", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered) == 1
	})
	ended, end := context.WithCancel(t.Context())
	end()
	got, err := cons.Fetch(ended, 1, 0, 0)
	if len(got) == 0 {
		got, err = cons.Fetch(t.Context(), 1, 0, 2*time.Second)
	}
	if err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("the record the pull handed to a caller that was ending reached nobody: %d record(s), %v", len(got), err)
	}
}

// WHAT A CLOSED HANDLE GAVE BACK IS TOLD FROM WHAT WAS LOST: one record handed over is
// no gap, and a second behind it is one, since the broker can deliver a newer record
// between the two, which the reader of a log with gaps would then have passed.
//
// Mutations: every gap a loss, and the first case fails; none on a first delivery, and
// the second reads past what it never had; only a step up a loss, and a count gone back
// is read past.
func TestAReaderTellsWhatWasHandedOverFromWhatWasLost(t *testing.T) {
	t.Parallel()
	delivery := func(p *puller, times, seq, n uint64) {
		p.deliver(&nats.Msg{Subject: "in", Sub: &nats.Subscription{}, Data: []byte("{}"),
			Reply: fmt.Sprintf("$JS.ACK.S.C.%d.%d.%d.0.0", times, seq, n)})
	}
	for name, tc := range map[string]struct {
		times, seq, n uint64
		inFlight      int
		lost          bool
	}{
		"one in flight at the open":         {times: 2, seq: 1, n: 2, inFlight: 1, lost: true},
		"the record handed over":            {times: 2, seq: 1, n: 2},
		"handed over twice":                 {times: 3, seq: 1, n: 3},
		"the first of two handed over":      {times: 2, seq: 1, n: 3, lost: true},
		"a newer one before what was given": {times: 1, seq: 2, n: 2, lost: true},
		"nothing missed":                    {times: 1, seq: 1, n: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _ := scriptedPuller()
			p.countFrom(&jetstream.ConsumerInfo{NumAckPending: tc.inFlight})
			delivery(p, tc.times, tc.seq, tc.n)
			if got := errors.Is(p.failure, jsapi.ErrDeliveryLost); got != tc.lost {
				t.Errorf("a first delivery of record %d, its %dth, counted %d: lost %v (%v), want %v",
					tc.seq, tc.times, tc.n, got, p.failure, tc.lost)
			}
			// ONCE ONE ARRIVED, every count but the next is a loss: past it, the same
			// again, and gone back.
			for _, n := range []uint64{tc.n + 2, tc.n + 2, 1} {
				p.failure = nil
				after := p.arrived
				delivery(p, 2, tc.seq+1, n)
				if !errors.Is(p.failure, jsapi.ErrDeliveryLost) {
					t.Errorf("a delivery counted %d was taken for the next after %d", n, after)
				}
			}
			p.failure = nil
			if delivery(p, 1, tc.seq+2, 2); p.failure != nil {
				t.Errorf("the next delivery was refused (%v)", p.failure)
			}
		})
	}
}

// TWO RECORDS HANDED OVER COST THEIR READER ONE FAILED FETCH: put back at its checkpoint,
// as every loop puts it, it has every record in the log's order, well inside the ack window.
//
// Mutation: the reader left where it stands, and the third record comes first.
func TestAReaderSettlesAfterTwoRecordsHandedOver(t *testing.T) {
	t.Parallel()
	q, log := openDomain(t, "CREWLET_TWO_LOG", "crewlet.two.log")
	first, err := q.DomainConsumer(t.Context(), "CREWLET_TWO_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	p := standLong(t, first, 2)
	second, err := q.DomainConsumer(t.Context(), "CREWLET_TWO_LOG", "node-a", 0)
	if err != nil {
		t.Fatalf("open the successor: %v", err)
	}
	appendN(t, log, "crewlet.two.log.task", 2)
	waitUntil(t, "the first handle to hold both records", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.buffered) == 2
	})
	first.Close()
	appendN(t, log, "crewlet.two.log.task", 1)

	failed, got := 0, []uint64{}
	for deadline := time.Now().Add(20 * time.Second); len(got) < 3; {
		if !time.Now().Before(deadline) { //fixedwait:measure a poll's own deadline
			t.Fatalf("%v arrived, want 1 to 3", got)
		}
		msgs, fetchErr := second.Fetch(t.Context(), 3, 0, time.Second)
		if fetchErr != nil {
			if !errors.Is(fetchErr, jsapi.ErrDeliveryLost) {
				t.Fatalf("fetch: %v", fetchErr)
			}
			failed++
			// WHERE THE LOOP STANDS: nothing arrived before the failure.
			if err := second.ResumeAt(t.Context(), 0); err != nil {
				t.Fatalf("ResumeAt: %v", err)
			}
			got = got[:0]
			continue
		}
		for _, m := range msgs {
			if err := m.Ack(); err != nil {
				t.Fatalf("ack %d: %v", m.Seq, err)
			}
			got = append(got, m.Seq)
		}
	}
	if failed != 1 {
		t.Errorf("%d fetches failed, want one", failed)
	}
	if !slices.Equal(got, []uint64{1, 2, 3}) {
		t.Errorf("the successor was handed %v, want 1 to 3 in order", got)
	}
}
