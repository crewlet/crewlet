package companyexport

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// PartBytes is the most one part of an archive holds: an object the store's
// slowest accepted pace (objstore.MiBPace) moves well inside the twelve hours a
// record may take to name it (objstore.RecordWithin), as Gitlet's layer parts.
const PartBytes = 1 << 30

// MaxBytes is the largest archive: every part a record may name, full.
const MaxBytes = int64(coord.MaxCompanyExportParts) * PartBytes

// ErrTooLarge is an archive past [MaxBytes].
var ErrTooLarge = errors.New("companyexport: the archive is larger than an export may be")

// ErrNoRoom is a part that would take the store past [RoomShare] of its byte
// reservation, where it holds one.
var ErrNoRoom = errors.New("companyexport: the object store has no room for the archive")

// ErrStalePart is a part whose key was minted longer than
// objstore.RecordWithin before a record would name it (ADR-0206).
var ErrStalePart = errors.New("companyexport: a part's key is too old to be named")

// RoomShare is the most of a reserved store (the default `nats` bucket) the
// company's objects may take with an export's parts in: four fifths, the
// line objects_bucket_near_ceiling raises at, so an export never fills the
// bucket every upload and every seat's session needs.
const RoomShare = 4.0 / 5

// room is how many more bytes a reserved store takes before its objects pass
// [RoomShare] of its reservation, read as a part begins: its use then holds
// every part this export stored before, and the part's own bytes are counted
// as they stream ([bounded]). A store with no reservation (S3) has room.
func room(ctx context.Context, store *objstore.Store) (int64, error) {
	u, reserved, err := store.Usage(ctx)
	switch {
	case err != nil:
		return 0, err
	case !reserved || u.MaxBytes <= 0:
		return math.MaxInt64, nil
	}
	return int64(RoomShare*float64(u.MaxBytes)) - u.Bytes, nil
}

// putParts reads r to its end into parts of at most limit bytes, each under a
// key minted just before it moves, handing each to stored as it lands. More
// than max parts is [ErrTooLarge].
func putParts(ctx context.Context, store *objstore.Store, r io.Reader, limit int64, maxParts int,
	stored func(objstore.Object) error) error {

	in := bufio.NewReader(r)
	for n := 0; ; n++ {
		if _, err := in.Peek(1); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if n == maxParts {
			return ErrTooLarge
		}
		left, err := room(ctx, store)
		if err != nil {
			return err
		}
		part, err := store.PutMinted(ctx, store.Mint(), &bounded{r: in, left: limit, room: left}, limit,
			objstore.PutMeta{ContentType: "application/octet-stream"})
		if err != nil {
			return fmt.Errorf("companyexport: store part %d: %w", n+1, err)
		}
		if err := stored(part); err != nil {
			return err
		}
	}
}

// bounded reads at most left bytes of r, then ends with io.EOF itself, which
// is what the store takes for the end of an object. A byte past room fails
// the part with [ErrNoRoom] instead, and the store keeps nothing of it.
type bounded struct {
	r          io.Reader
	left, room int64
}

func (b *bounded) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	if b.room -= int64(n); b.room < 0 {
		return 0, ErrNoRoom
	}
	return n, err
}

// concat reads the parts in order, each checked against its digest.
func concat(ctx context.Context, store *objstore.Store, parts []objstore.Object) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		for _, p := range parts {
			rc, err := store.Open(ctx, p)
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			_, err = io.Copy(pw, rc)
			_ = rc.Close()
			if err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		_ = pw.Close()
	}()
	return pr
}
