package kv

import (
	"fmt"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// A STOP THIS BUILD CAN'T READ IS A STOP, to whoever reads the record and to every watch, since
// a later build may write one in another shape and has stopped email with it: read as a
// store that doesn't answer, it would leave email on wherever the older build runs. It takes
// no second stop, and whoever read it can lift it.
//
// Mutation: raise a record that doesn't decode, or leave out of it what did.
func TestAStopNobodyCanReadStopsEmail(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	for name, tc := range map[string]struct {
		value string
		by    string
	}{
		"a reason of another shape": {`{"by":"jane.doe","by_kind":"operator","reason":{"text":"the bill"},` +
			`"at":"2026-12-27T09:00:00Z"}`, "jane.doe"},
		"garbled": {`{not json`, ""},
		"empty":   {``, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			heard, err := store.WatchEmailStop(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if u := <-heard; !u.Current || u.Stop != nil {
				t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
			}
			version, err := store.positions.Put(ctx, coord.EmailStopKey(), []byte(tc.value))
			if err != nil {
				t.Fatalf("plant the stop: %v", err)
			}
			later, err := store.WatchEmailStop(ctx)
			if err != nil {
				t.Fatalf("a watch opened while it stands: %v", err)
			}
			for when, updates := range map[string]<-chan coord.EmailStopUpdate{"before": heard, "after": later} {
				if u, open := <-updates; !open || u.Stop == nil || u.Stop.By != tc.by || u.Stop.Version != version {
					t.Errorf("a watch opened %s it was written heard %+v (open: %t), want the stop at version %d", when, u.Stop, open, version)
				}
			}
			if stop, found, err := store.EmailStop(ctx); err != nil || !found || stop.By != tc.by || stop.Version != version {
				t.Errorf("EmailStop = (%+v, %t, %v), want the stop as far as it reads", stop, found, err)
			}
			if _, stopped, err := store.CreateEmailStop(ctx, coord.EmailStop{By: "omar.ali", ByKind: iam.ActorOperator,
				Reason: "a customer complained", At: time.Now()}); err != nil || stopped {
				t.Errorf("a second stop = (%t, %v), want the first left as it stands", stopped, err)
			}
			if lifted, err := store.DeleteEmailStop(ctx, version); err != nil || !lifted {
				t.Errorf("lifting it = (%t, %v), want it lifted", lifted, err)
			}
			if u, open := <-heard; !open || u.Stop != nil {
				t.Errorf("after the lift the first watch heard %+v (open: %t), want that none stands", u.Stop, open)
			}
		})
	}
}
