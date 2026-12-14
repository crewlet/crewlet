package config

import (
	"errors"
	"strings"
	"testing"
)

// A SEAT'S BOX ARCHIVE BUDGET is 4 GiB by default, and refused at zero, below
// one box at its bound, or past the typo guard: no value keeps no archive (the
// object store's backend decides that), so zero is a typo, never "off".
// Mutation: drop the range check, drop the default, or accept a budget no
// archive at its bound fits, and a case goes red.
func TestTheBoxArchiveBudgetIsHeldToItsRange(t *testing.T) {
	t.Parallel()
	path := Path{"turn_engine", "conversation_session"}
	for name, tc := range map[string]struct {
		bytes   *int64
		refused bool
		want    int64
	}{
		"unset":          {want: DefaultBoxArchiveBytesPerSeat},
		"zero":           {bytes: new(int64(0)), refused: true},
		"the least":      {bytes: new(BoxArchiveBytesPerSeatFloor), want: BoxArchiveBytesPerSeatFloor},
		"one byte short": {bytes: new(BoxArchiveBytesPerSeatFloor - 1), refused: true},
		"below zero":     {bytes: new(int64(-1)), refused: true},
		"the most":       {bytes: new(BoxArchiveBytesPerSeatCeiling), want: BoxArchiveBytesPerSeatCeiling},
		"past the guard": {bytes: new(BoxArchiveBytesPerSeatCeiling + 1), refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := DefaultConversationSession()
			if tc.bytes != nil {
				c.MaxBoxArchiveBytesPerSeat = *tc.bytes
			}
			err := c.validate(path)
			if tc.refused {
				if !errors.Is(err, ErrOutOfRange) || !strings.Contains(err.Error(), "max_box_archive_bytes_per_seat") {
					t.Fatalf("validate = %v, want max_box_archive_bytes_per_seat refused as out of range", err)
				}
				return
			}
			if err != nil || c.BoxArchiveBudget() != tc.want {
				t.Fatalf("validate = %v, budget %d; want accepted at %d", err, c.BoxArchiveBudget(), tc.want)
			}
		})
	}
}
