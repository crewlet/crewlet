package artifactupload

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// staleReads is the reservations answering the first read of one upload's
// record as finalizing under another key: what a claim read just before that
// publish was refused and gave the upload back.
type staleReads struct {
	*memory.Fleet
	upload string
	mu     sync.Mutex
	stale  int
}

func (s *staleReads) UploadRecord(ctx context.Context, upload string) ([]byte, uint64, error) {
	raw, rev, err := s.Fleet.UploadRecord(ctx, upload)
	s.mu.Lock()
	doctor := upload == s.upload && s.stale > 0
	if doctor {
		s.stale--
	}
	s.mu.Unlock()
	if err != nil || raw == nil || !doctor {
		return raw, rev, err
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, 0, err
	}
	r.State, r.FinalizeKey = stateFinalizing, "another-publish"
	raw, err = json.Marshal(r)
	return raw, rev, err
}

// A CLAIM ASKS THE WINDOW IN THE ROUND THAT MOVES THE UPLOAD to finalizing,
// whatever an earlier read of it said: a claim that judged by a read showing
// the upload already claimed skipped the window, and its compare-and-set then
// took an upload given back since, whose window the store had closed.
//
// Mutation: ask the window only when a read ahead of the compare-and-set saw
// the upload open.
func TestAClaimAsksTheWindowInTheRoundThatTakesTheUpload(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	upload := uuid.NewString()
	res := &staleReads{Fleet: memory.NewFleet(), upload: upload, stale: 1}
	s := &Service{objects: bareObjects(t), leases: memory.New(), mono: time.Now, res: res, now: func() time.Time { return now },
		fleet: fleettime.New(func() time.Time { return now }, nil)}
	// NO WINDOW LEASE: the store closed the window.
	if _, err := s.writeRecord(t.Context(), &record{ID: upload, Principal: "ada", Purpose: purposePublish,
		Created: now, Expires: now.Add(time.Hour), State: stateOpen}, 0); err != nil {
		t.Fatal(err)
	}
	r := &run{s: s, op: operationOf(artifactsdomain.Call{OpKey: "a-publish"}, "asked"),
		claim: claimant{Run: "a-run"}, principal: "ada"}
	_, _, err := r.claimUpload(t.Context(), upload, purposePublish)
	if !errors.Is(err, ErrUploadExpired) {
		t.Fatalf("a claim of an upload whose window the store closed answered %v, want it expired", err)
	}
}
