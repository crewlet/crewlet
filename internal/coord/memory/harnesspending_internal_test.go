package memory

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
)

// THE TWIN NAMES A RECORD THAT DOES NOT READ AS THE BROKER DOES: beside the
// heads that read in the listing a drain works from, and as a failure of the
// ones that hand back heads alone. It is removed as it was listed.
//
// Mutation: leave the record out of the listing or out of the failure, or keep
// it at its removal, and this is red.
func TestTheTwinNamesAWaitingCaptureItCannotRead(t *testing.T) {
	t.Parallel()
	f := NewFleet()
	whole := coordtest.WidestHarnessPending()
	broken := whole
	broken.ID.OpID, broken.ID.Harness = "broken", "codex"
	for _, p := range []coord.HarnessPending{whole, broken} {
		if created, err := f.CreateHarnessPending(t.Context(), p); err != nil || !created {
			t.Fatalf("file %s = (%v, %v), want filed", p.ID.OpID, created, err)
		}
	}
	key := coord.HarnessPendingKey(broken.ID)
	held := f.harnessPending[key]
	held.head = "{"
	f.harnessPending[key] = held

	for _, handle := range []string{"", whole.ID.Handle} {
		listing, err := f.ListHarnessPending(t.Context(), handle)
		if err != nil || len(listing.Heads) != 1 || listing.Heads[0].ID != whole.ID || len(listing.Unread) != 1 {
			t.Fatalf("the listing of %q = (%d heads, %+v, %v), want the one that reads and the one that does not",
				handle, len(listing.Heads), listing.Unread, err)
		}
		if u := listing.Unread[0]; u.Key != key || u.ID != broken.ID || u.Version != held.version || u.Err == nil {
			t.Errorf("the unread record lists as %+v, want its key, id, version and why", u)
		}
	}
	if heads, err := f.HarnessPendingHeads(t.Context()); err == nil {
		t.Errorf("every head = %d heads, want an error", len(heads))
	}
	unread := coord.UnreadHarnessPending{Key: key, Version: held.version}
	if removed, err := f.PurgeUnreadHarnessPending(t.Context(), unread); err != nil || !removed {
		t.Errorf("removing the unread record as listed = (%t, %v), want it gone", removed, err)
	}
	if heads, err := f.HarnessPendingHeads(t.Context()); err != nil || len(heads) != 1 {
		t.Errorf("after it %d heads list (%v), want the one that reads alone", len(heads), err)
	}
}

// THE TWIN HOLDS ITS QUEUE AS THE BROKER DOES: past the ceiling a create and a
// change are refused for room and what waits stays, and a company that keeps no
// queue has nothing waiting and files nothing.
//
// Mutations, each red: count nothing against the ceiling; count the record a
// change replaces beside the change; keep what waited where none is kept.
func TestTheTwinRefusesHarnessMemoryPastItsCeiling(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := NewFleet()
	first := coordtest.WidestHarnessPending()
	first.Databases, first.Body = nil, make([]byte, 100)
	if created, err := f.CreateHarnessPending(ctx, first); err != nil || !created {
		t.Fatalf("file the first = (%t, %v), want filed", created, err)
	}
	// WRITTEN AGAIN ONCE, so it states when it was filed as every later change does.
	read, _, err := f.HarnessPending(ctx, first.ID)
	if err != nil {
		t.Fatalf("read it back: %v", err)
	}
	if _, updated, err := f.UpdateHarnessPending(ctx, read); err != nil || !updated {
		t.Fatalf("write it again = (%t, %v), want written", updated, err)
	}
	held, err := f.HarnessPendingBytes(ctx)
	if err != nil {
		t.Fatalf("size the queue: %v", err)
	}
	f.HoldHarnessPending(held)
	second := first
	second.ID.OpID = "second"
	if created, full := f.CreateHarnessPending(ctx, second); created || !errors.Is(full, coord.ErrNoHarnessPendingRoom) {
		t.Errorf("a capture past the ceiling = (%t, %v), want it refused for room", created, full)
	}
	heads, err := f.HarnessPendingHeads(ctx)
	if err != nil || len(heads) != 1 {
		t.Fatalf("after the refusal %d wait (%v), want the first alone", len(heads), err)
	}
	first.Version, first.FiledAt, first.Body = heads[0].Version, heads[0].FiledAt, make([]byte, 101)
	if _, updated, err := f.UpdateHarnessPending(ctx, first); updated || !errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		t.Errorf("a change a byte past the ceiling = (%t, %v), want it refused for room", updated, err)
	}
	first.Body = make([]byte, 100)
	if _, updated, err := f.UpdateHarnessPending(ctx, first); err != nil || !updated {
		t.Errorf("a change of the same size = (%t, %v), want it written", updated, err)
	}

	f.HoldHarnessPending(0)
	if keeps, err := f.KeepsHarnessPending(ctx); keeps || err != nil {
		t.Errorf("a company held to no queue keeps one = (%t, %v), want none", keeps, err)
	}
	if heads, err := f.HarnessPendingHeads(ctx); err != nil || len(heads) != 0 {
		t.Errorf("a company that keeps no queue has %d waiting (%v), want none", len(heads), err)
	}
	if created, err := f.CreateHarnessPending(ctx, second); created || !errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		t.Errorf("filing where no queue is kept = (%t, %v), want it refused for room", created, err)
	}
}
