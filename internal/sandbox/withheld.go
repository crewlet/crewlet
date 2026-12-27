package sandbox

import "github.com/crewlet/crewlet/internal/events/types"

// A Withholding is a piece of a run's box a read of it refused, or did not
// show, and why: counted by the node's [CollectMeter], so what a collection
// gives up is seen beside what it reads.
type Withholding struct {
	Piece  WithheldPiece
	Reason WithheldReason
}

// WithheldPiece is the kind of piece a read withheld.
type WithheldPiece string

const (
	// WithheldErrorStream is the end of a run's error stream, which its
	// failure and transcript show.
	WithheldErrorStream WithheldPiece = "error_stream"
	// WithheldEventStream is a run's event stream, decoded for its result.
	WithheldEventStream WithheldPiece = "event_stream"
	// WithheldWholePiece is a file a collection reads whole: its result,
	// report, session record, exit status and the rest.
	WithheldWholePiece WithheldPiece = "whole_piece"
	// WithheldSessionRecord is a harness's session record, walked for its
	// notes and newest summary.
	WithheldSessionRecord WithheldPiece = "session_record"
	// WithheldRequestRecord is a harness's own record of its agent steps,
	// which its collection counts against the run's turn cap.
	WithheldRequestRecord WithheldPiece = "request_record"
)

// Valid reports whether p is a piece a read names.
func (p WithheldPiece) Valid() bool {
	switch p {
	case WithheldErrorStream, WithheldEventStream, WithheldWholePiece, WithheldSessionRecord,
		WithheldRequestRecord:
		return true
	}
	return false
}

// WithheldReason is why a read withheld a piece.
type WithheldReason string

const (
	// WithheldPastBound is a read its time ran out on before it ended.
	WithheldPastBound WithheldReason = "bound"
	// WithheldRefused is a text the redaction stream refused.
	WithheldRefused WithheldReason = "refused"
	// WithheldChanged is a file cut or written over while it was read, or
	// read short of the size its open found ([FileChanged]).
	WithheldChanged WithheldReason = "changed"
	// WithheldGrown is a file grown past the size its open found
	// ([FileAppended]), where the read stands for the whole file.
	WithheldGrown WithheldReason = "grown"
	// WithheldTooLarge is a file past the box's whole-read cap.
	WithheldTooLarge WithheldReason = "too_large"
	// WithheldNotRegular is a path that is no regular file.
	WithheldNotRegular WithheldReason = "not_regular"
	// WithheldUnreachable is a path the box refused to follow: one that leads
	// out of it or into the engine's own directory, that loops, or that its
	// permissions close ([PathRefusedError]).
	WithheldUnreachable WithheldReason = "unreachable"
	// WithheldUnsettled is a stream still being written whose redaction had
	// settled too little of what was read to show its end.
	WithheldUnsettled WithheldReason = "unsettled"
	// WithheldUnreached is a record the run's own script was to read, and ended
	// before it did.
	WithheldUnreached WithheldReason = "unreached"
)

// Valid reports whether r is a reason a read gives.
func (r WithheldReason) Valid() bool {
	switch r {
	case WithheldPastBound, WithheldRefused, WithheldChanged, WithheldGrown, WithheldTooLarge,
		WithheldNotRegular, WithheldUnreachable, WithheldUnsettled, WithheldUnreached:
		return true
	}
	return false
}

// CollectMeter counts what this node's reads of its runs' boxes withheld
// ([CoordinatorOptions.Collects]).
type CollectMeter interface {
	Withheld(Withholding)
	// SpendGap counts one launch whose record says its spend falls short of
	// what it spent ([Result.SpendGap]), by gap and harness.
	SpendGap(gap types.SpendGap, harness string)
	// SubagentGap counts one launch whose record says a sub-agent's answer
	// never reached its main agent ([Result.SubagentGap]), by gap and harness.
	SubagentGap(gap types.SubagentGap, harness string)
	// ShortResume counts one launch whose continued session opened far smaller
	// than it had been ([Result.ShortResume]), by harness.
	ShortResume(harness string)
}

// countWithheld hands each of withheld to meter, where there is one: a read returns
// what it withheld ([Result.Withheld], [MainThreadReading.Withheld]) and the
// node that made it counts it, so no reader holds the node's meter.
func countWithheld(meter CollectMeter, withheld []Withholding) {
	for _, w := range withheld {
		w.To(meter)
	}
}

// To hands w to meter, where there is one.
func (w Withholding) To(meter CollectMeter) {
	if meter != nil {
		meter.Withheld(w)
	}
}
