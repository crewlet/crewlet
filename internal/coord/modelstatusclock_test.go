package coord_test

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// stampedModel is r's one model row as a reader lists it: through the store's
// bytes, every row stamped at stored on the node status bucket's clock.
func stampedModel(t *testing.T, r coord.NodeStatusRecord, stored time.Time) coord.ModelStatus {
	t.Helper()
	rows, err := r.Rows()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for i := range rows {
		rows[i].Stored = coord.StoredOn[coord.InNodeStatus](stored)
	}
	got := coord.AssembleNodeStatusRecords(rows)
	if len(got) != 1 || len(got[0].Models) != 1 {
		t.Fatalf("the rows assembled as %+v, want one record of one model", got)
	}
	return got[0].Models[0]
}

// A SIT-OUT AND A WAIT ARE JUDGED FROM THE ROW'S STAMP ON THE NODE STATUS
// BUCKET'S CLOCK (ADR-0210): what the writer had left of its window, and how
// long its first seat had waited, are carried from the bucket's stamp on the
// row, so a writer an hour off the store ends its window on time, and its own
// Until, an instant on its clock, decides nothing.
//
// Mutation: judge by Until against the reader's clock, drop the stamp from the
// assembled row, or carry Left from the stamp the wrong way, and this is red.
func TestASitOutAndAWaitAreJudgedFromTheRowsStampOnTheStatusBucketsClock(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	for name, skew := range map[string]time.Duration{
		"a writer an hour ahead": time.Hour, "a writer an hour behind": -time.Hour, "a writer on time": 0,
	} {
		built := stored.Add(skew)
		m := stampedModel(t, coord.NodeStatusRecord{Node: "node-2", Epoch: 3, At: built,
			Models: []coord.ModelStatus{{Key: "default", SignIn: "token",
				SittingOut: &coord.ModelSitOut{Until: built.Add(90 * time.Minute), Since: built,
					Left: 90 * time.Minute, Window: "session"},
				Parked:      []coord.ParkedSeat{{Seat: uuid.MustParse("6f1c2a3b-4d5e-5f60-8172-839405a6b7c8"), Since: built}},
				ParkedCount: 1, ParkedSince: built.Add(-20 * time.Minute), ParkedFor: 20 * time.Minute}}}, stored)
		for at, want := range map[time.Duration]time.Duration{
			0:                            90 * time.Minute,
			90*time.Minute - time.Second: time.Second,
			90 * time.Minute:             0,
			90*time.Minute + time.Second: 0,
		} {
			now := coord.StoreNowOn[coord.InNodeStatus](stored.Add(at))
			if got := m.SitOutLeft(now); got != want {
				t.Errorf("%s: %v after the stamp, %v of the window left, want %v", name, at, got, want)
			}
		}
		waited, ok := m.Waited(coord.StoreNowOn[coord.InNodeStatus](stored.Add(10 * time.Minute)))
		if !ok || waited != 30*time.Minute {
			t.Errorf("%s: ten minutes after the stamp the first seat has waited %v (%v), want 30m", name, waited, ok)
		}
	}
}

// A SIT-OUT WITH NO TIME LEFT IS NOT IN FORCE, whatever else its row says: a
// row whose window carries no time left (none written, or none by its
// writer's clock) is judged ended, by a reader with the bucket's clock and by
// this node over its own unstamped rows alike. And a seat parked nowhere has
// waited for nothing.
//
// Mutation: read an absent "left" as the window's Until less the reader's
// now, or let a negative Left stand, and this is red.
func TestASitOutWithNoTimeLeftIsNotInForce(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	raw := []byte(`{"epoch":3,"sign_in":"token","resolves":true,"sitting_out":{"until":"2027-01-01T00:00:00Z",` +
		`"since":"2026-12-12T08:00:00Z","window":"session","said":"limit"}}`)
	rows := []coord.NodeStatusRow{
		{Key: coord.NodeStatusRowKey{Class: coord.NodeStatusOwn, Node: "node-2"}, Value: []byte(`{"epoch":3}`)},
		{Key: coord.NodeStatusRowKey{Class: coord.NodeStatusModel, Node: "node-2", Name: "default"}, Value: raw,
			Stored: coord.StoredOn[coord.InNodeStatus](stored)},
	}
	records := coord.AssembleNodeStatusRecords(rows)
	if len(records) != 1 || len(records[0].Models) != 1 || records[0].Models[0].SittingOut == nil {
		t.Fatalf("assembled %+v, want the row's window", records)
	}
	unsaid := records[0].Models[0]
	if left := unsaid.SitOutLeft(coord.StoreNowOn[coord.InNodeStatus](stored)); left != 0 {
		t.Errorf("a window whose row says no time left has %v left, want none", left)
	}
	for name, left := range map[string]time.Duration{"none": 0, "a minute past": -time.Minute} {
		own := coord.ModelStatus{Key: "default", SittingOut: &coord.ModelSitOut{Left: left}}
		if got := own.SitOutLeft(coord.StoreNow[coord.InNodeStatus]{}); got != 0 {
			t.Errorf("this node's own row with %s left has %v left, want none", name, got)
		}
	}
	if _, ok := (coord.ModelStatus{Key: "default"}).Waited(coord.StoreNowOn[coord.InNodeStatus](stored)); ok {
		t.Error("a row with no seat parked has a wait")
	}
}

// A TIME LEFT IS NEVER READ BACK SHORTER, NOR A WAIT LONGER, than its writer's,
// which travel in whole milliseconds: a window's end late by under one, a
// wait short by under one, never the other way. A span a peer wrote past what
// a Duration holds is read at the most it holds, never wrapped negative.
//
// Mutation: round Left down or ParkedFor up on the wire, or multiply a peer's
// milliseconds unchecked, and this is red.
func TestATimeLeftIsNeverReadBackShorterNorAWaitLonger(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	odd := time.Millisecond + time.Nanosecond
	m := stampedModel(t, coord.NodeStatusRecord{Node: "node-2", Epoch: 3, At: stored,
		Models: []coord.ModelStatus{{Key: "default", SignIn: "token",
			SittingOut:  &coord.ModelSitOut{Until: stored, Since: stored, Left: odd, Window: "session"},
			Parked:      []coord.ParkedSeat{{Seat: uuid.MustParse("6f1c2a3b-4d5e-5f60-8172-839405a6b7c8"), Since: stored}},
			ParkedCount: 1, ParkedSince: stored, ParkedFor: odd}}}, stored)
	if m.SittingOut.Left != 2*time.Millisecond {
		t.Errorf("a window with %v left read back with %v, want 2ms, never less than written", odd, m.SittingOut.Left)
	}
	if m.ParkedFor != time.Millisecond {
		t.Errorf("a wait of %v read back as %v, want 1ms, never more than written", odd, m.ParkedFor)
	}
	raw := []byte(`{"epoch":3,"sign_in":"token","resolves":true,"parked":[{"seat":"6f1c2a3b-4d5e-5f60-8172-839405a6b7c8",` +
		`"since":"2026-12-12T08:00:00Z"}],"parked_count":1,"parked_since":"2026-12-12T08:00:00Z",` +
		`"parked_for":9223372036854775807,"sitting_out":{"until":"2027-01-01T00:00:00Z","since":"2026-12-12T08:00:00Z",` +
		`"left":9223372036854775807,"window":"session","said":"limit"}}`)
	records := coord.AssembleNodeStatusRecords([]coord.NodeStatusRow{
		{Key: coord.NodeStatusRowKey{Class: coord.NodeStatusOwn, Node: "node-2"}, Value: []byte(`{"epoch":3}`)},
		{Key: coord.NodeStatusRowKey{Class: coord.NodeStatusModel, Node: "node-2", Name: "default"}, Value: raw},
	})
	if len(records) != 1 || len(records[0].Models) != 1 || records[0].Models[0].SittingOut == nil {
		t.Fatalf("assembled %+v, want the peer's row", records)
	}
	peer := records[0].Models[0]
	most := time.Duration(math.MaxInt64 / int64(time.Millisecond) * int64(time.Millisecond))
	if peer.SittingOut.Left != most || peer.ParkedFor != most {
		t.Errorf("a peer's widest spans read back as %v and %v, want %v each", peer.SittingOut.Left, peer.ParkedFor, most)
	}
}
