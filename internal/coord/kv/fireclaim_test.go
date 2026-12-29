package kv

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
)

// A FIRE HELD BY A RECORD THIS BUILD CANNOT READ IS HELD, and not by the claim
// that asks: every claim this build writes names its id. An error instead would
// have the scheduler ask for that fire on every tick until it is too old.
//
// Mutation: answer the decode error, or take an id that is missing for one's own.
func TestAFireHeldByARecordNothingCanReadIsSomebodyElses(t *testing.T) {
	t.Parallel()
	_, nc := listeningServer(t)
	store := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	for minute, value := range map[string]string{
		"garbled":      `{not json`,
		"empty":        ``,
		"no-claim":     `{"at":"2026-03-14T09:00:00Z"}`,
		"id-retyped":   `{"claim":7}`,
		"open-retyped": `{"claim":"5e0c2a2e-55b1-4c0a-9a70-0d6d0c1c3b11","open":7}`,
	} {
		if _, err := store.fires.Put(t.Context(), fireKey(minute, "cto"), []byte(value)); err != nil {
			t.Fatalf("plant %s: %v", minute, err)
		}
		if won, err := store.ClaimFire(t.Context(), minute, coord.FireClaim{Runner: "cto", ID: uuid.New(), At: time.Now()}); won || err != nil {
			t.Errorf("%s: ClaimFire = %v, %v; want false, nil", minute, won, err)
		}
		// It holds its minute, open for nobody, and nothing finishes it.
		held, err := store.FireMinuteClaims(t.Context(), minute)
		if err != nil || len(held) != 1 || held[0].Runner != "cto" || held[0].Open != nil {
			t.Errorf("%s: FireMinuteClaims = %+v, %v; want the runner alone", minute, held, err)
		}
		if err := store.FinishFire(t.Context(), minute, "cto", uuid.New()); err != nil {
			t.Errorf("%s: FinishFire = %v, want nothing to finish", minute, err)
		}
	}
}

// racedFires is a fires bucket another node writes to just before the next update.
type racedFires struct {
	jetstream.KeyValue
	first func()
}

func (r *racedFires) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if first := r.first; first != nil {
		r.first = nil
		first()
	}
	return r.KeyValue.Update(ctx, key, value, last)
}

// A CLAIM WRITTEN BETWEEN THE READ AND THE WRITE IS READ AGAIN, by its maker and by
// whoever finishes it: the maker must not send what a peer dealt with, and a claim
// its maker still holds open must not pass for finished.
//
// Mutation: write whatever the revision, or take the lost race for an answer.
func TestAFireClaimLostToARaceIsAskedAgain(t *testing.T) {
	t.Parallel()
	_, nc := listeningServer(t)
	store := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	bucket := store.fires
	raced := &racedFires{KeyValue: bucket}
	claimed := func(minute string, id uuid.UUID, outcome string) (bool, error) {
		return store.ClaimFire(t.Context(), minute, coord.FireClaim{Runner: "cto", ID: id, At: time.Now(),
			Open: &coord.OpenFire{Outcome: outcome}})
	}
	for minute, c := range map[string]struct {
		peer, asks func(id uuid.UUID) error
	}{
		"finished-meanwhile": {
			peer: func(id uuid.UUID) error { return store.FinishFire(t.Context(), "finished-meanwhile", "cto", id) },
			asks: func(id uuid.UUID) error { _, err := claimed("finished-meanwhile", id, "fired"); return err },
		},
		"claimed-meanwhile": {
			peer: func(id uuid.UUID) error { _, err := claimed("claimed-meanwhile", id, "fired"); return err },
			asks: func(id uuid.UUID) error { return store.FinishFire(t.Context(), "claimed-meanwhile", "cto", id) },
		},
	} {
		id := uuid.New()
		store.fires = bucket
		if won, err := claimed(minute, id, "skipped_paused"); err != nil || !won {
			t.Fatalf("%s: the first claim = %v, %v", minute, won, err)
		}
		raced.first = func() {
			if err := c.peer(id); err != nil {
				t.Errorf("%s: the peer's write: %v", minute, err)
			}
		}
		store.fires = raced
		if err := c.asks(id); !errors.Is(err, coord.ErrUnavailable) {
			t.Errorf("%s: a lost race answers %v, want ErrUnavailable", minute, err)
		}
		if err := c.asks(id); err != nil {
			t.Errorf("%s: asked again: %v", minute, err)
		}
		store.fires = bucket
		held, err := store.FireMinuteClaims(t.Context(), minute)
		if err != nil || len(held) != 1 || held[0].Open != nil {
			t.Errorf("%s: the minute holds %+v, %v; want its claim, finished", minute, held, err)
		}
	}
}

// A FIRE WHOSE HOLDER CANNOT BE READ IS NOBODY'S YET: the create was refused, and
// whether by this claim's own unanswered one is what the read was for.
//
// Mutation: answer that somebody else holds it, and a fire whose claim landed is
// never sent.
func TestAFireWhoseHolderCannotBeReadIsUnknown(t *testing.T) {
	t.Parallel()
	ns, nc := listeningServer(t)
	store := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	claim, minute := uuid.New(), "20260314T0900Z"
	if won, err := store.ClaimFire(t.Context(), minute, coord.FireClaim{Runner: "cto", ID: claim, At: time.Now()}); err != nil || !won {
		t.Fatalf("the first claim = %v, %v", won, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	read := jsapitest.MsgGet(bucketStream(store.fires))
	record, err := nc.RequestWithContext(ctx, read, fmt.Appendf(nil, `{"last_by_subj":%q}`,
		bucketSubjects(store.fires)+fireKey(minute, "cto")))
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}

	held := jsapitest.Hold(t, ns, read)
	type answer struct {
		won bool
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		won, claimErr := store.ClaimFire(ctx, minute, coord.FireClaim{Runner: "cto", ID: claim, At: time.Now()})
		answers <- answer{won, claimErr}
	}()
	// The create finds the key held, and then the read of its holder is refused.
	created, err := held.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = nc.Publish(created.Reply(), record.Data); err != nil {
		t.Fatalf("answer the create's read: %v", err)
	}
	holder, err := held.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = holder.Refuse(server.NewJSInsufficientResourcesError()); err != nil {
		t.Fatalf("refuse the holder's read: %v", err)
	}
	if got := <-answers; got.won || !errors.Is(got.err, coord.ErrUnavailable) {
		t.Fatalf("ClaimFire = %v, %v; want ErrUnavailable", got.won, got.err)
	}
}
