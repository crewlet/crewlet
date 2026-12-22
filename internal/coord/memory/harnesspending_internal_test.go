package memory

import (
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
)

// THE TWIN NAMES A RECORD THAT DOES NOT READ AS THE BROKER DOES: beside the
// heads that read in the listing a drain works from, and as a failure of the
// ones that hand back heads alone. Deleting the seat's memory takes it all the
// same.
//
// Mutation: leave the record out of the listing, out of the failure, or out of
// the deletion, and this is red.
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
	if heads, err := f.SeatHarnessPendingHeads(t.Context(), whole.ID.Handle); err == nil {
		t.Errorf("the seat's heads = %d heads, want an error", len(heads))
	}
	if gone, err := f.PurgeSeatHarnessPending(t.Context(), broken.ID.Handle, broken.ID.Harness); err != nil || gone != 1 {
		t.Errorf("deleting that harness's memory = (%d, %v), want the unread record gone", gone, err)
	}
	if heads, err := f.HarnessPendingHeads(t.Context()); err != nil || len(heads) != 1 {
		t.Errorf("after it %d heads list (%v), want the other harness's alone", len(heads), err)
	}
}
