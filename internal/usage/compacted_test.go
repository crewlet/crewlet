package usage_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// A NODE THAT REPLAYS THE COMPACTED LOG HOLDS WHAT A NODE THAT FOLLOWED IT
// HOLDS (ADR-0014).
//
// The log keeps one message per subject: a day published again moves past
// every subject published after it, and a node that joins later replays only
// each subject's newest message, in an order no writer chose. Each record
// replaces its subject's rows and an older one is refused, so the replay lands
// exactly the follower's rows. Mutation, checked red: a seat's day kept at its
// first record (the apply's guard reading any held version as newer).
func TestAReplayOfTheCompactedLogHoldsWhatItsFollowerHolds(t *testing.T) {
	t.Parallel()
	own, follower := openStore(t), openStore(t)
	at := time.Date(2026, 9, 23, 15, 0, 0, 0, santiago)
	ev := &events{t: t, db: own}
	ev.phase(at.Add(-3*time.Hour), "seat-1", "t1", "execute", "", 400, 40)
	ev.phase(at.Add(-3*time.Hour+time.Minute), "seat-2", "t2", "execute", "", 300, 30)

	p, log := newPublisher(t, "node-a", own, follower, at)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	// SEAT-1'S DAY GROWS, so its subject is published again, past seat-2's.
	ev.phase(at.Add(-time.Hour), "seat-1", "t3", "execute", "", 200, 20)
	if err := p.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}

	// THE STREAM AS COMPACTION LEAVES IT: each subject's newest message, at
	// the sequence it was acknowledged at (the loopback's, one a publish).
	subjects := make([]string, len(log.payloads))
	newest := map[string]int{}
	var firstSeen []string
	for i, body := range log.payloads {
		env, err := usage.Domain{}.Envelope(body)
		if err != nil {
			t.Fatalf("envelope %d: %v", i, err)
		}
		subjects[i] = env.Subject.String()
		if _, seen := newest[subjects[i]]; !seen {
			firstSeen = append(firstSeen, subjects[i])
		}
		newest[subjects[i]] = i
	}
	kept := make([]int, 0, len(newest))
	for _, i := range newest {
		kept = append(kept, i)
	}
	slices.Sort(kept)
	keptOrder := make([]string, len(kept))
	for n, i := range kept {
		keptOrder[n] = subjects[i]
	}
	if slices.Equal(keptOrder, firstSeen) {
		t.Fatalf("the premise: no subject moved past another (%v), so the "+
			"replay below is the follower's own order", keptOrder)
	}

	replayer := openStore(t)
	for _, i := range kept {
		env, err := usage.Domain{}.Envelope(log.payloads[i])
		if err != nil {
			t.Fatalf("envelope %d: %v", i, err)
		}
		rec := statelog.Record{
			Envelope: env,
			Position: statelog.Position{Stream: usage.Domain{}.Stream().Name,
				Generation: 1, Seq: uint64(i + 1)},
			Payload: log.payloads[i],
		}
		if err := applyRecord(t.Context(), replayer, rec); err != nil {
			t.Fatalf("replay %s: %v", subjects[i], err)
		}
	}

	followed, replayed := dump(t, follower), dump(t, replayer)
	if len(followed["usage_tokens"]) == 0 {
		t.Fatal("the premise: the follower holds no tokens")
	}
	for _, table := range sortedKeys(followed) {
		if !slices.Equal(followed[table], replayed[table]) {
			t.Errorf("%s differs between the node that followed the log and the "+
				"one that replayed it compacted:\nfollowed %v\nreplayed %v",
				table, followed[table], replayed[table])
		}
	}
}
