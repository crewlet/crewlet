package executor

import (
	"runtime"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A NODE KEEPS THE POOLS IT RUNS, EACH AT ITS WORST LIVE AND HALF AGAIN, the
// heap's room under the engine's memory limit: a node hosting boxes keeps a
// base read for each of its turns and its peers' reads, a set of stage
// buffers for each of its live advances, the takes at their base, the large
// slot at its holder's worst and a reading's slot at a chain, and its seats'
// one transcript read; one answering people keeps every transcript slot; one
// doing neither keeps nothing.
//
// Mutations, each red: keep no room, or the default GOGC's twice live; count
// the turns or the peers' reads off a node hosting boxes, or neither on one;
// count people's reads where only seats read, or the seats' where people do;
// count the large slot at a chain alone; count a set of stage buffers a turn.
func TestANodeKeepsThePoolsItRunsWithTheLimitsRoom(t *testing.T) {
	t.Parallel()
	boxes := NodeWork{Boxes: true, Turns: 32, PeerReads: 64, LiveAdvances: 4}
	seatsLive := int64(96*baseTierReadBytes) + SessionTakesAtOnce*takeBaseHeldBytes +
		CollectionLargeReadsAtOnce*largeReadHeldBytes() + HoldingsReadsAtOnce*threadChainHeldBytes +
		4*int64(redact.StageSetBytes())
	for _, tc := range []struct {
		name string
		work NodeWork
		live int64
	}{
		{"none", NodeWork{}, 0},
		{"turns and peers' reads alone, hosting no box", NodeWork{Turns: 32, PeerReads: 64}, 0},
		{"people's reads", NodeWork{PersonReads: true}, TranscriptReadsAtOnce * TranscriptReadHeldBytes},
		{"boxes", boxes, seatsLive + SeatTranscriptReadsAtOnce*TranscriptReadHeldBytes},
		{"boxes and people's reads", NodeWork{Boxes: true, Turns: 32, PeerReads: 64, PersonReads: true, LiveAdvances: 4},
			seatsLive + TranscriptReadsAtOnce*TranscriptReadHeldBytes},
		{"boxes, one turn more", NodeWork{Boxes: true, Turns: 33, PeerReads: 64, LiveAdvances: 4},
			seatsLive + baseTierReadBytes + SeatTranscriptReadsAtOnce*TranscriptReadHeldBytes},
		{"boxes, one live advance more", NodeWork{Boxes: true, Turns: 32, PeerReads: 64, LiveAdvances: 5},
			seatsLive + int64(redact.StageSetBytes()) + SeatTranscriptReadsAtOnce*TranscriptReadHeldBytes},
	} {
		if got, want := tc.work.MemoryPools(16<<30), tc.live+tc.live/2; got != want {
			t.Errorf("%s (%+v): the node keeps %d bytes for the executor's pools, want %d", tc.name, tc.work,
				got, want)
		}
	}
	more := boxes
	more.LiveAdvances++
	if got, want := LiveAdvancePoolBytes(), more.MemoryPools(16<<30)-boxes.MemoryPools(16<<30); got != want {
		t.Errorf("one more set of stage buffers is said to add %d bytes to the pools, and adds %d", got, want)
	}
}

// A SEAL AND A RESTORE ARE EACH COUNTED AT THEIR CODEC, AND THEIR PART
// BUFFERS ONCE, in the object store's: a node on the bucket that seals keeps
// the s3 backend's buffers whole (s3obj.BufferBytes, the budget every upload
// and read takes its parts from) and beside them one seal's codec and each
// restore's at once, with the limit's room, and no transfer's buffers again.
//
// Mutations, each red: count a seal or a restore at its codec and its
// transfer's buffers; leave a codec out; count the restores once whatever
// their number; leave the object store's buffers out.
func TestASealAndARestoreAreCountedAtTheirCodecBesideTheObjectStoresBuffers(t *testing.T) {
	t.Parallel()
	boxes := NodeWork{Boxes: true, Turns: 32, PeerReads: 64, LiveAdvances: 4}
	sealing := boxes
	sealing.ObjectBuffers, sealing.Archives, sealing.Restores = s3obj.BufferBytes, true, 3
	live := int64(s3obj.BufferBytes + sandbox.SealsAtOnce*sandbox.SealCodecBytes + 3*sandbox.RestoreCodecBytes)
	if got, want := sealing.MemoryPools(16<<30)-boxes.MemoryPools(16<<30), live+live/2; got != want {
		t.Errorf("a node on the bucket sealing with 3 restores at once keeps %d bytes more, want %d: the "+
			"backend's buffers once and the codecs beside them", got, want)
	}
	seal, restore := int64(sandbox.SealCodecBytes), int64(sandbox.RestoreCodecBytes)
	if got, want := SealPoolBytes(), sandbox.SealsAtOnce*seal*3/2; got != want {
		t.Errorf("the seals are said to add %d bytes to the pools, want %d", got, want)
	}
	if got, want := RestorePoolBytes(), restore*3/2; got != want {
		t.Errorf("a restore is said to add %d bytes to the pools, want %d", got, want)
	}
}

// THE LARGE SLOT IS COUNTED AT THE LARGER OF ITS TWO HOLDERS, never their sum:
// one pass holds it at a time, a collection's with its chain or a take's, its
// scrub at the plaintext's bound and the longest value it can hold beside the
// most its meter holds, a Claude Code meter's line or a Gemini CLI count at its
// ids' bound, all past the base the take's own slot already counts, each
// figure from its own definition. A take's outweighs a chain's, and a Gemini
// CLI count a Claude Code meter's line.
//
// Mutations, each red: count the slot at a chain alone, or at the chain and
// the take summed; leave the meter out of the take, count a Claude Code
// meter's line alone, or count a meter's base again; count the scrub's base
// again; size the scrub with no value, or at a reading of nothing.
func TestTheLargeSlotIsCountedAtTheLargerOfItsTwoHolders(t *testing.T) {
	t.Parallel()
	chain := int64(chainPassHeldBytes)
	line := int64(threadLineMax-collectionBaseLineCharge) * 5 / 4
	count := int64(geminiCountLargeHeldBytes - meterBaseHeldBytes)
	take := scrubHeldBytes(scrubPlainMax, scrubLongestMax) - scrubBaseHeldBytes + max(line, count)
	if take == chain || count <= line {
		t.Fatalf("the premise: a take past its base holds %d bytes, what a chain's pass does beside its summary, "+
			"or a Gemini CLI count past its base %d, no more than a Claude Code meter's line %d", take, count, line)
	}
	if got := largeReadHeldBytes(); got != max(chain, take) {
		t.Errorf("the large slot is counted at %d bytes, want the larger of a chain's beside its summary's %d "+
			"and a take's %d", got, chain, take)
	}
}

// THE SCRUB'S LONGEST VALUE IS WITHIN ITS BOUND: a capture's values at their
// bound in one line of control bytes, which its JSON form writes in six bytes
// each, make the longest value the scrub holds, exactly the figure its memory
// is counted at; invalid bytes, three bytes each in that form, make less.
//
// Mutation, red: count the longest value at fewer than six bytes a byte.
func TestTheScrubsLongestValueIsWithinItsBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		b     string
		exact bool
	}{{"\x01", true}, {"\xff", false}} {
		worst := strings.Repeat(tc.b, sandbox.MaxScrubBytes)
		got := newScrubber([]string{worst}).values.longest
		if got > scrubLongestMax || tc.exact && got != scrubLongestMax {
			t.Errorf("a capture's values at their bound, every byte %q, make a longest value of %d bytes, "+
				"want scrubLongestMax, %d, exact %t", tc.b, got, scrubLongestMax, tc.exact)
		}
	}
}

// A NODE'S LIVE READINGS REDACT AT ITS TURNS, AT MOST ITS CORES, AT LEAST
// ONE: a read holding a set is CPU work, so a set past the cores is memory
// and no throughput. Not parallel: it sets the process's GOMAXPROCS.
//
// Mutation: drop the cores' cap, or the floor of one.
func TestLiveReadingsRedactAtTheTurnsAtMostTheCores(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	for _, tc := range []struct {
		turns, want int
		by          string
	}{{32, 4, "cores"}, {5, 4, "cores"}, {4, 4, "turns"}, {3, 3, "turns"}, {1, 1, "turns"}, {0, 1, "turns"}} {
		if got, by := LiveAdvancesAtMost(tc.turns); got != tc.want || by != tc.by {
			t.Errorf("%d turns on 4 cores redact %d reads at once, bounded by %s, want %d by %s",
				tc.turns, got, by, tc.want, tc.by)
		}
	}
}
