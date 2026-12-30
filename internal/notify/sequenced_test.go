package notify_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
)

// AN APP'S INSTANT IS READ AT RECEIPT, HELD TO WHAT COULD HAVE HAPPENED: inside
// the app's retry window it is the app's own, so a retry received later wakes
// under the instant its first copy would have; ahead of the receipt it is the
// receipt; older than the window allows, the window's start. With no app
// instant, or no receipt, it is the receipt.
//
// Mutation: drop either bound, and the future or the ancient instant passes
// through; read the receipt first, and a retry changes its instant.
func TestAnAppsInstantIsHeldToItsReceipt(t *testing.T) {
	t.Parallel()
	receipt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	const late = time.Hour
	for _, tc := range []struct {
		name    string
		at      time.Time
		receipt time.Time
		want    time.Time
	}{
		{"inside the window", receipt.Add(-time.Minute), receipt, receipt.Add(-time.Minute)},
		{"a retry received later", receipt.Add(-time.Minute), receipt.Add(5 * time.Minute),
			receipt.Add(-time.Minute)},
		{"ahead of its receipt", receipt.Add(time.Minute), receipt, receipt},
		{"older than the window", receipt.Add(-2 * late), receipt, receipt.Add(-late)},
		{"no app instant", time.Time{}, receipt, receipt},
		{"no receipt", receipt.Add(-time.Minute), time.Time{}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := notify.Sequenced{At: tc.at, Late: late}.Received(tc.receipt)
			if !got.Equal(tc.want) {
				t.Errorf("Received(%v) of %v = %v, want %v", tc.receipt, tc.at, got, tc.want)
			}
		})
	}
}

// WHAT SOMEBODY HAS JUST SAID WAS WRITTEN IN THE TWO MINUTES UP TO THE APP'S INSTANT, however long ago that is, and not
// after it arrived. ANY OTHER EVENT MAY HAVE COME AFTER THAT INSTANT, since an app may date it by a change before it: from
// two minutes before up to its arrival. AN ARRIVAL IS NO INSTANT: where the app gives none it is any time from as far back
// as the app may deliver late. No further than the week that the runs of then are kept, which no app may be late for.
//
// Mutations, each red: end another event at its instant, or a comment at its arrival; hold the instant to the app's
// window, or don't hold it to the arrival; take the two minutes before an arrival; or ask further back than what is kept.
func TestWhatAnAppTellsOfMayHaveBeenWrittenBefore(t *testing.T) {
	t.Parallel()
	receipt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	const late, within, kept = 76 * time.Hour, 2 * time.Minute, 7 * 24 * time.Hour
	for name, tc := range map[string]struct {
		at, from, to time.Time
		late         time.Duration
		done         bool
	}{
		"a comment":                                {at: receipt.Add(-time.Hour), done: true, late: late, from: receipt.Add(-time.Hour - within), to: receipt.Add(-time.Hour)},
		"one from before the window":               {at: receipt.Add(-2 * late), done: true, late: late, from: receipt.Add(-2*late - within), to: receipt.Add(-2 * late)},
		"one ahead of its arrival":                 {at: receipt.Add(time.Minute), done: true, late: late, from: receipt.Add(-within), to: receipt},
		"another event":                            {at: receipt.Add(-time.Hour), late: late, from: receipt.Add(-time.Hour - within), to: receipt},
		"another, from before the window":          {at: receipt.Add(-2 * late), late: late, from: receipt.Add(-2*late - within), to: receipt},
		"another, of a thing changed a month ago":  {at: receipt.Add(-30 * 24 * time.Hour), late: late, from: receipt.Add(-kept), to: receipt},
		"another, ahead of its arrival":            {at: receipt.Add(time.Minute), late: late, from: receipt.Add(-within), to: receipt},
		"no instant":                               {late: late, from: receipt.Add(-late - within), to: receipt},
		"a comment with no instant":                {done: true, late: late, from: receipt.Add(-late - within), to: receipt},
		"no instant, of an app late by a week":     {late: kept, from: receipt.Add(-kept), to: receipt},
		"no instant, of an app that is never late": {from: receipt.Add(-within), to: receipt},
	} {
		if from, to := (notify.Sequenced{At: tc.at, Late: tc.late}).Written(receipt, tc.done); !from.Equal(tc.from) || !to.Equal(tc.to) {
			t.Errorf("%s: it may have been written from %v to %v, want %v to %v", name, from, to, tc.from, tc.to)
		}
	}
	if coord.LedgerRetention != kept || module.MaxHorizon > kept {
		t.Errorf("the runs with an outsider's words are kept for %v and an app may be late by %v, want the week that this goes by",
			coord.LedgerRetention, module.MaxHorizon)
	}
}

// A WAKE WITH NO INSTANT OF ITS OWN TAKES ITS DELIVERY'S: an app's instant
// held to the receipt where its parser read one, else the delivery's own (a
// changefeed's broker instant), its held copy alike. A producer's own
// instant still stands over both.
//
// Mutation: read the receipt where a parser read an app's instant, skip the
// fill for a derived id, or fill after the held branch, and a case goes red.
func TestAWakeWithNoInstantTakesItsDeliverys(t *testing.T) {
	receipt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	vendor, own := receipt.Add(-2*time.Second), receipt.Add(-time.Hour)
	for _, tc := range []struct {
		name    string
		derived bool
		at      time.Time
		seq     notify.Sequenced
		held    bool
		want    time.Time
	}{
		{name: "an app's instant", seq: notify.Sequenced{At: vendor, Late: time.Minute}, want: vendor},
		{name: "an app's instant past its window", seq: notify.Sequenced{At: own, Late: time.Minute},
			want: receipt.Add(-time.Minute)},
		{name: "no app instant", want: receipt},
		{name: "a derived id", derived: true, want: receipt},
		{name: "a held copy", derived: true, held: true, seq: notify.Sequenced{At: vendor, Late: time.Minute},
			want: vendor},
		{name: "a producer's own", derived: true, at: own, seq: notify.Sequenced{At: vendor, Late: time.Minute},
			want: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newService(t, nil)
			routed := to(notify.Recipient{Handle: "engineering-lead"}, "please look")
			routed.WakeAt, routed.Sequenced, routed.Held = tc.at, tc.seq, tc.held
			if tc.derived {
				routed.WakeID = uuid.New()
			}
			h.parser.out = []notify.Routed{routed}
			ev := delivery("tracker")
			ev.Timestamp = receipt
			if got := h.svc.Handle(t.Context(), ev); got.Outcome != queue.OutcomeAck {
				t.Fatalf("Handle = %+v, want an ack", got)
			}
			topic := inbox("engineering-lead")
			if tc.held {
				topic = heldTopic
			}
			woken := h.settled(t, topic)
			if len(woken) != 1 || !woken[0].Timestamp.Equal(tc.want) {
				t.Fatalf("got %d events, the first stamped %v; want one at %v", len(woken),
					stamp(woken), tc.want)
			}
		})
	}
}

// stamp is the first event's instant, zero for none.
func stamp(evs []*events.Event) time.Time {
	if len(evs) == 0 {
		return time.Time{}
	}
	return evs[0].Timestamp
}
