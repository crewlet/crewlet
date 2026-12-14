package executor

import (
	"runtime"

	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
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
	// ReadingBudget is the most bytes a node hosting boxes lets the readings
	// of its runs hold at once (internal/sandbox's LiveFeeds), each its run's
	// live view and the checkpoint its collection goes on from, charged what
	// it holds: internal/nodebudget's, at most [ReadingBudgetCeiling].
	ReadingBudget int64
	// ObjectBuffers is the most the node's object store holds in transfer
	// buffers at once, on every node: its backend's constant
	// (s3obj.BufferBytes, natsobj.BufferBytes), which the engine names as it
	// alone reads the node's store.objects.
	ObjectBuffers int64
	// Archives is whether a node hosting boxes seals its evicted kept boxes
	// to move and restores the ones its launches find sealed, as it does
	// where its company's objects are in a bucket (internal/sandbox's
	// boxrestore.go): one seal at a time, and Restores restores at once, what
	// the node's memory backs of sandbox.RestoresAtMost (internal/nodebudget's
	// Node.Of).
	Archives bool
	Restores int
}

// MemoryPools is the most w's pools hold at once on a node of memory bytes,
// each at its worst live with the heap's room under the engine's memory limit
// ([limitHeadroomHalves]; internal/engine's limitMemory): what the node keeps
// beside Gitlet before its git lanes and background work are sized
// (internal/gitlet/gitproc's Options.Reserve; the package doc's "The memory a
// node keeps for these pools"). One term a pool; a pool whose worst is a share
// of the node's memory reads memory.
func (w NodeWork) MemoryPools(memory int64) int64 {
	live := int64(w.transcriptReads())*TranscriptReadHeldBytes + w.ObjectBuffers
	if w.Boxes {
		live += int64(w.Turns+w.PeerReads)*baseTierReadBytes +
			SessionTakesAtOnce*takeBaseHeldBytes +
			CollectionLargeReadsAtOnce*largeReadHeldBytes() +
			HoldingsReadsAtOnce*threadChainHeldBytes +
			w.ReadingBudget +
			int64(w.LiveAdvances)*liveAdvanceHeldBytes()
		if w.Archives {
			live += sandbox.SealsAtOnce*SealHeldBytes + int64(w.Restores)*RestoreHeldBytes
		}
	}
	return live * limitHeadroomHalves / 2
}

// SealPoolBytes is what the node's seals add to [NodeWork.MemoryPools] where
// it seals ([NodeWork.Archives]): with the heap's room under the limit.
func SealPoolBytes() int64 {
	return sandbox.SealsAtOnce * SealHeldBytes * limitHeadroomHalves / 2
}

// RestorePoolBytes is what each restore at once adds to
// [NodeWork.MemoryPools], with the heap's room under the limit.
func RestorePoolBytes() int64 { return RestoreHeldBytes * limitHeadroomHalves / 2 }

// SealHeldBytes is the most one seal holds of the engine's heap: its upload's
// part buffers at full width (s3obj.TransferBufferBytes), since a box is
// sealed only to a bucket, and its codec beside them ([sandbox.SealCodecBytes]),
// held to it by sandbox's TestASealHoldsAtMostItsFigure.
const SealHeldBytes = s3obj.TransferBufferBytes + sandbox.SealCodecBytes

// RestoreHeldBytes is the most one restore holds of the engine's heap: its
// read's part buffers at full width and its codec beside them
// ([sandbox.RestoreCodecBytes]), held by TestARestoreHoldsAtMostItsFigure.
const RestoreHeldBytes = s3obj.TransferBufferBytes + sandbox.RestoreCodecBytes

// ReadingBudgetCeiling is the most a node running turns turns at once lets
// its readings hold where no box line counts its runs, or its memory is
// unread ([NodeWork.ReadingBudget]): a typical reading for each turn and one
// at its bound beside them. A JUDGEMENT: past it a reading only saves a
// re-read of its run later.
func ReadingBudgetCeiling(turns int) int64 {
	return int64(max(1, turns))*ReadingTypicalBytes + ReadingAtBoundBytes()
}

// ReadingsFloorBytes is the least a node hosting boxes keeps for its
// readings: one at its bound and one typical beside it. A node whose memory
// cannot hold it beside its other floors is refused at boot.
func ReadingsFloorBytes() int64 { return ReadingAtBoundBytes() + ReadingTypicalBytes }

// ReadingPoolBytes is what a budget of budget bytes adds to
// [NodeWork.MemoryPools]: the budget with the heap's room
// ([limitHeadroomHalves]).
func ReadingPoolBytes(budget int64) int64 { return budget * limitHeadroomHalves / 2 }

// ReadingBudgetIn is the most budget whose [ReadingPoolBytes] fits in pool.
func ReadingBudgetIn(pool int64) int64 { return pool * 2 / limitHeadroomHalves }

// ReadingTypicalBytes is what a typical reading is charged
// (internal/sandbox's LiveFeeds), its decoder's per-request state measured: a
// Codex run of fifty thousand requests, the heaviest runner's, 10.1 MiB
// (BenchmarkACheckpointHeldBetweenReads, charged-B; the heap it alone held
// agrees), rounded up, beside the host's text ([hostTextBytes]).
const ReadingTypicalBytes int64 = 11<<20 + hostTextBytes

// ReadingAtBoundBytes is what a reading at its bound is charged: the most its
// text can hold at one moment between reads, every term a constant's, its
// decoder's per-request state left to [ReadingTypicalBytes], measured. A
// reading keeps one stream's text between reads, its event stream's once its
// transcript spoke ([follower.hear]), the larger; no set of stage buffers,
// which [NodeWork.MemoryPools] counts. Each term's partners and measure are
// internal/nodebudget's table ("The readings' floor").
func ReadingAtBoundBytes() int64 {
	return int64(redact.StreamHeldBytes()+redact.LookBack) + // its redaction parked, its live text past settled
		sandbox.MaxRunTextBytes + // the record's halves
		3*sandbox.LiveHoldBytes + // the view: written, not final (twice keep), and shown
		readingLineBytes + // the decoder's line buffers
		hostTextBytes
}

// readingLineBytes is the most a reading's decoding holds in line buffers
// between reads: entries pending and a long entry's chunk, each grown by
// append to under twice [lineChunkBytes]; the line held and the reader's
// buffer, [lineChunkBytes] each; a skipped line's head and tail, each under
// twice its bound ([streamLines]).
const readingLineBytes = 6*lineChunkBytes + 2*(skipHeadBytes+skipTailBytes)

// hostTextBytes is the most the host keeps of the text a reading showed
// (internal/sandbox's liveSnapshot), which its charge counts too.
const hostTextBytes = sandbox.LiveHoldBytes + sandbox.MaxRunTextBytes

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
