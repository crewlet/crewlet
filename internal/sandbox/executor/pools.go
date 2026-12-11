package executor

import (
	"runtime"

	"github.com/crewlet/crewlet/internal/redact"
)

// NodeWork is what a node runs of this package's pools, which the engine says,
// as it alone reads the node's roles. The zero value runs none.
type NodeWork struct {
	// Boxes is whether the node hosts its seats' boxes: it collects their
	// runs, reads them for its peers, takes their sessions, reads what kept
	// sessions hold, and its seats read their transcripts.
	Boxes bool
	// Turns is how many turns the node runs at once (node.max_concurrent),
	// which bounds its reads of its runs' boxes too (internal/sandbox's
	// collections), and PeerReads how many reads of its boxes it makes at
	// once for its peers (the engine's boxReadsHeld): the base tier's count,
	// on a node hosting boxes.
	Turns, PeerReads int
	// LiveAdvances is how many reads of its live readings redact at once, a
	// set of stage buffers each, on a node hosting boxes: what the node's
	// memory backs of [LiveAdvancesAtMost] (internal/nodebudget's Node.Of).
	LiveAdvances int
	// PersonReads is whether the node answers people's reads of transcripts,
	// as its API does on a node serving ingress.
	PersonReads bool
}

// MemoryPools is the most w's pools hold at once on a node of memory bytes,
// each at its worst live with the heap's room under the engine's memory limit
// ([limitHeadroomHalves]; internal/engine's limitMemory): what the node keeps
// beside Gitlet before its git lanes and background work are sized
// (internal/gitlet/gitproc's Options.Reserve; the package doc's "The memory a
// node keeps for these pools"). One term a pool; a pool whose worst is a share
// of the node's memory reads memory.
func (w NodeWork) MemoryPools(memory int64) int64 {
	live := int64(w.transcriptReads()) * TranscriptReadHeldBytes
	if w.Boxes {
		live += int64(w.Turns+w.PeerReads)*baseTierReadBytes +
			SessionTakesAtOnce*takeBaseHeldBytes +
			CollectionLargeReadsAtOnce*largeReadHeldBytes() +
			HoldingsReadsAtOnce*threadChainHeldBytes +
			int64(w.LiveAdvances)*liveAdvanceHeldBytes()
	}
	return live * limitHeadroomHalves / 2
}

// liveAdvanceHeldBytes is what a read of a live reading holds past what the
// reading keeps: the set of stage buffers its redaction writes through
// (redact.StageSetBytes), of which the node's readings take
// [NodeWork.LiveAdvances] at most, each kept once filled. What a reading keeps between reads
// (redact.Stream.Retained) is the reading's.
func liveAdvanceHeldBytes() int64 { return int64(redact.StageSetBytes()) }

// largeReadHeldBytes is what the large slot ([CollectionLargeReadsAtOnce])
// adds at its worst: the larger of its holders' figures, never their sum. Each
// pass takes it through its own [passBudget] (readMainThread's, take.go's), so
// one holds it at a time: a collection's, past both its bases
// ([chainPassHeldBytes]), and a take's, its scrub and its meter at once,
// counted past its base ([takeLargeHeldBytes]), reading no summary. A
// collection's Gemini CLI count past its base holds less than a chain
// ([geminiCountLargeHeldBytes]).
func largeReadHeldBytes() int64 {
	return max(chainPassHeldBytes, takeLargeHeldBytes())
}

// chainPassHeldBytes is what a collection's pass holds past both its bases:
// its chain, whole, its base's 2.7 MiB in it ([threadChainHeldBytes]), and
// beside it its summary's words past their share ([summaryLargeHeldBytes]).
const chainPassHeldBytes = threadChainHeldBytes + summaryLargeHeldBytes

// transcriptReads is how many transcripts w's node decodes at once: every
// slot ([TranscriptReadsAtOnce]) where people read them, the seats' own
// ([SeatTranscriptReadsAtOnce]) where only its seats do, and none elsewhere.
func (w NodeWork) transcriptReads() int {
	switch {
	case w.PersonReads:
		return TranscriptReadsAtOnce
	case w.Boxes:
		return SeatTranscriptReadsAtOnce
	}
	return 0
}

// limitHeadroomHalves is the heap's room under the engine's memory limit, in
// halves of what is live: 1.5x. With none the collector never pauses (the
// scrub 2.3x slower); with half again every wait holds. Measured, GOMEMLIMIT at
// the binary's runtime overhead plus live x h, on two cores, beside the default:
//
//	h                     1.25         1.5         2            default
//	main thread, empty    25.5-26.2 s  23.5 s      22.5-23.3 s  22.3 s
//	main thread, ordinary 3.7-4.2 s    2.8-2.9 s   2.35-2.4 s   2.34 s
//	scrub, a pwd string   146 s        138-139 s   136 s        136 s
//
// The scrub's slowest shape at 1.5, a string torn at its last line (183 s),
// leaves internal/sandbox's SessionScrubWait 21 s.
const limitHeadroomHalves = 3

// LiveAdvancesAtMost is the most reads of a node of turns' live readings
// redact at once, and what bounds it ("turns" or "cores"): its turns, at most
// GOMAXPROCS, at least one. A read holding a set is CPU work, so holders past
// the cores add memory, not throughput. The node's memory may bound it lower
// (internal/nodebudget's Lines.LiveAdvances). GOMAXPROCS follows the
// container's CPU limit; the engine reads this once, at boot, so a later
// change of the runtime's leaves the sets where the budget counted them.
func LiveAdvancesAtMost(turns int) (int, string) {
	if cores := runtime.GOMAXPROCS(0); cores < turns {
		return max(1, cores), "cores"
	}
	return max(1, turns), "turns"
}

// LiveAdvancePoolBytes is what one more set of stage buffers adds to
// [NodeWork.MemoryPools]: the set with the heap's room under the limit.
func LiveAdvancePoolBytes() int64 { return liveAdvanceHeldBytes() * limitHeadroomHalves / 2 }
