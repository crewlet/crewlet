package datadog

import (
	"testing"
	"time"
)

// datadogDate is an alert's $DATE as the template quotes it.
const datadogDate = "1718000000000"

// EVERY COPY IS SEQUENCED ON DATADOG'S CLOCK, the alert's `date`, within
// Datadog's retry window: each tagged seat's copy and the fallback's alike,
// so a monitor's trigger and its recovery wake in the order the monitor
// changed state whichever node received each. Read quoted, as the template
// writes it, or bare, as an operator who unquoted it sends it.
//
// Mutation: stamp only the first copy, read another field, or drop the
// sequencing, and it goes red.
func TestEveryDatadogCopyIsSequencedOnDatadogsClock(t *testing.T) {
	t.Parallel()
	want := time.UnixMilli(1_718_000_000_000).UTC()
	for _, tc := range []struct {
		name   string
		fields map[string]any
		seats  int
	}{
		{"every tagged seat", map[string]any{
			"tags": "crewlet:backend-lead,crewlet:payments-lead", "date": datadogDate,
			"last_updated": "1718000999000",
		}, 2},
		{"the fallback", map[string]any{"tags": "env:prod", "date": datadogDate}, 1},
		{"an unquoted date", map[string]any{"tags": "env:prod", "date": float64(1_718_000_000_000)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copies := parse(t, NewParser(ParserOptions{Fallback: "sre-lead"}), alert(tc.fields))
			if len(copies) != tc.seats {
				t.Fatalf("woke %d seats, want %d", len(copies), tc.seats)
			}
			for _, c := range copies {
				if !c.Sequenced.At.Equal(want) || c.Sequenced.Late != DeliveryWindow {
					t.Errorf("copy to %+v: Sequenced = %+v, want At %v within %v",
						c.To, c.Sequenced, want, DeliveryWindow)
				}
			}
		})
	}
}

// A DELIVERY WITHOUT A SOURCE INSTANT KEEPS THE MINT, as from every source:
// an alert with no `date`, or one that names no instant, wakes at its receipt,
// never at an instant read out of nothing.
//
// Mutation: fall back to anything but a zero instant and it goes red.
func TestADeliveryWithoutASourceInstantKeepsTheMint(t *testing.T) {
	t.Parallel()
	receipt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"no date", map[string]any{"tags": "crewlet:backend-lead"}},
		{"an unexpanded variable", map[string]any{"tags": "crewlet:backend-lead", "date": "$DATE"}},
		{"an empty date", map[string]any{"tags": "crewlet:backend-lead", "date": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			copies := parse(t, NewParser(ParserOptions{Fallback: "sre-lead"}), alert(tc.fields))
			if len(copies) != 1 {
				t.Fatalf("woke %d seats, want 1", len(copies))
			}
			got := copies[0].Sequenced.Received(receipt)
			if !copies[0].Sequenced.At.IsZero() || !got.Equal(receipt) {
				t.Errorf("Sequenced = %+v wakes at %v, want the receipt %v",
					copies[0].Sequenced, got, receipt)
			}
		})
	}
}

// AN ALERT'S INSTANT IS HELD TO THE DAY BEFORE IT ARRIVED: honoured within
// [DeliveryWindow] of the receipt, held to its edge beyond, and never after
// the receipt, so a skewed clock or a far `date` cannot move a wake outside
// the window Datadog's retries could explain.
//
// Mutation: widen or narrow the window, or drop the upper bound, and it goes red.
func TestAnAlertsInstantIsHeldToTheDayBeforeItArrived(t *testing.T) {
	t.Parallel()
	receipt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, tc := range []struct {
		name string
		at   time.Time
		want time.Time
	}{
		{"just inside the day", receipt.Add(-day + time.Minute), receipt.Add(-day + time.Minute)},
		{"beyond the day", receipt.Add(-day - time.Minute), receipt.Add(-day)},
		{"after the receipt", receipt.Add(time.Minute), receipt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			date := float64(tc.at.UnixMilli())
			copies := parse(t, NewParser(ParserOptions{Fallback: "sre-lead"}),
				alert(map[string]any{"tags": "env:prod", "date": date}))
			got := copies[0].Sequenced.Received(receipt)
			if !got.Equal(tc.want) {
				t.Errorf("an alert dated %v received at %v wakes at %v, want %v",
					tc.at, receipt, got, tc.want)
			}
		})
	}
}
