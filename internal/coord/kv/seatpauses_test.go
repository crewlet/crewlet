package kv

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// AN UNREACHABLE STORE IS NOT UNPAUSED.
//
// A seat a person stopped for doing damage must not start again because a
// read failed, so every read answers an outage as an error, never "no pause",
// the listing every node's cache is rebuilt from included.
func TestAnUnreachableStoreIsNotUnpaused(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	store := openFleet(t, nc)
	swe := uuid.MustParse("7a1e4c90-2b3d-5f68-9a0c-4e5d6f7a8b9c")
	// BY A SEAT'S HANDLE, kind human, as a signed-in person is recorded:
	// every person holds a human seat (ADR-0032), and a login written as
	// kind human is no principal [iam.ActorFor] makes.
	if _, created, err := store.CreateSeatPause(t.Context(), coord.SeatPause{
		Seat: swe, By: "jane-doe", ByKind: iam.ActorHuman, At: time.Now(),
	}); err != nil || !created {
		t.Fatalf("CreateSeatPause = (%v, %v)", created, err)
	}

	dead, cancel := context.WithCancel(t.Context())
	cancel()
	p, found, err := store.SeatPause(dead, swe)
	if err == nil {
		t.Fatalf("SeatPause on a dead context = (%+v, %v) with no error: an outage "+
			"answered as a fact about the seat", p, found)
	}
	if !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("err = %v, want it to wrap ErrUnavailable so a caller can tell an "+
			"outage from a refusal", err)
	}
	if all, err := store.ListSeatPauses(dead); err == nil {
		t.Fatalf("ListSeatPauses on a dead context = %+v with no error: every node "+
			"rebuilding its cache from this would read the seat as free", all)
	}

	// And the same after the connection itself is gone.
	nc.Close()
	if _, found, err := store.SeatPause(t.Context(), swe); err == nil {
		t.Fatalf("SeatPause over a closed connection answered found=%v with no error", found)
	}
	if gone, err := store.DeleteSeatPause(t.Context(), swe, 1); err == nil || gone {
		t.Fatalf("DeleteSeatPause over a closed connection = (%v, %v), want an error "+
			"that is not a lost race", gone, err)
	}
}

// A PAUSE WATCH WHOSE PASSES NEVER COME TO THEIR END STILL GIVES ITS FIRST ANSWER, WHOLE:
// the pauses are read from the leader, one read each, and none of what the passes handed
// over is in it. A watch that waited for a pass would leave the node's copy unread.
func TestAPauseWatchWhosePassesAreLostStillAnswersWhole(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleet(t, nc)
	for _, name := range []string{"ops", "qa", "swe"} {
		pauseSeat(t, f, name)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	wire := countWireReads(t, nc, f.positions)
	f.positions = failing(f.positions, jsapi.PassesMost, jsapi.ErrPassLost)
	updates, err := f.WatchSeatPauses(ctx)
	if err != nil {
		t.Fatalf("WatchSeatPauses: %v", err)
	}
	answer := firstPauseAnswer(ctx, t, updates)
	if want := inSeatOrder("ops", "qa", "swe"); !slices.Equal(namesOf(answer), want) {
		t.Fatalf("the first answer paused %v, want %v: a pause missing from it is "+
			"a hold the node lifts and a seat it lets take work", namesOf(answer), want)
	}
	if n := wire.leaderReads(t); n != 3 {
		t.Errorf("the watch sent the leader %d reads, want one for each pause", n)
	}
}

// A PAUSE WATCH'S FIRST ANSWER IS CERTIFIED, AND AN OLDER REVISION AFTER IT IS
// NOT A CHANGE. A pass can end while a live pause written again is still ahead of
// it, and the first answer REPLACES a node's copy, so a missing pause is a hold
// lifted. The pass here ends before either of two pauses: the answer must hold both
// as the leader does, the amended one amended.
//
// The watcher then delivers the pause as it stood BEFORE the amendment, as a copy
// that is behind would: not a change, since sent as one it would undo
// the amendment on every node. A pause taken after the answer is the next
// update.
func TestAPauseWatchsFirstAnswerIsCertifiedAndNotUndoneByAnOlderRevision(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleet(t, nc)
	ctx, cancel := context.WithTimeout(t.Context(), 4*jsapi.PassIdle)
	defer cancel()

	pauseSeat(t, f, "ops")
	swe := pauseSeat(t, f, "swe")
	var stale jetstream.KeyValueEntry
	for _, kve := range recordPass(ctx, t, f.positions) {
		if kve.Key() == coord.SeatPauseKey(pausedSeat("swe")) {
			stale = kve
		}
	}
	if stale == nil || stale.Revision() != swe.Version {
		t.Fatalf("setup: the recorded pass holds swe as %v, want its pause at %d", stale, swe.Version)
	}
	swe.StopRunning = true
	amended, ok, err := f.UpdateSeatPause(ctx, swe)
	if err != nil || !ok {
		t.Fatalf("UpdateSeatPause = (%v, %v)", ok, err)
	}

	script := make(chan jetstream.KeyValueEntry, 2)
	f.positions = scriptedKV{KeyValue: f.positions, script: script}
	updates, err := f.WatchSeatPauses(ctx)
	if err != nil {
		t.Fatalf("WatchSeatPauses: %v", err)
	}
	answer := firstPauseAnswer(ctx, t, updates)
	if want := inSeatOrder("ops", "swe"); !slices.Equal(namesOf(answer), want) {
		t.Fatalf("the first answer paused %v, want %v: no pass delivered "+
			"either pause, and an answer that trusted one holds neither",
			namesOf(answer), want)
	}
	for _, u := range answer {
		if u.Seat != pausedSeat("swe") {
			continue
		}
		if got := u.Pause; !got.StopRunning || got.Version != amended.Version {
			t.Errorf("swe answered as %+v, want the amended pause at %d", *got, amended.Version)
		}
	}

	qa := pauseSeat(t, f, "qa")
	fresh, err := getLatest(ctx, f.js, f.positions, coord.SeatPauseKey(pausedSeat("qa")))
	if err != nil {
		t.Fatalf("read qa's pause: %v", err)
	}
	script <- stale
	script <- fresh
	u := nextPauseUpdate(ctx, t, updates)
	if u.Seat != pausedSeat("qa") || u.Pause == nil || u.Pause.Version != qa.Version {
		t.Fatalf("the update after an older revision of swe and qa's new pause = %+v, "+
			"want qa's pause: swe's older revision is not a change, and sent as one "+
			"it undoes swe's amendment", u)
	}
}

// scriptedKV is a bucket whose passes are none of the leader's ([jsapi.ErrOtherCopy]), so its
// listings read every key by itself, and whose watch delivers what the test sends it, in the
// order sent, and never ends. The index read, the reads by key and every write are the
// broker's own.
type scriptedKV struct {
	jetstream.KeyValue
	script chan jetstream.KeyValueEntry
}

func (k scriptedKV) passUnder(context.Context, []string, bool, jsapi.Index) (map[string]jetstream.KeyValueEntry, error) {
	return nil, jsapi.ErrOtherCopy
}

func (k scriptedKV) watchPast(context.Context, string, uint64) (jetstream.KeyWatcher, error) {
	return stubWatcher{ch: k.script}, nil
}

// pausedSeat is the id of the seat a case calls name: a pause is filed by the
// seat's id, so a case that wants "the swe's pause" needs a uuid it can derive
// twice and read back the same.
func pausedSeat(name string) uuid.UUID {
	return uuid.NewSHA1(uuid.MustParse("0b6f3d2a-8e41-4c7a-9f5d-1a2b3c4d5e6f"), []byte(name))
}

// seatNames maps every id [pausedSeat] can mint in these cases back to its
// name, for a failure message a person can read.
var seatNames = func() map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	for _, name := range []string{"ops", "qa", "swe"} {
		out[pausedSeat(name)] = name
	}
	return out
}()

// inSeatOrder is names in the order the register lists their pauses: by
// seat id, since that is what each is keyed on.
func inSeatOrder(names ...string) []string {
	out := slices.Clone(names)
	slices.SortFunc(out, func(a, b string) int {
		return strings.Compare(pausedSeat(a).String(), pausedSeat(b).String())
	})
	return out
}

// pauseSeat pauses a free seat, failing the case if it was not free.
func pauseSeat(t *testing.T, f *FleetStore, name string) coord.SeatPause {
	t.Helper()
	p, created, err := f.CreateSeatPause(t.Context(), coord.SeatPause{
		Seat: pausedSeat(name), By: "jane-token", ByKind: iam.ActorOperator, At: time.Now(),
	})
	if err != nil || !created {
		t.Fatalf("CreateSeatPause(%s) = (%v, %v)", name, created, err)
	}
	return p
}

// firstPauseAnswer reads a pause watch through its Current marker and answers
// what came before it.
func firstPauseAnswer(ctx context.Context, t *testing.T, updates <-chan coord.SeatPauseUpdate) []coord.SeatPauseUpdate {
	t.Helper()
	var answer []coord.SeatPauseUpdate
	for {
		u := nextPauseUpdate(ctx, t, updates)
		if u.Current {
			return answer
		}
		answer = append(answer, u)
	}
}

// nextPauseUpdate reads one update, failing the case when the watch closes or
// ctx ends first.
func nextPauseUpdate(ctx context.Context, t *testing.T, updates <-chan coord.SeatPauseUpdate) coord.SeatPauseUpdate {
	t.Helper()
	select {
	case u, ok := <-updates:
		if !ok {
			t.Fatal("the pause watch closed while the store was healthy")
		}
		return u
	case <-ctx.Done():
		t.Fatalf("the pause watch delivered nothing before its caller gave up: %v", ctx.Err())
	}
	return coord.SeatPauseUpdate{}
}

// namesOf names the paused seats in an answer, in the order it gave them. An
// update that paused nothing is named as one, so it fails any comparison: a
// first answer holds the pauses that exist and nothing else.
func namesOf(answer []coord.SeatPauseUpdate) []string {
	names := make([]string, 0, len(answer))
	for _, u := range answer {
		name, known := seatNames[u.Seat]
		if !known {
			name = u.Seat.String()
		}
		if u.Pause == nil {
			name += " (no pause)"
		}
		names = append(names, name)
	}
	return names
}
