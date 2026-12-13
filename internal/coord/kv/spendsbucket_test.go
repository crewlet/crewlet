package kv

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// A FLEET THAT RAN WITHOUT THE SPENDS BUCKET GAINS IT AT ITS NEXT BOOT, made
// by the open that makes the claims bucket: the same replicas, storage and
// limits, at the longest spend claim's age, and it holds a spend claim at
// once. A fleet upgraded from a build before it boots to working setup links,
// never to one that refuses every link because a bucket is missing.
//
// Mutation: open the spends bucket with storage or replicas of its own, or at
// the claims bucket's age, and this is red.
func TestAFleetWithoutTheSpendsBucketMakesItAsItMakesTheClaims(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	js := jsOf(embeddedNATS(t))
	prefix := fmt.Sprintf("s%d", bucketSeq.Add(1))
	if _, err := openFleetClaims(t, js, prefix, coord.MaxClaimTTL); err != nil {
		t.Fatalf("OpenFleet: %v", err)
	}
	if err := js.DeleteKeyValue(ctx, prefix+spendsSuffix); err != nil {
		t.Fatalf("take the spends bucket away, as a fleet from before it has none: %v", err)
	}
	store, err := openFleetClaims(t, js, prefix, coord.MaxClaimTTL)
	if err != nil {
		t.Fatalf("OpenFleet over a fleet without the spends bucket: %v", err)
	}
	config := func(suffix string) jetstream.StreamConfig {
		t.Helper()
		stream, err := js.Stream(ctx, "KV_"+prefix+suffix)
		if err != nil {
			t.Fatalf("the %s bucket's stream: %v", suffix, err)
		}
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatalf("the %s bucket's stream info: %v", suffix, err)
		}
		return info.Config
	}
	claims, spends := config(claimsSuffix), config(spendsSuffix)
	if spends.Replicas != claims.Replicas || spends.Storage != claims.Storage ||
		spends.MaxBytes != claims.MaxBytes || spends.MaxMsgSize != claims.MaxMsgSize ||
		spends.MaxMsgsPerSubject != claims.MaxMsgsPerSubject || spends.Discard != claims.Discard {
		t.Errorf("the spends bucket was made as replicas %d, storage %v, max bytes %d, max message %d, "+
			"history %d, discard %v; the claims bucket as %d, %v, %d, %d, %d, %v", spends.Replicas, spends.Storage,
			spends.MaxBytes, spends.MaxMsgSize, spends.MaxMsgsPerSubject, spends.Discard, claims.Replicas,
			claims.Storage, claims.MaxBytes, claims.MaxMsgSize, claims.MaxMsgsPerSubject, claims.Discard)
	}
	if spends.MaxAge != coord.MaxSpendClaimTTL {
		t.Errorf("the spends bucket was made at age %v, want coord.MaxSpendClaimTTL %v", spends.MaxAge,
			coord.MaxSpendClaimTTL)
	}
	won, err := store.ClaimSpend(ctx, "github-app-state:after-the-upgrade", coord.MaxSpendClaimTTL)
	if err != nil || !won {
		t.Errorf("a spend claim on the bucket the boot made = (%v, %v), want it won", won, err)
	}
}
