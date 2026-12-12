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

// A READING, AN ANSWER, A FAILURE, A HOME AND WORK IN FLIGHT ARE AGED FROM THE
// ROW'S STAMP ON THE NODE STATUS BUCKET'S CLOCK (ADR-0210), and a window's
// time left is run down from it: each span its writer measured at build,
// carried from the bucket's stamp, so a writer an hour off the store dates
// none of them by its own clock, and its instants (Seen, ResetsAt, At,
// LastAnswer, Since) decide nothing.
//
// Mutation: age any of them from its instant against the reader's clock, or
// run the time left down the wrong way, and this is red.
func TestEveryEventOnAModelRowIsAgedFromTheRowsStampOnTheStatusBucketsClock(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	for name, skew := range map[string]time.Duration{
		"a writer an hour ahead": time.Hour, "a writer an hour behind": -time.Hour, "a writer on time": 0,
	} {
		built := stored.Add(skew)
		in := 40 * time.Minute
		m := stampedModel(t, coord.NodeStatusRecord{Node: "node-2", Epoch: 3, At: built,
			Models: []coord.ModelStatus{{Key: "default", SignIn: "token",
				LastAnswer: built.Add(-5 * time.Minute), AnsweredAgo: 5 * time.Minute,
				LastFailure: &coord.ModelFailure{Kind: "auth", At: built.Add(-time.Minute), Ago: time.Minute},
				Limits: []coord.ModelLimit{{Window: "session", State: "reached", Seen: built.Add(-10 * time.Minute),
					SeenAgo: 10 * time.Minute, ResetsAt: built.Add(in), ResetsIn: &in}},
				Homes: []coord.FleetHome{{Fleet: "opus", Subject: "engineer", Job: "execute",
					At: built.Add(-2 * time.Minute), Ago: 2 * time.Minute}},
				Running: []coord.FleetRunning{{Fleet: "opus", Subject: "sre", Job: "review",
					Since: built.Add(-3 * time.Minute), Ago: 3 * time.Minute}}}}}, stored)
		now := coord.StoreNowOn[coord.InNodeStatus](stored.Add(15 * time.Minute))
		answered, aok := m.AnswerAge(now)
		failed, fok := m.FailureAge(now)
		if !aok || answered != 20*time.Minute || !fok || failed != 16*time.Minute {
			t.Errorf("%s: answer %v (%v), failure %v (%v) old, want 20m and 16m", name, answered, aok, failed, fok)
		}
		if got := m.LimitAge(m.Limits[0], now); got != 25*time.Minute {
			t.Errorf("%s: the reading is %v old, want 25m", name, got)
		}
		if got := m.HomeAge(m.Homes[0], now); got != 17*time.Minute {
			t.Errorf("%s: the home is %v old, want 17m", name, got)
		}
		if got := m.RunningAge(m.Running[0], now); got != 18*time.Minute {
			t.Errorf("%s: the work in flight is %v old, want 18m", name, got)
		}
		for after, want := range map[time.Duration]time.Duration{
			0: in, in - time.Second: time.Second, in: 0, in + time.Hour: 0,
		} {
			left, ok := m.LimitLeft(m.Limits[0], coord.StoreNowOn[coord.InNodeStatus](stored.Add(after)))
			if !ok || left != want {
				t.Errorf("%s: %v after the stamp the window has %v (%v) left, want %v", name, after, left, ok, want)
			}
		}
	}
}

// A ROW THIS NODE BUILT KEEPS ITS SPANS AS BUILT: unstamped, it has stood for
// nothing, so its ages and time left are the writer's own, and a row with no
// answer, no failure or a window naming no reset has none of those to judge.
//
// Mutation: age an unstamped row by the reader's clock, or report an age for
// an answer or a failure the row does not have, and this is red.
func TestARowThisNodeBuiltKeepsItsSpansAsBuilt(t *testing.T) {
	t.Parallel()
	in := time.Hour
	own := coord.ModelStatus{Key: "default", LastAnswer: time.Now(), AnsweredAgo: time.Minute,
		LastFailure: &coord.ModelFailure{Kind: "auth", Ago: 2 * time.Minute},
		Limits:      []coord.ModelLimit{{Window: "session", State: "ok", SeenAgo: 3 * time.Minute, ResetsIn: &in}},
		Homes:       []coord.FleetHome{{Fleet: "opus", Subject: "engineer", Ago: 4 * time.Minute}},
		Running:     []coord.FleetRunning{{Fleet: "opus", Subject: "sre", Ago: 5 * time.Minute}}}
	for name, now := range map[string]coord.StoreNow[coord.InNodeStatus]{
		"an unread clock": {}, "a read clock": coord.StoreNowOn[coord.InNodeStatus](time.Now().Add(time.Hour)),
	} {
		answered, _ := own.AnswerAge(now)
		failed, _ := own.FailureAge(now)
		left, known := own.LimitLeft(own.Limits[0], now)
		if answered != time.Minute || failed != 2*time.Minute || own.LimitAge(own.Limits[0], now) != 3*time.Minute ||
			own.HomeAge(own.Homes[0], now) != 4*time.Minute || own.RunningAge(own.Running[0], now) != 5*time.Minute ||
			!known || left != in {
			t.Errorf("%s: this node's own row aged to %v, %v, %v, %v with %v (%v) left, want its spans as built",
				name, answered, failed, own.LimitAge(own.Limits[0], now), own.HomeAge(own.Homes[0], now), left, known)
		}
	}
	none := coord.ModelStatus{Key: "default", Limits: []coord.ModelLimit{{Window: "weekly", State: "ok"}}}
	now := coord.StoreNowOn[coord.InNodeStatus](time.Now())
	_, aok := none.AnswerAge(now)
	_, fok := none.FailureAge(now)
	_, lok := none.LimitLeft(none.Limits[0], now)
	if aok || fok || lok {
		t.Errorf("a row with no answer, failure or reset reads an answer %v, a failure %v, a reset %v; want none",
			aok, fok, lok)
	}
}

// AN AGE IS NEVER READ BACK LONGER, NOR A TIME LEFT SHORTER, than its writer's,
// at the millisecond's edge: each age travels rounded down and a time left
// rounded up, so a reading goes stale and a window turns over late by under a
// millisecond, never early. A time left is written whenever the reset is, none
// at all as zero, so a window that turned over before the write reads over.
//
// Mutation: round seen_ago, answered_ago, failed_ago or home_ago up, round
// resets_in down, or leave it out where it ran out, and this is red.
func TestAnAgeIsNeverReadBackLongerNorATimeLeftShorter(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		wrote, ago, in time.Duration
	}{
		{time.Millisecond, time.Millisecond, time.Millisecond},
		{time.Millisecond + time.Nanosecond, time.Millisecond, 2 * time.Millisecond},
		{2*time.Millisecond - time.Nanosecond, time.Millisecond, 2 * time.Millisecond},
	} {
		wrote, over := c.wrote, -time.Minute
		m := stampedModel(t, coord.NodeStatusRecord{Node: "node-2", Epoch: 3, At: stored,
			Models: []coord.ModelStatus{{Key: "default", SignIn: "token", LastAnswer: stored, AnsweredAgo: wrote,
				LastFailure: &coord.ModelFailure{Kind: "auth", At: stored, Ago: wrote},
				Limits: []coord.ModelLimit{
					{Window: "session", State: "ok", Seen: stored, SeenAgo: wrote, ResetsAt: stored, ResetsIn: &wrote},
					{Window: "weekly", State: "reached", Seen: stored, ResetsAt: stored, ResetsIn: &over}},
				Homes:   []coord.FleetHome{{Fleet: "opus", Subject: "engineer", At: stored, Ago: wrote}},
				Running: []coord.FleetRunning{{Fleet: "opus", Subject: "sre", Since: stored, Ago: wrote}}}}}, stored)
		if m.AnsweredAgo != c.ago || m.LastFailure.Ago != c.ago || m.Limits[0].SeenAgo != c.ago ||
			m.Homes[0].Ago != c.ago || m.Running[0].Ago != c.ago {
			t.Errorf("ages of %v read back as %v, %v, %v, %v, %v; want %v each", wrote, m.AnsweredAgo,
				m.LastFailure.Ago, m.Limits[0].SeenAgo, m.Homes[0].Ago, m.Running[0].Ago, c.ago)
		}
		if m.Limits[0].ResetsIn == nil || *m.Limits[0].ResetsIn != c.in {
			t.Errorf("a window with %v left read back with %v, want %v", wrote, m.Limits[0].ResetsIn, c.in)
		}
		if in := m.Limits[1].ResetsIn; in == nil || *in != 0 {
			t.Errorf("a window a minute past its reset read back with %v left, want none", in)
		}
	}
}

// A WINDOW WHOSE WRITER SAID NO TIME LEFT NEVER TURNS OVER ON ITS ROW: a reset
// instant with no span beside it is the writer's clock alone, so the reader
// cannot tell when it passed, and its reading ends only by going stale.
//
// Mutation: read an absent resets_in as zero, or as the reset less the
// reader's now, and this is red.
func TestAWindowWithNoTimeLeftWrittenNeverTurnsOverOnItsRow(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	raw := []byte(`{"epoch":3,"sign_in":"token","resolves":true,"limits":[{"window":"session","state":"reached",` +
		`"seen":"2026-12-12T08:59:00Z","resets_at":"2026-12-12T08:00:00Z"}]}`)
	records := coord.AssembleNodeStatusRecords([]coord.NodeStatusRow{
		{Key: coord.NodeStatusRowKey{Class: coord.NodeStatusOwn, Node: "node-2"}, Value: []byte(`{"epoch":3}`)},
		{Key: coord.NodeStatusRowKey{Class: coord.NodeStatusModel, Node: "node-2", Name: "default"}, Value: raw,
			Stored: coord.StoredOn[coord.InNodeStatus](stored)},
	})
	if len(records) != 1 || len(records[0].Models) != 1 || len(records[0].Models[0].Limits) != 1 {
		t.Fatalf("assembled %+v, want the row's window", records)
	}
	m := records[0].Models[0]
	if left, known := m.LimitLeft(m.Limits[0], coord.StoreNowOn[coord.InNodeStatus](stored.Add(time.Hour))); known {
		t.Errorf("a window with no time left written has %v left, want its turnover unknown", left)
	}
	if age := m.LimitAge(m.Limits[0], coord.StoreNowOn[coord.InNodeStatus](stored.Add(time.Hour))); age != time.Hour {
		t.Errorf("a reading with no age written is %v old an hour after its row's stamp, want 1h", age)
	}
}

// A REFUSAL STANDS OVER AN ANSWER NO YOUNGER THAN IT, AND A TIE READS REFUSED:
// each age is short by at most its row's write and a millisecond of rounding,
// so two events closer than that cannot be ordered, and a sign-in that may be
// refused is shown so. With no answer at all, a refusal stands.
//
// Mutation: read a tie as answered, or a missing answer as one, and this is red.
func TestARefusalStandsOverAnAnswerNoYoungerThanItATieReadingRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		failed, answered time.Duration
		answers, want    bool
	}{
		{time.Minute, 2 * time.Minute, true, true},
		{time.Minute, time.Minute, true, true},
		{2 * time.Minute, time.Minute, true, false},
		{time.Hour, 0, false, true},
	} {
		if got := coord.SignInRefused(c.failed, c.answered, c.answers); got != c.want {
			t.Errorf("a refusal %v old beside an answer %v old (%v) reads refused %v, want %v", c.failed, c.answered,
				c.answers, got, c.want)
		}
	}
}
