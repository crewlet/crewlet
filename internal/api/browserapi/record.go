package browserapi

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/plainjson"
)

// StreamType is the stream's media type: no browser renders it, so served
// under it the screen is never a document on the session's origin.
const StreamType = "application/vnd.crewlet.browser-stream"

// StreamVersion is the records' shape, which `hello` carries.
const StreamVersion = 1

// MaxStreamHeadBytes bounds a record's head: the largest view the hub can
// hold, a state at [browser.MaxStateBytes] whose every byte re-encodes as
// three (an invalid byte decodes as U+FFFD, and nothing is HTML-escaped),
// with room for its watchers, its fields and a select's
// browser.MaxSelectOptions options, each two bytes written as fifty-seven,
// under 30 KB. Six times over, as an escaping encoder would write `<`, would
// pass it.
const MaxStreamHeadBytes = 3*browser.MaxStateBytes + 64<<10

// Keepalive is how long the stream stays quiet before it writes a
// `keepalive`: the assistant's stream's interval, since the same proxies stand
// in front of both.
const Keepalive = time.Duration(wire.KeepaliveSeconds) * time.Second

// StreamKind is what a record is.
type StreamKind string

// The records a stream writes, `hello` first and `end` last.
const (
	KindHello     StreamKind = "hello"
	KindFrame     StreamKind = "frame"
	KindView      StreamKind = "view"
	KindKeepalive StreamKind = "keepalive"
	KindEnd       StreamKind = "end"
)

// StreamKinds is every record a stream writes.
func StreamKinds() []StreamKind {
	return []StreamKind{KindHello, KindFrame, KindView, KindKeepalive, KindEnd}
}

// Valid reports whether k is a record this build writes.
func (k StreamKind) Valid() bool { return slices.Contains(StreamKinds(), k) }

// StreamEnds is every reason an `end` record gives: the watch's ends but the
// two its reader sees no record of, `closed` (it left) and `too_slow` (it
// stopped reading).
func StreamEnds() []types.WatchEnd {
	return []types.WatchEnd{types.WatchNotRunning, types.WatchNoBrowser, types.WatchRefused,
		types.WatchDraining, types.WatchFailed, types.WatchSuperseded}
}

// head is what every record's head says: its kind, and how many payload bytes
// follow it.
type head struct {
	Kind  StreamKind `json:"kind"`
	Bytes int        `json:"bytes"`
}

// helloHead opens every stream: the records' shape, the watch session both
// its audit records name, the job, and the largest payload a frame carries.
type helloHead struct {
	head
	V             int       `json:"v"`
	Session       uuid.UUID `json:"session"`
	TurnID        string    `json:"turn_id"`
	LaunchID      uuid.UUID `json:"launch_id"`
	MaxFrameBytes int       `json:"max_frame_bytes"`
}

// frameHead is a frame's metadata, nested under its kind: a frame's own
// `bytes` is its JPEG's, the record's the payload's.
type frameHead struct {
	head
	Frame browser.FrameMeta `json:"frame"`
}

// viewHead is the browser's state as the person watching is shown it.
type viewHead struct {
	head
	View *screen.StreamView `json:"view"`
}

// endHead closes a stream: why ([StreamEnds]), and for an end a request before
// the stream is refused for, that refusal as its envelope and its HTTP status
// beside it, so a refusal during the stream reads as the same refusal before
// it: the record's 409s, and a credential's 401 or a decision's 403.
type endHead struct {
	head
	Reason  types.WatchEnd `json:"reason"`
	Refusal map[string]any `json:"refusal,omitempty"`
	//wiregate:absent-is-zero sent only beside refusal, as the status it is answered with
	RefusalStatus int `json:"refusal_status,omitempty"`
}

// errHeadTooLarge is a head past [MaxStreamHeadBytes]: a view the hub cannot
// hold, so a defect, never the reader's doing.
var errHeadTooLarge = errors.New("browserapi: a record's head is past its bound")

// writeRecord writes one record in one Write: the head's length as four
// bytes, big-endian, the head as plainjson writes it, then the payload. A
// head past its bound writes nothing.
func writeRecord(w io.Writer, h any, payload []byte) error {
	text, err := plainjson.Marshal(h, "")
	if err != nil {
		return fmt.Errorf("browserapi: encode a record's head: %w", err)
	}
	if len(text) > MaxStreamHeadBytes {
		return fmt.Errorf("%w: %d bytes, past %d", errHeadTooLarge, len(text), MaxStreamHeadBytes)
	}
	record := make([]byte, 0, 4+len(text)+len(payload))
	record = binary.BigEndian.AppendUint32(record, uint32(len(text)))
	record = append(append(record, text...), payload...)
	_, err = w.Write(record)
	return err
}

// Record is one record as [ReadRecord] reads it: its kind, its head as
// written, whose fields are its kind's (the package doc's "The records"), and
// its payload.
type Record struct {
	Kind    StreamKind
	Head    json.RawMessage
	Payload []byte
}

// ReadRecord reads one record of a stream: the codec's reading half, so a
// suite and the e2e case read a stream as its client does. io.EOF is a stream
// that ended between records; anything cut inside one, a head past its bound
// or of a kind this build does not write, or a payload past a frame's bound,
// is an error.
func ReadRecord(r io.Reader) (Record, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return Record{}, fmt.Errorf("browserapi: a record's length was cut: %w", err)
		}
		return Record{}, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > MaxStreamHeadBytes {
		return Record{}, fmt.Errorf("browserapi: a record's head is %d bytes, past %d", n, MaxStreamHeadBytes)
	}
	text := make([]byte, n)
	if _, err := io.ReadFull(r, text); err != nil {
		return Record{}, fmt.Errorf("browserapi: a record's head was cut: %w", noEOF(err))
	}
	var h head
	if err := json.Unmarshal(text, &h); err != nil {
		return Record{}, fmt.Errorf("browserapi: a record's head is no JSON object: %w", err)
	}
	switch {
	case !h.Kind.Valid():
		return Record{}, fmt.Errorf("browserapi: a record of kind %q, which this build does not write", h.Kind)
	case h.Bytes < 0 || h.Bytes > browser.MaxFrameBytes:
		return Record{}, fmt.Errorf("browserapi: a %s record says %d payload bytes, outside 0 to %d", h.Kind,
			h.Bytes, browser.MaxFrameBytes)
	}
	payload := make([]byte, h.Bytes)
	if _, err := io.ReadFull(r, payload); err != nil {
		return Record{}, fmt.Errorf("browserapi: a %s record's payload was cut: %w", h.Kind, noEOF(err))
	}
	return Record{Kind: h.Kind, Head: text, Payload: payload}, nil
}

// noEOF is err with a stream that ended inside a record said as the cut it is.
func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
