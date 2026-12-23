package kv

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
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
		"garbled":    `{not json`,
		"empty":      ``,
		"no-claim":   `{"at":"2026-03-14T09:00:00Z"}`,
		"id-retyped": `{"claim":7}`,
	} {
		if _, err := store.fires.Put(t.Context(), fireKey(minute, "cto"), []byte(value)); err != nil {
			t.Fatalf("plant %s: %v", minute, err)
		}
		if won, err := store.ClaimFire(t.Context(), minute, "cto", uuid.New(), time.Now()); won || err != nil {
			t.Errorf("%s: ClaimFire = %v, %v; want false, nil", minute, won, err)
		}
		if held, err := store.FireHeldBy(t.Context(), minute, "cto", uuid.New()); held || err != nil {
			t.Errorf("%s: FireHeldBy = %v, %v; want false, nil", minute, held, err)
		}
	}
}
