package coord

import (
	"time"

	"github.com/crewlet/crewlet/internal/iam"
)

// EndingsStuck is what a node says of the runs of seats it holds whose ending has failed at every
// try for as long as internal/sandbox counts as stuck (its EndingStuckAfter): each holds its
// seat's whole inbox. Every data node raises `executor_ending_waits` off it, and every node's
// live state reads such a seat as stopped.
type EndingsStuck struct {
	// Runs is how many there are; at least one wherever the row says any.
	Runs int `json:"runs"`

	// Turns names them by their turns, at most [MaxEndingsStuck]: one of every seat first, the
	// seat that waits longest before the others, since one says that its seat's inbox is held.
	Turns []string `json:"turns"`

	// Seat is the handle of the seat that waits longest, bounded to [iam.MaxLogin]; Since when
	// it began to fail, on the node's own clock, what its tries waited left out; and Error why the
	// last one failed, bounded to [MaxEndingErrorBytes].
	Seat  string    `json:"seat"`
	Since time.Time `json:"since"`
	Error string    `json:"error"`
}

// MaxEndingsStuck is how many seats [EndingsStuck.Turns] covers: 384, past the some 330 agents one
// node is good for with its memory as it is set (docs/getting-started/configuration.md), since a log
// or a store that doesn't answer keeps the endings of ALL a node's seats at once. A turn's id takes
// 39 bytes in the row, so they take 14,976 of its [MaxNodeStatusRowBytes]. A seat past them reads as
// working, and its runs are in the count all the same.
const MaxEndingsStuck = 384

// MaxEndingErrorBytes bounds [EndingsStuck.Error] as stored: 512 bytes, a store's or a log's own
// words behind the step they stopped.
const MaxEndingErrorBytes = 512

// turnIDBytes is a turn's id, a UUID's text. One longer is none, and a cut one would name no turn.
const turnIDBytes = 36

// fit is s as its row stores it.
func (s EndingsStuck) fit() EndingsStuck {
	turns := make([]string, 0, min(len(s.Turns), MaxEndingsStuck))
	for _, turn := range s.Turns {
		if len(turns) == MaxEndingsStuck {
			break
		}
		if jsonTextBytes(turn) <= turnIDBytes {
			turns = append(turns, turn)
		}
	}
	s.Turns = turns
	s.Seat, s.Error = fitWithin(s.Seat, iam.MaxLogin), fitWithin(s.Error, MaxEndingErrorBytes)
	s.Since = s.Since.UTC()
	return s
}

// endingsStuckOf reads a row's endings, nil where it counts none, which no build writes.
func endingsStuckOf(raw []byte) *EndingsStuck {
	s := partOf[EndingsStuck](raw, "endings")
	if s == nil || s.Runs <= 0 {
		return nil
	}
	return s
}
