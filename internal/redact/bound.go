package redact

import (
	"sync"
	"unsafe"
)

// StreamHeldBytes is the most a [Stream] holds while it writes: its stages'
// windows as text and as entries ([streamBound]), and for a moment the keys'
// stage's buffer it outgrows beside the new one ([keysBytes]). Derived from
// the code, as TestAStreamHoldsNoMoreThanItsStagesWindows holds every stream
// to it, so a caller counting a stream's memory follows the table as it
// grows. A parked stream holds less ([Stream.Retained]).
func StreamHeldBytes() int {
	text, entries := streamBound()
	return text + entries + keysBytes
}

// StreamTextBytes is the most text a [Stream]'s stages hold between two
// writes ([streamBound]).
func StreamTextBytes() int {
	text, _ := streamBound()
	return text
}

// streamWindow is the most a rule's stage holds of its input between two
// writes: [stageReach] behind where it resumes, less than [stageStep] past it,
// and the piece handed last, [pieceBytes] and a marker past it at most.
var streamWindow = sync.OnceValue(func() int { return stageReach + stageStep + pieceBytes + longestMarker() })

// longestMarker is the longest marker a rule writes ([ruleMarkers]), read
// from the table so that a rule added with a longer one moves the figure: a
// DigitalOcean token's, a byte longer than an AWS secret's.
func longestMarker() int {
	n := 0
	for _, m := range ruleMarkers() {
		n = max(n, len(m))
	}
	return n
}

// streamBound is the most a [Stream]'s stages hold between two writes, as text
// and as entries (values, edits, claims, blocks), derived from the code: the
// piece carried short of the next offset ([pipeline.feed]), under
// [pieceBytes]; every rule's stage, claims stage and reader holds
// [streamWindow]; the keys' stage holds what lies behind where it reads (four
// blocks' reach) and a step past it, and while it waits on claims the text
// every claims stage holds past its resume. An edit stands for a marker,
// fifteen bytes of input at least, at its 40 bytes; a value, six bytes, at 16,
// as many again while trimmed; a claim ([claimsBound]); the early windows,
// [earlyWindows] at 32 in each of two lists and at 16 in the list of what was
// written at each; and the room for the edits the claims stages hand on
// ([handedEdits]).
func streamBound() (text, entries int) {
	table := len(rules())
	tracking := claimSources()
	keys := keysBytes
	lag := (table - 1 + 1) * (stageStep + pieceBytes + longestMarker())
	text = (table+tracking)*streamWindow() + keys + lag + pieceBytes
	edit := editBytes()
	_, claims := claimsBound()
	entries = tracking*streamWindow()*edit/15 + 2*2*16*((stageReach+8)/6+1) + claims + 2*32*earlyWindows + 16*earlyWindows +
		edit*handedEdits()
	return text, entries
}

// claimsMost is the most bytes of claims the keys' stage holds
// ([keyStage.admit]), and claimsCap what it reads, which a test lowers.
func claimsMost() int {
	most, _ := claimsBound()
	return most
}

var claimsCap = claimsMost()

// claimsBound is the most bytes of claims the keys' stage holds, and what its
// index takes holding them ([claimsIndexBytes]). Its claims lie in what it
// holds of the text, keysBytes and the hold ([keyStage.in], whose bound
// refuses more), and at most [MaxReach] before it: a word reaching past the
// floor keeps its source's claims after it ([claimSource.release]), and a
// word reaches no further past its key. Over those bytes, at the most a word
// with its seams for every six, a gutter's byte beside `pwd:` and a break,
// the costliest claim per byte (a bare word takes five, a token twenty, a
// key's run a line of eight and its break, a word holding its whole the lines
// of a second piece), and each source's token begun before them.
func claimsBound() (most, bytes int) {
	held := keysBytes + holdBytes() + MaxReach
	most = held/6*(wordBytes+sideBytes(sideSeams)) + claimSources()*tokenBytes
	return most, claimsIndexBytes(most)
}

// claimsIndexBytes is what the index takes holding most bytes of claims
// ([claimList]): an entry of reach for every [reachEvery] claims of a token's
// bytes, two chunks of each of a source's seven queues, and the queues'
// lists, three pointers a chunk at most while one grows.
func claimsIndexBytes(most int) int {
	reach := most / tokenBytes / reachEvery * sizeOf[[2]int32]()
	chunks := 3*sizeOf[[claimsChunk][2]int32]() + sizeOf[[claimsChunk]claimWord[int32]]() + sizeOf[[claimsChunk]claimSeams]() +
		sizeOf[[claimsChunk]claimWhole[int32]]() + sizeOf[[claimsChunk][3]int]()
	queues := most + reach + 2*claimSources()*chunks
	return queues + queues*3*8/(claimsChunk*tokenBytes)
}

// claimSources is how many sources hand the keys' stage claims
// ([newPipeline]): every rule's stage but the password's, a reader for each
// rule with a value but the password's, and the password's reader.
func claimSources() int {
	n := len(rules())
	for _, r := range rules() {
		if r.value != nil && r.keyed != passwordRule() {
			n++
		}
	}
	return n
}

// indexSpan is how far the keys' stage lets go past its index's origin
// before it moves it ([keyStage.rebase]): a GiB, so a place it holds lies
// within that and the claims' lag of it, far inside int32.
const indexSpan = 1 << 30

// handedEdits is the most edits the claims stages keep room for, which they
// share ([ruleStage.hand]): those in a piece and a marker of output, each a
// marker, at append's growth past 256 (a quarter and 192), rounded up to a
// page of edits.
func handedEdits() int {
	shortest := len(keyMarker)
	for _, m := range ruleMarkers() {
		shortest = min(shortest, len(m))
	}
	n := (pieceBytes+longestMarker())/shortest + 2
	return n + n/4 + 192 + 8192/editBytes()
}

// editBytes is the bytes an [edit] takes, its five ints: 40 on a 64-bit build.
func editBytes() int { return sizeOf[edit]() }

// sizeOf is the bytes a T takes.
func sizeOf[T any]() int {
	var v T
	return int(unsafe.Sizeof(v))
}

// capBytes is the bytes s's backing array takes, at its capacity.
func capBytes[S ~[]E, E any](s S) int { return cap(s) * sizeOf[E]() }
