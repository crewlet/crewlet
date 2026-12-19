package control

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httprelay"
)

// figuresOf is a measure's figures as a trace carries them.
func figuresOf(samples int, p50, p95 int64) *types.LatencyMeasure {
	return &types.LatencyMeasure{Samples: samples, P50MS: p50, P95MS: p95}
}

// sameLatency reports whether a and b carry the same figures, null alike.
func sameLatency(a, b *types.HoldLatency) bool {
	same := func(x, y *types.LatencyMeasure) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return (a == nil) == (b == nil) && (a == nil || same(a.KeyToPaint, b.KeyToPaint) && same(a.Box, b.Box))
}

// A HOLD'S LATENCY IS THE NEAREST-RANK PERCENTILE OF ITS SAMPLES: a tenure's
// trace carries each measure's count, p50 and p95, each a sample: key_to_paint
// from the figures its person's panel hands on beside later batches, through
// the input channel as directly, never from another person's batch; and box
// from its frames' tags, each tag's for its newest batch alone. Each is taken
// once a batch and only for one the tenure queued; a measure with no sample is
// null, a tenure with neither traces none, and a run ending under a hold
// traces what it took. Mutations, each red: average instead; take a tag's
// figure for every batch it lists, or for its oldest; take a second tag of one
// seq, a figure of a seq never queued, or figures before the owner step; hand
// the job none from the input channel; trace none at a run's end.
func TestAHoldsLatencyIsTheNearestRankPercentileOfItsSamples(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		srv := newInputServer(t, jobOpenings{verdict: httprelay.Serve, job: j.Job})
		figures := map[int64][]browser.LatencySample{
			2: {{Seq: 1, KeyToPaintMS: 40}},
			3: {{Seq: 2, KeyToPaintMS: 10}, {Seq: 1, KeyToPaintMS: 5000}},
			4: {{Seq: 3, KeyToPaintMS: 30}},
			6: {{Seq: 5, KeyToPaintMS: 7}},
		}
		// TWENTY BATCHES, seq 5 never queued, each answered so none waits.
		for seq := int64(1); seq <= 21; seq++ {
			if seq == 5 {
				continue
			}
			time.Sleep(time.Second / browser.BatchRate)
			if a := j.Batch(gone(t), owner, epoch, clickOf(seq), figures[seq]); a.result != InputPending {
				t.Fatalf("batch %d was answered %+v, want it queued", seq, a)
			}
			j.Outcome(appliedOf(epoch, seq))
		}
		time.Sleep(time.Second / browser.BatchRate)
		req := batchRequestOf(launch, owner, epoch, clickOf(22))
		req.Latency = []browser.LatencySample{{Seq: 4, KeyToPaintMS: 20}}
		if rep, ok := askInput(t, srv, caseWires().inputs, req); !ok || rep.Result != InputPending {
			t.Fatalf("a batch on the channel was answered %v %+v, want it queued", ok, rep)
		}
		other := owner
		other.Person, other.Take = uuid.New(), uuid.New()
		figure := []browser.LatencySample{{Seq: 6, KeyToPaintMS: 60}}
		if a := j.Batch(gone(t), other, epoch, clickOf(23), figure); a.result != InputControlNotHeld {
			t.Fatalf("another person's batch, naming batch 6's figure, was answered %+v, want %s", a,
				InputControlNotHeld)
		}
		for seq := int64(2); seq <= 20; seq += 2 {
			j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{seq - 1, seq}, BoxMS: seq * 10})
		}
		j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{2}, BoxMS: 9000})
		j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{5}, BoxMS: 9000})
		j.Frame(&browser.BatchTag{Epoch: epoch + 1, Seqs: []int64{7}, BoxMS: 9000})
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		j.Report(reportOf(epoch, 0, 1))
		synctest.Wait()
		want := &types.HoldLatency{KeyToPaint: figuresOf(4, 20, 40), Box: figuresOf(10, 100, 200)}
		if got := b.traced(); len(got) != 1 || !sameLatency(got[0].Latency, want) {
			t.Fatalf("the tenure was traced %+v, want key_to_paint %+v and box %+v", got, *want.KeyToPaint,
				*want.Box)
		}

		owner, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		time.Sleep(time.Second / browser.BatchRate)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
			t.Fatalf("the next tenure's batch was answered %+v, want it queued", a)
		}
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		j.Report(reportOf(epoch, 0, 2))
		synctest.Wait()
		if got := b.traced(); len(got) != 2 || got[1].Latency != nil {
			t.Fatalf("a tenure with no sample was traced %+v, want no latency", got[1:])
		}

		owner, epoch = take(t, s, launch, "lee")
		synctest.Wait()
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		time.Sleep(time.Second / browser.BatchRate)
		if a := j.Batch(gone(t), owner, epoch, clickOf(1), nil); a.result != InputPending {
			t.Fatalf("the last tenure's batch was answered %+v, want it queued", a)
		}
		j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{1}, BoxMS: 70})
		j.Close(true)
		synctest.Wait()
		want = &types.HoldLatency{Box: figuresOf(1, 70, 70)}
		if got := b.traced(); len(got) != 3 || got[2].Tenure.Epoch != epoch || !sameLatency(got[2].Latency, want) {
			t.Errorf("a run ending under a hold traced %+v, want key_to_paint null and box %+v", got[2:],
				*want.Box)
		}
	})
}

// A HOLD KEEPS THE NEWEST OF ITS BATCHES AND SAMPLES: past MaxHoldSamples, a
// tenure forgets its oldest batch, whose figures are then dropped, and its
// oldest sample of each measure, so its figures are its newest samples'.
//
// Mutation: keep the oldest.
func TestAHoldKeepsTheNewestOfItsBatchesAndSamples(t *testing.T) {
	t.Parallel()
	l := &holdLatency{gave: map[int64]measures{}}
	const past = 100
	for seq := int64(1); seq <= MaxHoldSamples+past; seq++ {
		l.queue(seq)
		l.take(seq, measureBox, seq)
	}
	l.take(past, measureKeyToPaint, 1)
	l.take(past+1, measureKeyToPaint, 5)
	newest := int64(past + 1)
	want := &types.HoldLatency{KeyToPaint: figuresOf(1, 5, 5),
		Box: figuresOf(MaxHoldSamples, newest+MaxHoldSamples/2-1, newest+(95*MaxHoldSamples+99)/100-1)}
	if got := l.latency(); !sameLatency(got, want) {
		t.Errorf("a tenure of %d batches has figures %+v %+v, want its newest %d's: %+v %+v", MaxHoldSamples+past,
			got.KeyToPaint, got.Box, MaxHoldSamples, *want.KeyToPaint, *want.Box)
	}
}

// A BATCH GIVES EACH MEASURE ONE SAMPLE HOWEVER OFTEN IT IS PLACED: a batch
// queued again on its retry, its outcome never come, keeps what it gave, and
// so does one whose record was let go past MaxOutcomeRecords, placed again, a
// figure of it handed on beside a later batch dropped; a retry answered from
// the record hands its figures on again to no effect. So a second tag or
// figure of a batch is dropped whatever its outcome came to, and the trace
// counts each batch once.
//
// Mutations, each red: forget what a batch placed again gave; forget what one
// queued again gave; take a second sample of a seq.
func TestABatchGivesEachMeasureOneSampleHoweverOftenItIsPlaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j, owner, epoch := armed(t, s, c, launch)
		place := func(seq int64, figures []browser.LatencySample, want InputResult) {
			t.Helper()
			time.Sleep(time.Second / browser.BatchRate)
			if a := j.Batch(gone(t), owner, epoch, clickOf(seq), figures); a.result != want {
				t.Fatalf("batch %d was answered %+v, want %s", seq, a, want)
			}
		}
		place(1, nil, InputPending)
		p := pollOf(t, j)
		if _, err := j.Poll(p.Cursor, browser.MaxPollAnswerBytes); err != nil {
			t.Fatal(err)
		}
		j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{1}, BoxMS: 100})
		place(1, nil, InputPending)
		if got := queued(t, j, p.Cursor); !slices.Equal(got, []int64{1}) {
			t.Fatalf("batch 1's retry, its outcome lost, queued %v, want it again", got)
		}
		j.Outcome(appliedOf(epoch, 1))
		j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{1}, BoxMS: 900})
		place(2, []browser.LatencySample{{Seq: 1, KeyToPaintMS: 50}}, InputPending)
		j.Outcome(appliedOf(epoch, 2))
		place(2, []browser.LatencySample{{Seq: 1, KeyToPaintMS: 950}}, InputApplied)
		for seq := int64(3); seq <= browser.MaxOutcomeRecords+1; seq++ {
			place(seq, nil, InputPending)
			j.Outcome(appliedOf(epoch, seq))
		}
		place(1, nil, InputPending)
		place(browser.MaxOutcomeRecords+2, []browser.LatencySample{{Seq: 1, KeyToPaintMS: 700}}, InputPending)
		j.Frame(&browser.BatchTag{Epoch: epoch, Seqs: []int64{1}, BoxMS: 700})
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		j.Report(reportOf(epoch, 0, 1))
		synctest.Wait()
		want := &types.HoldLatency{KeyToPaint: figuresOf(1, 50, 50), Box: figuresOf(1, 100, 100)}
		if got := b.traced(); len(got) != 1 || !sameLatency(got[0].Latency, want) {
			t.Fatalf("a batch queued again, retried from its record and placed again past its record was traced "+
				"%+v, want one sample a measure: %+v and %+v", got, *want.KeyToPaint, *want.Box)
		}
	})
}
