package kv

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// A MEET'S BYTES THAT DO NOT DECODE ARE AN UNREADABLE RECORD, and a store that was not reached
// is not one: a meet's message waits for the second and is given up on the first.
//
// Mutation: answer either as the other, and this goes red.
func TestAMeetWhoseBytesDoNotDecodeIsUnreadable(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	store := openFleet(t, nc)
	createRaceMeet(t, store)
	if _, err := store.meets.Put(t.Context(), encodeKey(raceMeet.String()), []byte("{")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, _, err := store.Meet(t.Context(), raceMeet); !errors.Is(err, coord.ErrMeetUnreadable) {
		t.Errorf("Meet = %v, want ErrMeetUnreadable", err)
	}
	nc.Close()
	if _, _, err := store.Meet(t.Context(), raceMeet); err == nil || errors.Is(err, coord.ErrMeetUnreadable) {
		t.Errorf("with the store gone Meet = %v, want an error that is not ErrMeetUnreadable", err)
	}
}
