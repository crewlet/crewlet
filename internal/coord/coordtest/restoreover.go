package coordtest

import (
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- the last restore that is over ----------------------------------------- //

var restoreOverCases = []fleetCase{{
	// ONE RECORD, THE LAST ONE'S: a backup brings the one of the restore before, which the next takes the place of. The same restore again
	// changes nothing, not even when it was over, since whoever writes it twice only didn't hear the first answer.
	name: "the last restore that is over takes the place of the one before",
	fn: func(h *fleetHarness) {
		if _, found, err := h.f.RestoreOver(h.ctx); err != nil || found {
			h.t.Fatalf("an empty store reads a restore that is over found=%t (%v)", found, err)
		}
		earlier := coord.RestoreOver{Restore: uuid.New(), At: h.now().In(time.FixedZone("east", 3600))}
		later := coord.RestoreOver{Restore: uuid.New(), At: earlier.At.Add(time.Hour), Streams: map[string]uint64{"A": 7, "B": 0}}
		for _, r := range []coord.RestoreOver{earlier, later} {
			for _, late := range []time.Duration{0, time.Minute} {
				again := r
				again.At = r.At.Add(late)
				if err := h.f.SetRestoreOver(h.ctx, again); err != nil {
					h.t.Fatalf("SetRestoreOver: %v", err)
				}
				is, found, err := h.f.RestoreOver(h.ctx)
				if err != nil || !found || is.Restore != r.Restore || !is.At.Equal(r.At) || !maps.Equal(is.Streams, r.Streams) || is.At.Location() != time.UTC {
					h.t.Fatalf("RestoreOver = (%+v, %t, %v), want %+v in UTC", is, found, err, r)
				}
			}
		}
	},
}, {
	// ONE THAT SAYS NOTHING IS REFUSED, and what stood before stands.
	name: "the end of a restore without its id or its instant, or of too many streams, is refused",
	fn: func(h *fleetHarness) {
		many := map[string]uint64{}
		for i := range coord.MaxRestoredStreams + 1 {
			many[strings.Repeat("s", i%coord.MaxRestoredStreamName+1)+string(rune('a'+i/coord.MaxRestoredStreamName))] = 1
		}
		for name, bad := range map[string]coord.RestoreOver{
			"no restore": {At: h.now()}, "no instant": {Restore: uuid.New()},
			"more streams than it holds": {Restore: uuid.New(), At: h.now(), Streams: many},
			"a stream without a name":    {Restore: uuid.New(), At: h.now(), Streams: map[string]uint64{"": 1}},
			"a name JSON escapes":        {Restore: uuid.New(), At: h.now(), Streams: map[string]uint64{"a<b": 1}},
			"a name that is too long": {Restore: uuid.New(), At: h.now(),
				Streams: map[string]uint64{strings.Repeat("s", coord.MaxRestoredStreamName+1): 1}},
		} {
			if err := h.f.SetRestoreOver(h.ctx, bad); !errors.Is(err, coord.ErrInvalidRestoreOver) {
				h.t.Errorf("with %s: %v, want it refused", name, err)
			}
		}
		if _, found, err := h.f.RestoreOver(h.ctx); err != nil || found {
			h.t.Errorf("a refused one was stored: found=%t (%v)", found, err)
		}
	},
}}
