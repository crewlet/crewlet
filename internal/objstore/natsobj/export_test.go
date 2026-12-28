package natsobj

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
)

// WalkAhead is [walkAhead], for the case that stages a listing past what one
// pull holds.
const WalkAhead = walkAhead

// ListedName is [listedName], for a case that gives a listing's pull across a
// link room for so many names.
const ListedName = listedName

// ReadAhead, PullHeartbeat, QuietWait and FirstPullRemakes are [readAhead],
// [pullHeartbeat], [quietWait] and [jsapi.FirstPullRemakes], for the cases
// that hold a read's waits to the floor and to the pulls it can lose.
const (
	ReadAhead        = readAhead
	PullHeartbeat    = pullHeartbeat
	QuietWait        = quietWait
	FirstPullRemakes = jsapi.FirstPullRemakes
)

// SwapStream has b make its consumers through what wrap makes of the bucket's
// stream, so a case can stand where the broker makes them.
func SwapStream(t testing.TB, b *Backend, wrap func(jetstream.Stream) jetstream.Stream) {
	t.Helper()
	stream, err := b.js.Stream(t.Context(), Stream)
	if err != nil {
		t.Fatal(err)
	}
	b.readers = wrap(stream)
}

// SwapClient puts what wrap makes of b's client between b and the broker, so a
// case can state who leads the stream.
func SwapClient(b *Backend, wrap func(jetstream.JetStream) jetstream.JetStream) { b.js = wrap(b.js) }

// SwapLeader has b ask the stream's leader through what wrap makes of b's client,
// so a case can stand between the two, or state what the leader answers.
func SwapLeader(t testing.TB, b *Backend, wrap func(jetstream.JetStream) jetstream.JetStream) {
	t.Helper()
	leader, err := jsapi.NewLeader(wrap(b.js), Stream)
	if err != nil {
		t.Fatal(err)
	}
	b.leader = leader
}

// SetExpiry sets how long one of b's pulls across a link is served.
func SetExpiry(b *Backend, d time.Duration) { b.expiry = d }

// LeftOutMost is [leftOutMost].
const LeftOutMost = leftOutMost

// OpenAt is [Open] at timing, so a case that exhausts a lookup's ceiling on
// purpose spends a fraction of a second rather than the production thirty.
func OpenAt(ctx context.Context, js jetstream.JetStream, cfg Config, timing jsprovision.Timing) (*Backend, error) {
	return open(ctx, js, cfg, timing)
}

// MemberWindow, MessageCrossing, LinkHeartbeat and PurgeWait are
// [memberWindow], [messageCrossing], [linkHeartbeat] and [purgeWait], for the
// cases that count what a connection's puts hold out, hold a read across a
// link to its heartbeat, and time what a clean-up may add.
const (
	MemberWindow    = memberWindow
	MessageCrossing = messageCrossing
	LinkHeartbeat   = linkHeartbeat
	PurgeWait       = purgeWait
)

// PieceTake is what a put's message of dataBytes takes of b's window
// ([Backend.pieceTake]), and PieceBound what a download's pull of a piece of
// want bytes does ([pieceBound]).
func PieceTake(b *Backend, dataBytes int) int { return b.pieceTake(dataBytes) }
func PieceBound(want int) int                 { return pieceBound(want) }

// SetWindow gives b's transfers w in place of the window Open chose, so a
// case can make them wait their turn.
func SetWindow(b *Backend, w *jsapi.Window) { b.window = w }

// OwnTerm is how long a read's consumer is waited for before b asks for another.
func OwnTerm(b *Backend) time.Duration { return b.timing.OwnTerm }

// HeldCap is how long b's transfers across a metered link may hear nothing
// while it moves ([Backend.heldCap]).
func HeldCap(b *Backend) time.Duration { return b.heldCap() }

// CaughtUp is a piece read's question to the stream's leader of what follows
// after on filter ([reading.caughtUp]), as b's gets and walks ask it.
func CaughtUp(ctx context.Context, b *Backend, filter string, after uint64) (bool, error) {
	r := &reading{b: b, filter: filter, leader: b.leaderFor(filter), through: everything}
	return r.caughtUp(ctx, after)
}

// SetStall shortens how long b's puts wait for an acknowledgement before they
// end as stalled, so a case sees a stall without waiting [objstore.Stall].
func SetStall(b *Backend, d time.Duration) { b.stall = d }

// SetBeginPace gives b's listings d a mebibyte of bucket to begin, so a case
// can give a bucket of a few bytes the beginning a large one is given.
func SetBeginPace(b *Backend, d time.Duration) { b.beginPace = d }

// SetWriteTerm sets the term each metadata write of b is asked at, which a
// listing's beginning starts from ([Backend.listBegin]).
func SetWriteTerm(b *Backend, d time.Duration) { b.timing.AskTerm = d }

// ListBegin is how long a listing of a bucket of bytes is given to begin
// ([Backend.listBegin]).
func ListBegin(b *Backend, bytes uint64) time.Duration { return b.listBegin(bytes) }

// LeaderTerm is how long one of b's leader message reads of what filter names
// is given before it is asked again ([Backend.leaderFor]).
func LeaderTerm(b *Backend, filter string) time.Duration { return b.leaderFor(filter).Term() }

// MetaSubject and PieceSubject are [metaSubject] and [pieceSubject].
func MetaSubject(name string) string  { return metaSubject(name) }
func PieceSubject(nuid string) string { return pieceSubject(nuid) }

// ObjectHeader is [objectHeader], and NameToken [nameToken].
const ObjectHeader = objectHeader

func NameToken(name string) string { return nameToken(name) }

// NamedPiece is a piece of a put of the object name, on the pieces nuid,
// carrying data ([objectHeader]).
func NamedPiece(name, nuid string, data []byte) *nats.Msg {
	return &nats.Msg{Subject: pieceSubject(nuid), Data: data,
		Header: nats.Header{objectHeader: []string{nameToken(name)}}}
}

// PendingOf is the upload of the pieces nuid as a sweep that listed them asks
// after it ([Backend.pendingOf]).
func PendingOf(ctx context.Context, b *Backend, nuid string) (objstore.Pending, bool, error) {
	first, err := b.leaderFor(pieceSubject(nuid)).First(ctx, pieceSubject(nuid))
	if err != nil {
		return objstore.Pending{}, false, err
	}
	return b.pendingOf(ctx, nuid, first)
}

// BuffersOf is b's budget of put buffers, and PutBuffersBytes its size, for
// the case that holds it whole.
func BuffersOf(b *Backend) *objstore.Buffers { return b.buffers }

const PutBuffersBytes = putBuffersBytes

// ServedBufferBytes is [servedBufferBytes], the served reads' part of
// [BufferBytes], and ServedPlainBytes what it counts for reads sent plain.
const (
	ServedBufferBytes = servedBufferBytes
	ServedPlainBytes  = objstore.ServedReads * servedGetHeldBytes
)

// LeftOut settles subjects a listing was not handed ([Backend.leftOut]),
// calling visited for each it hands on.
func LeftOut(ctx context.Context, b *Backend, left []string, since uint64, visited func()) error {
	_, err := b.leftOut(ctx, left, since, func(*jetstream.ObjectInfo) error { visited(); return nil })
	return err
}
