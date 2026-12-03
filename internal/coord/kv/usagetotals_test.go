package kv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// AN EPOCH NO READER CAN CARRY IS REFUSED NAMING THE PURGE a restore by hand
// runs (docs/guides/backup.md), after which the next read mints one.
// Mutation: answer a recorded entry unvalidated, or rename the class's key.
func TestAnUnreadableUsageTotalsEpochNamesThePurgeTheGuideRuns(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	fleet := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	ctx := t.Context()
	key := coord.UsageTotalsEntryKey(coord.UsageTotalsEpochEntry)
	if _, err := fleet.positions.Put(ctx, key,
		[]byte(`{"value":"not an epoch","minted_at":"2026-12-01T08:00:00Z"}`)); err != nil {
		t.Fatalf("plant an epoch outside the grammar: %v", err)
	}
	_, err := fleet.AgreeUsageTotals(ctx, coord.MintUsageTotalsSeries(time.Now()))
	remove := fmt.Sprintf("nats kv purge %s %s", fleet.positions.Bucket(), key)
	if !errors.Is(err, coord.ErrInvalidUsageTotals) || !strings.Contains(err.Error(), remove) {
		t.Fatalf("an epoch outside the grammar = %v, want it refused naming %q", err, remove)
	}
	if err := fleet.positions.Purge(ctx, key); err != nil {
		t.Fatalf("purge the epoch: %v", err)
	}
	if series, err := fleet.AgreeUsageTotals(ctx, coord.MintUsageTotalsSeries(time.Now())); err != nil ||
		coord.ValidateUsageTotalsMark(coord.UsageTotalsEpochEntry, series.Epoch) != nil {
		t.Fatalf("after the purge the series is %+v (%v), want an epoch minted", series, err)
	}

	guide, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "guides", "backup.md"))
	if err != nil {
		t.Fatal(err)
	}
	production := "nats kv purge crewlet" + positionsSuffix + " " + key
	if !strings.Contains(string(guide), production) {
		t.Errorf("docs/guides/backup.md does not name the purge a restore by hand runs, %q", production)
	}
}
