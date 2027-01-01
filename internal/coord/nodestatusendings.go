package coord

import (
	"time"

	"github.com/crewlet/crewlet/internal/iam"
)

// EndingsStuck is what a node says of the runs of seats it holds whose ending has failed at every
// try for as long as internal/sandbox counts as stuck (its EndingStuckAfter): each takes up
// one of its seat's slots or keeps mail waiting. Every data node raises `executor_ending_waits` off it,
// and every node's live state says it of the seat.
type EndingsStuck struct {
	// Runs is how many there are; at least one wherever the row says any.
	Runs int `json:"runs"`

	// HoldInbox names by their turns the ones a seat's whole inbox waits for, and Others the rest,
	// together at most [MaxEndingsStuck].
	HoldInbox []string `json:"hold_inbox"`
	Others    []string `json:"others"`

	// Seat is the handle of the seat that waits longest, bounded to [iam.MaxLogin]; Since when
	// it began to fail, on the node's own clock, what its tries waited left out; and Error why the
	// last one failed, bounded to [MaxEndingErrorBytes].
	Seat  string    `json:"seat"`
	Since time.Time `json:"since"`
	Error string    `json:"error"`
}

// MaxEndingsStuck is how many runs an [EndingsStuck] names, one of every seat first: 384, past the
// some 330 agents one node is good for with its memory as it is set
// (docs/getting-started/configuration.md), since a log or a store that doesn't answer keeps the
// endings of ALL a node's seats at once. A turn's id takes 39 bytes in the row, so they take 14,976 of
// its [MaxNodeStatusRowBytes]. A seat past them reads as if its run were only being closed, and its
// runs are in the count all the same.
const MaxEndingsStuck = 384

// MaxEndingErrorBytes bounds [EndingsStuck.Error] as stored: 512 bytes, a store's or a log's own
// words behind the step they stopped.
const MaxEndingErrorBytes = 512

// turnIDBytes is a turn's id, a UUID's text. One longer is none, and a cut one would name no turn.
const turnIDBytes = 36

// fit is s as its row stores it.
func (s EndingsStuck) fit() EndingsStuck {
	s.HoldInbox = fitTurns(s.HoldInbox, MaxEndingsStuck)
	s.Others = fitTurns(s.Others, MaxEndingsStuck-len(s.HoldInbox))
	s.Seat, s.Error = fitWithin(s.Seat, iam.MaxLogin), fitWithin(s.Error, MaxEndingErrorBytes)
	s.Since = s.Since.UTC()
	return s
}

// fitTurns is the first most of turns that are a turn's id.
func fitTurns(turns []string, most int) []string {
	out := make([]string, 0, min(len(turns), most))
	for _, turn := range turns {
		if len(out) == most {
			break
		}
		if jsonTextBytes(turn) <= turnIDBytes {
			out = append(out, turn)
		}
	}
	return out
}

// endingsStuckOf reads a row's endings, nil where it counts none, which no build writes.
func endingsStuckOf(raw []byte) *EndingsStuck {
	s := partOf[EndingsStuck](raw, "endings")
	if s == nil || s.Runs <= 0 {
		return nil
	}
	return s
}
