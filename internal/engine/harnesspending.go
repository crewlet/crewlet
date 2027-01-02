package engine

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/keylock"
	"github.com/crewlet/crewlet/internal/maintenance"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A CAPTURE NO NODE APPLIED WAITS in the coordination store, sealed, until one
// does (ADR-0211): filed by the take that could not apply it
// ([harnessPending.file]) and applied, a seat and harness's oldest first, by
// whichever node next launches or takes from the seat, by the maintenance sweep
// ([harnessPending.sweep]), or by any node's own turn (harnessorphans.go).
// NOTHING EXCLUDES TWO DRAINS: each applies an entry under its take's own
// operation, so the second collapses onto the first.

const (
	// harnessPendingWrite bounds one write of a drain on the executor log: what
	// the estate router gives a write on one node (internal/estate's
	// writeAttempt). A leaf too slow to send a wide capture in it leaves it to
	// the sweep, whose node holds the estate and sends it nowhere.
	harnessPendingWrite = 60 * time.Second

	// harnessPendingWait bounds the drain a launch or a take waits for, one such
	// write: a person waits on a launch. What it leaves waits for the next.
	harnessPendingWait = harnessPendingWrite

	// harnessPendingSweep bounds the maintenance sweep's drain of every seat's.
	// No launch waits on it, so it has room to copy a database of the most a set
	// holds (128 MiB) at a megabyte a second and to drain other seats beside it.
	harnessPendingSweep = 5 * time.Minute

	// harnessPendingAsk bounds the coordination store's answer to a listing, and
	// to a filing beside the time its bytes take ([harnessPendingFiling]).
	harnessPendingAsk = 15 * time.Second

	// harnessPendingRekey is the age past which a drain copies a waiting
	// database to a fresh key before it applies the entry. A row may name a key
	// only within [objstore.RecordWithin] of its minting, which the writer judges
	// again by its own clock, and two clocks differ by twice the assumed skew.
	harnessPendingRekey = objstore.RecordWithin - 2*objstore.AssumedClockSkew

	// harnessPendingUnread is how long a record that does not read is kept: the
	// day its alarm has to be seen in.
	harnessPendingUnread = statelog.HarnessMemoryAlarmAge

	// The bound on what the company's captures store together: a day of every
	// agent seat's every turn writing memory, 32 captures of 84 KiB (Claude
	// Code's full index and a 4 KB note, sealed), never under what eight seats at
	// their own bound hold. A RECORD UNDER THE QUEUE'S OWN CEILING at the most: a
	// broker of several members counts a rewritten record before it lets the old
	// one go, and [harnessPending.freshKeys] rewrites one.
	harnessPendingSeatShare = 32 * 84 << 10
	harnessPendingLeast     = 64 << 20
	harnessPendingMost      = coord.HarnessPendingMaxBytes - coord.MaxHarnessPendingBytes
)

// harnessPendingBound is the bound of a company of seats agent seats.
func harnessPendingBound(seats int) int64 {
	return min(max(int64(seats)*harnessPendingSeatShare, harnessPendingLeast), harnessPendingMost)
}

// harnessPendingFiling is what a take keeps of its own time to file c, which it
// could not apply: the store's answers and c's sealed bytes at the pace the
// slowest link is allowed. No more than half of what a take has
// (internal/sandbox's memoryTakeWait), at the widest record.
func harnessPendingFiling(c sandbox.MemoryCapture) time.Duration {
	size := int64(coord.MaxHarnessPendingHeadBytes)
	for _, f := range c.Changes {
		if f.Captured != nil {
			size += int64(base64.StdEncoding.EncodedLen(len(*f.Captured)))
		}
	}
	size = min(size, coord.MaxHarnessPendingBytes)
	return harnessPendingAsk + time.Duration(size*int64(objstore.MiBPace)/objstore.MiB)
}

// harnessPendingSettles is the run's row a drain settles
// ([sandbox.PendingStore]).
type harnessPendingSettles interface {
	Get(ctx context.Context, turnID string) (sandbox.PendingRun, bool, error)
	SettleMemoryTake(ctx context.Context, turnID, opID string,
		settle func(executorkeep.LeftOuts) executorkeep.LeftOuts) (bool, error)
}

// harnessPending files the captures that wait and applies them.
type harnessPending struct {
	store  coord.HarnessPendings
	runs   harnessPendingSettles
	cipher func() secrets.Cipher
	writes harnessMemoryWrites

	// seats is how many agent seats the company runs, which its bound follows
	// ([harnessPendingBound]).
	seats func() int

	// filing is held from the measure of what waits to the write beside it, so
	// two takes of one node never both pass a bound one of them fills. Takes of
	// two nodes can, by a record each, which the bounds have room for.
	filing *keylock.Lock[struct{}]

	// swept is when each set was last come to by a sweep.
	swept *harnessSweepTurn

	// nodes is what every other live node says it can open, by node id, nil for
	// one that does not say ([Engine.liveHarnessReads]).
	nodes func(ctx context.Context) (map[string]*coord.HarnessReads, error)

	// orphans is which captures no live node opens, as this node's turns find,
	// and turned when each set was last come to by one of them.
	orphans *harnessOrphans
	turned  *harnessSweepTurn
}

// pendingBody is an entry's body: the capture as its take handed it to be
// applied. Its paths and digests are readable, as the entry's head states its
// databases', and so is the start of each entry a file was merged from
// ([executorkeep.EntryDigest]); every content is sealed.
type pendingBody struct {
	Provenance executorkeep.TurnProvenance `json:"provenance"`
	MintedAt   time.Time                   `json:"minted_at"`
	LeftOut    executorkeep.LeftOuts       `json:"left_out,omitzero"`
	Changes    []pendingChange             `json:"changes"`

	// Beside is written though empty: nil and empty differ
	// ([executordomain.HarnessTurn]).
	Beside map[string]string `json:"beside"`

	// Together came with version 2 ([coord.HarnessPendingVersion]): a build that
	// did not read it would keep the capture's files without their stores.
	Together []executorkeep.Together `json:"together,omitempty"`

	// SetAt is the log position the job's launch read the set as of. Under no version of
	// its own either: without it, each delete by a person reads as one the job did not know of.
	SetAt int64 `json:"set_at,omitempty"`

	// Open is the path of each text kept beside the set that the job's launch handed it.
	// Under no version either: without it, one is a note the job never had.
	Open []string `json:"open,omitempty"`

	// Job is the word of a job that saved while it ran on the texts beside the set.
	// UNDER NO VERSION OF ITS OWN: a build that does not read it applies the same
	// files, and leaves the job's saved copies to age out.
	Job *pendingJob `json:"job,omitempty"`
}

// pendingJob is [sandbox.MemoryJob] of a final take.
type pendingJob struct {
	Cut    bool                            `json:"cut,omitempty"`
	Handed map[string]sandbox.MemoryHanded `json:"handed,omitempty"`

	Deleted map[string]int64 `json:"deleted,omitempty"`

	Past  []executordomain.HarnessUnmergedText `json:"past,omitempty"`
	Shown []executordomain.HarnessUnmergedText `json:"shown,omitempty"`
}

// pendingChange is one change of it, File's content sealed apart.
type pendingChange struct {
	File   executorkeep.FileChange `json:"file"`
	Sealed *string                 `json:"sealed,omitempty"`
}

// pendingAAD binds a sealed content to its entry's whole key and its path,
// last, since a path may hold a slash.
func pendingAAD(id coord.HarnessPendingID, path string) string {
	return "harness-pending/" + coord.HarnessPendingKey(id) + "/" + path
}

// sealPending is c as an entry under id holds it, each store among its changes
// already in its object.
func sealPending(cipher secrets.Cipher, id coord.HarnessPendingID, c sandbox.MemoryCapture) (
	coord.HarnessPending, error) {

	if cipher == nil {
		return coord.HarnessPending{}, secrets.ErrNoKeyring
	}
	body := pendingBody{Provenance: c.Provenance, MintedAt: c.MintedAt, LeftOut: c.LeftOut, Beside: c.Beside,
		Together: c.Together, SetAt: c.SetAt, Open: c.Open, Changes: make([]pendingChange, 0, len(c.Changes))}
	if c.Job != nil {
		body.Job = &pendingJob{Cut: c.Job.Cut, Handed: c.Job.Handed, Deleted: c.Job.Deleted,
			Past: unmergedTexts(c.Job.Past), Shown: unmergedTexts(c.Job.Shown)}
	}
	head := coord.HarnessPendingHead{ID: id, V: coord.HarnessPendingVersion, Turn: c.Provenance.Turn,
		Launch: c.Launch, Changes: len(c.Changes)}
	keyed := func(id string) {
		if !slices.Contains(head.Keys, id) {
			head.Keys = append(head.Keys, id)
		}
	}
	for _, f := range c.Changes {
		change := pendingChange{File: f}
		if f.Captured != nil {
			sealed, err := cipher.Encrypt(*f.Captured, pendingAAD(id, f.Path))
			if err != nil {
				return coord.HarnessPending{}, fmt.Errorf("engine: seal %q to wait: %w", f.Path, err)
			}
			change.File.Captured, change.Sealed = nil, &sealed
			if id, ok := secrets.EnvelopeKeyID(sealed); ok {
				keyed(id)
			}
		}
		if f.Object != nil {
			keyed(f.Object.ContentKey)
		}
		if f.Binary {
			database := coord.HarnessPendingDatabase{Path: f.Path, Removed: f.Object == nil}
			if f.Object != nil {
				database.Digest, database.Size, database.Object = f.Digest, f.Size, f.Object.Object.Key
			}
			head.Databases = append(head.Databases, database)
		}
		body.Changes = append(body.Changes, change)
	}
	slices.Sort(head.Keys)
	raw, err := json.Marshal(body)
	if err != nil {
		return coord.HarnessPending{}, fmt.Errorf("engine: encode a capture to wait: %w", err)
	}
	return coord.HarnessPending{HarnessPendingHead: head, Body: raw}, nil
}

// openPending is the capture p holds.
func openPending(cipher secrets.Cipher, p coord.HarnessPending) (sandbox.MemoryCapture, error) {
	if cipher == nil {
		return sandbox.MemoryCapture{}, secrets.ErrNoKeyring
	}
	var body pendingBody
	if err := json.Unmarshal(p.Body, &body); err != nil {
		return sandbox.MemoryCapture{}, fmt.Errorf("%w: %w", errPendingUnreadable, err)
	}
	c := sandbox.MemoryCapture{Handle: p.ID.Handle, Harness: p.ID.Harness, Provenance: body.Provenance,
		LeftOut: body.LeftOut, Beside: body.Beside, Together: body.Together, SetAt: body.SetAt, Open: body.Open, Launch: p.Launch,
		State: executorkeep.TakeFinal, MintedAt: body.MintedAt, Changes: make([]executorkeep.FileChange, 0, len(body.Changes))}
	if j := body.Job; j != nil {
		c.Job = &sandbox.MemoryJob{Cut: j.Cut, Handed: j.Handed, Deleted: j.Deleted, Past: memoryTexts(j.Past),
			Shown: memoryTexts(j.Shown)}
	}
	for _, change := range body.Changes {
		f := change.File
		if change.Sealed != nil {
			plain, err := cipher.Decrypt(*change.Sealed, pendingAAD(p.ID, f.Path))
			if err != nil {
				// DAMAGE, NOT A KEY THIS NODE LACKS: [harnessPending.open] asked
				// the ring for every key first, so no node opens it.
				return sandbox.MemoryCapture{}, fmt.Errorf("%w: %q: %w", errPendingUnreadable, f.Path, err)
			}
			f.Captured = &plain
		}
		c.Changes = append(c.Changes, f)
	}
	return c, nil
}

// errPendingUnreadable is an entry this build's version names and no node
// reads.
var errPendingUnreadable = errors.New("engine: the waiting harness memory does not open")

// errPendingNotHere is an entry another node may read though this one cannot: a
// newer build's, or one sealed under a key this node's ring does not hold yet.
var errPendingNotHere = errors.New("engine: this node does not read the waiting harness memory")

// errPendingRefused is a capture that may not wait: a bound is reached or
// unknown.
var errPendingRefused = errors.New("engine: the capture may not wait")

// kept reports whether a capture could wait at all: where the company keeps no
// queue a take has none of its time to set aside for one. A store that does not
// say may keep one.
func (p harnessPending) kept(ctx context.Context) bool {
	asking, cancel := context.WithTimeout(ctx, harnessPendingAsk)
	defer cancel()
	kept, err := p.store.KeepsHarnessPending(asking)
	return kept || err != nil
}

// file files c to wait under opID, or says why it may not: [pendingFull] for want
// of room. THE NEWEST IS REFUSED at every bound, and an older one dropped only
// where no live node opens it ([harnessPending.makeRoom]): what waits is applied in the
// order it was taken, the later capture's word last.
func (p harnessPending) file(ctx context.Context, opID string, c sandbox.MemoryCapture) error {
	leave, err := p.filing.Take(ctx, struct{}{})
	if err != nil {
		return fmt.Errorf("%w: this node's other takes were still filing: %w", errPendingRefused, err)
	}
	defer leave()
	heads, err := p.waiting(ctx, c.Handle, c.Harness)
	if err != nil {
		return err
	}
	id := coord.HarnessPendingID{Handle: c.Handle, Harness: c.Harness, OpID: opID,
		TakenAt: p.writes.now().UTC().Truncate(time.Millisecond)}
	stored := 0
	for _, h := range heads {
		if h.ID.OpID == opID {
			return nil // a read of the same box filed it before
		}
		stored += h.Bytes
		// PAST THE NEWEST THAT WAITS, so no node's clock puts a later capture
		// ahead of it.
		if !id.TakenAt.After(h.ID.TakenAt) {
			id.TakenAt = h.ID.TakenAt.Add(time.Millisecond)
		}
	}
	entry, err := sealPending(p.cipher(), id, c)
	if err != nil {
		return err
	}
	head, err := coord.EncodeHarnessPending(entry)
	if err != nil {
		return err
	}
	held, err := p.store.HarnessPendingBytes(ctx)
	if err != nil {
		return fmt.Errorf("%w: how much waits could not be read: %w", errPendingRefused, err)
	}
	// THE SEAT'S BOUND IS ON BODIES, all a head states of what already waits
	// ([coord.HarnessPendingHead.Bytes]); the company's counts heads too.
	full := &pendingFull{captures: len(heads) + 1 - coord.MaxHarnessPendingCaptures,
		seat:    stored + len(entry.Body) - coord.MaxHarnessPendingSeatBytes,
		company: held + int64(len(head)+len(entry.Body)) - harnessPendingBound(p.seats())}
	if !full.freed(nil) {
		return full
	}
	_, err = p.store.CreateHarnessPending(ctx, entry)
	if err != nil && !errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		// IT MAY HAVE BEEN FILED: asked again under the same id, a filed one
		// answers that it was.
		_, err = p.store.CreateHarnessPending(ctx, entry)
	}
	if errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		return fmt.Errorf("%w: %w", errPendingRefused, err)
	}
	return err
}

// pendingFull refuses a capture for want of room: how much too much it would be,
// at each bound, nought or less where that one has room. BOTH ARE JUDGED, though
// one alone refuses it, so what is ended for room makes it at both
// ([harnessPending.mayEnd]).
type pendingFull struct {
	captures, seat int
	company        int64
}

// freed reports whether the capture has room once those of gone are, each of which
// frees at least its body.
func (f *pendingFull) freed(gone []coord.HarnessPendingHead) bool {
	bytes := 0
	for _, h := range gone {
		bytes += h.Bytes
	}
	return f.captures <= len(gone) && f.seat <= bytes && f.company <= int64(bytes)
}

func (f *pendingFull) Error() string {
	return fmt.Sprintf("%v: over by %d captures and %d bytes at the seat's bounds of %d and %d, and by %d bytes at the "+
		"company's", errPendingRefused, max(f.captures, 0), max(f.seat, 0), coord.MaxHarnessPendingCaptures,
		coord.MaxHarnessPendingSeatBytes, max(f.company, 0))
}

func (*pendingFull) Unwrap() error { return errPendingRefused }

// before drains what waits ahead of a take's own capture c, within
// [harnessPendingWait], answering what still does and why c must wait behind
// it: nil where nothing is ahead. A store that does not answer may hold an
// earlier one, so c goes behind that too.
func (p harnessPending) before(ctx context.Context, c sandbox.MemoryCapture) ([]coord.HarnessPendingHead, error) {
	ctx, cancel := context.WithTimeout(ctx, harnessPendingWait)
	defer cancel()
	_, behind := p.drain(ctx, c.Handle, c.Harness)
	if behind == nil {
		return nil, nil
	}
	// ON TIME OF ITS OWN: the drain's may be what ran out.
	listing, stop := context.WithTimeout(context.WithoutCancel(ctx), harnessPendingAsk)
	defer stop()
	ahead, err := p.waiting(listing, c.Handle, c.Harness)
	if err != nil {
		return nil, err
	}
	// C'S OWN IS NOT AHEAD OF IT: an earlier read of the same box filed it. Nor is a
	// lost one, which the drain passes.
	own, lost := p.writes.OpID(c), p.lostNow(listing)
	return slices.DeleteFunc(ahead, func(h coord.HarnessPendingHead) bool {
		gone, err := lost(h)
		return h.ID.OpID == own || err == nil && gone
	}), behind
}

// waiting is the heads of handle's captures of harness, oldest first. A RECORD
// THAT DOES NOT READ IS NOT AMONG THEM: no node ever applies it, so counted it
// would hold every later capture of the seat behind it. The sweep names it
// ([harnessPending.sweep]).
func (p harnessPending) waiting(ctx context.Context, handle, harness string) ([]coord.HarnessPendingHead, error) {
	listing, err := p.store.ListHarnessPending(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("engine: list the harness memory that waits for %s: %w", handle, err)
	}
	return slices.DeleteFunc(listing.Heads, func(h coord.HarnessPendingHead) bool { return h.ID.Harness != harness }), nil
}

// pendingEnd is what became of an entry, as its run's row is told it: what the
// apply left out, or every file by name where it never will be applied. NIL
// LEFT is an end whose files this node could not name, its body unread.
type pendingEnd struct {
	left *executorkeep.LeftOuts
	// version is the entry's as it was ended at, past its head's where a
	// database was copied ([harnessPending.freshKeys]).
	version uint64
	// elsewhere is that another node ended it, and told the row.
	elsewhere bool
}

// drain applies what waits of handle's memory of harness, in the order it was
// taken, and answers the operation of each it ended. IT STOPS AT THE FIRST THAT
// CANNOT BE ENDED, answering why, EXCEPT THAT IT PASSES A LOST ONE
// ([harnessPending.lostNow]), which goes on waiting for its key: applied after a
// later one it takes nothing from it (internal/executordomain's
// TestATurnLosesNothingToAnEarlierOneAppliedAfterIt), only its own changes of what
// both changed. One that some node may still apply is waited for, so that those are
// kept. An ended one still filed, its run's row not marked yet
// ([harnessPending.settle]), holds nothing up.
func (p harnessPending) drain(ctx context.Context, handle, harness string) (ended []string, _ error) {
	heads, err := p.waiting(ctx, handle, harness)
	if err != nil {
		return nil, err
	}
	lost := p.lostNow(ctx)
	for _, h := range heads {
		if err = ctx.Err(); err != nil {
			return ended, err
		}
		end, err := p.attempt(ctx, h)
		if errors.Is(err, errPendingNotHere) {
			gone, asked := lost(h)
			if gone {
				log.WarnContext(ctx, "harness_memory_passed_over", "seat", handle, "harness", harness, "run", h.Turn,
					"taken_at", h.ID.TakenAt, "detail", err.Error())
				continue
			}
			if asked != nil { // NOT KNOWN TO BE OPENED ELSEWHERE OR NOT, so nothing ends for room on it
				err = fmt.Errorf("%s, and whether another does is not known: %w", err.Error(), asked)
			}
		}
		if err == nil {
			ended = append(ended, h.ID.OpID)
			err = p.settle(ctx, h, end)
		}
		if err != nil {
			return ended, fmt.Errorf("engine: the harness memory taken from %s at %s still waits: %w", handle,
				h.ID.TakenAt.Format(time.RFC3339), err)
		}
	}
	return ended, nil
}

// attempt applies one entry, or records that it never will be, and answers its
// end. An error is an entry that stays.
func (p harnessPending) attempt(ctx context.Context, h coord.HarnessPendingHead) (pendingEnd, error) {
	// THE READERS FIRST: until every node reads a late record neither an
	// apply nor an end can be written, and nothing below is worth its time.
	if readers := p.writes.readers(ctx, true); !readers.reads {
		return pendingEnd{}, fmt.Errorf("not every node applying the executor log reads harness memory that waited: %s",
			cmp.Or(readers.below, readers.unread))
	}
	minted, ok := statelog.OpMintedAt(h.ID.OpID)
	expired := ok && p.writes.now().Sub(minted) > statelog.MintHorizon
	const past = "it waited past the operation ledger's horizon"
	entry, c, found, err := p.open(ctx, h)
	switch {
	case errors.Is(err, errPendingUnreadable):
		return p.drop(ctx, entry.HarnessPendingHead, nil, err.Error())
	case expired && errors.Is(err, errPendingNotHere):
		return p.drop(ctx, h, nil, fmt.Sprintf("%s, and its files cannot be named: %v", past, err))
	case err != nil:
		return pendingEnd{}, err
	case !found:
		return pendingEnd{elsewhere: true}, nil
	case expired:
		return p.drop(ctx, entry.HarnessPendingHead, &c, past)
	}
	if c, err = p.freshKeys(ctx, &entry, c); err != nil {
		return pendingEnd{}, err
	}
	writing, cancel := context.WithTimeout(ctx, harnessPendingWrite)
	defer cancel()
	res, err := p.writes.apply(writing, c, entry.FiledAt)
	switch {
	case errors.Is(err, executordomain.ErrSeatRemoved):
		warnDropped(ctx, h, err.Error())
		left := leftAs(c, executorkeep.LeftUnapplied)
		return pendingEnd{left: &left, version: entry.Version}, nil
	case errors.Is(err, executordomain.ErrInvalid), errors.Is(err, queue.ErrTooLarge):
		return p.drop(ctx, entry.HarnessPendingHead, &c, err.Error())
	case err != nil:
		return pendingEnd{}, err
	}
	return pendingEnd{left: &res.LeftOut, version: entry.Version}, nil
}

// open is the entry h heads and the capture it holds, found false where another
// node ended it. [errPendingNotHere] is one a node of another build or ring may
// read, so it is said before the body is opened: a value this ring lacks the key
// of fails to open exactly as a damaged one does ([secrets.ErrDecrypt]).
func (p harnessPending) open(ctx context.Context, h coord.HarnessPendingHead) (_ coord.HarnessPending,
	_ sandbox.MemoryCapture, found bool, _ error) {

	var none sandbox.MemoryCapture
	cipher := p.cipher()
	if err := opensHere(cipher, h); err != nil {
		return coord.HarnessPending{}, none, false, err
	}
	entry, found, err := p.store.HarnessPending(ctx, h.ID)
	if err != nil || !found {
		return entry, none, false, err
	}
	// ASKED AGAIN OF WHAT WAS READ: another node may have written it since the
	// listing, under a key this one lacks ([harnessPending.freshKeys]).
	if err = opensHere(cipher, entry.HarnessPendingHead); err != nil {
		return entry, none, false, err
	}
	c, err := openPending(cipher, entry)
	return entry, c, true, err
}

// opensHere is [errPendingNotHere] where cipher's node cannot read the entry h
// heads: a newer build's, or one sealed under a key its ring does not hold.
func opensHere(cipher secrets.Cipher, h coord.HarnessPendingHead) error {
	if !h.Readable() {
		return fmt.Errorf("%w: it is of record version %d, and this build reads %d", errPendingNotHere, h.V,
			coord.HarnessPendingVersion)
	}
	if cipher == nil {
		return fmt.Errorf("%w: %w", errPendingNotHere, secrets.ErrNoKeyring)
	}
	if i := slices.IndexFunc(h.Keys, func(id string) bool { return !cipher.Holds(id) }); i >= 0 {
		return fmt.Errorf("%w: it is sealed under key %q, which this node does not hold",
			errPendingNotHere, h.Keys[i])
	}
	return nil
}

// freshKeys is c with each database whose object is past [harnessPendingRekey]
// copied to one of a key minted now, written into its entry as each is copied:
// the collector then keeps what the row will name, and one that fails costs none
// copied before it. One whose object is gone or does not open is left out as
// [executorkeep.LeftUnapplied], and the rest of c goes on without it, to be
// judged where the set is ([executordomain.HarnessTurn]'s Together).
func (p harnessPending) freshKeys(ctx context.Context, entry *coord.HarnessPending, c sandbox.MemoryCapture) (
	sandbox.MemoryCapture, error) {

	old := func(f executorkeep.FileChange) bool {
		if !f.Binary || f.Object == nil {
			return false
		}
		return p.writes.now().Sub(f.Object.Object.Key.Minted()) > harnessPendingRekey
	}
	if !slices.ContainsFunc(c.Changes, old) {
		return c, nil
	}
	objects, err := p.writes.objects()
	if err != nil {
		return c, err
	}
	left := executorkeep.LeftOuts{}
	left.Join(c.LeftOut)
	kept := make([]executorkeep.FileChange, 0, len(c.Changes))
	for i, f := range c.Changes {
		if old(f) {
			fresh, copyErr := copyStore(ctx, objects, c, f)
			switch {
			case errors.Is(copyErr, executordomain.ErrUnreadable):
				log.WarnContext(ctx, "harness_memory_database_gone", "seat", c.Handle, "path", f.Path,
					"detail", copyErr.Error())
				sandbox.LeaveOut(&left, f, executorkeep.LeftUnapplied, c.Together)
				continue
			case copyErr != nil:
				return c, fmt.Errorf("copying %q to a fresh key: %w", f.Path, copyErr)
			}
			f.Object = &fresh
			now := c
			now.LeftOut, now.Changes = left, slices.Concat(kept, []executorkeep.FileChange{f}, c.Changes[i+1:])
			if err = p.rewrite(ctx, entry, now); err != nil {
				return c, err
			}
		}
		kept = append(kept, f)
	}
	c.Changes, c.LeftOut = kept, left
	return c, nil
}

// rewrite writes c over entry, which then is what was written.
func (p harnessPending) rewrite(ctx context.Context, entry *coord.HarnessPending, c sandbox.MemoryCapture) error {
	copied, err := sealPending(p.cipher(), entry.ID, c)
	if err != nil {
		return err
	}
	copied.Version, copied.FiledAt = entry.Version, entry.FiledAt
	head, held, err := p.store.UpdateHarnessPending(ctx, copied)
	switch {
	case err != nil:
		return err
	case !held:
		return errors.New("another node changed or ended it meanwhile")
	}
	entry.HarnessPendingHead, entry.Body = head, copied.Body
	return nil
}

// copyStore copies the object of c's changed store f to one of a key minted now.
func copyStore(ctx context.Context, objects harnessObjects, c sandbox.MemoryCapture, f executorkeep.FileChange) (
	executorkeep.SealedObject, error) {

	body, err := objects.OpenHarnessStore(ctx, executordomain.HarnessFile{Handle: c.Handle, Harness: c.Harness,
		Path: f.Path, Binary: true, Size: f.Size, Digest: f.Digest, Object: f.Object.Object,
		ContentKey: f.Object.ContentKey})
	if err != nil {
		return executorkeep.SealedObject{}, err
	}
	defer func() { _ = body.Close() }()
	return objects.PutHarnessStore(ctx, c.Handle, c.Harness, f.Path, body, f.Size, f.Digest)
}

// leftAs is every file c changed named by why, and what its take left out.
func leftAs(c sandbox.MemoryCapture, why executorkeep.LeftOutReason) executorkeep.LeftOuts {
	var left executorkeep.LeftOuts
	for _, f := range c.Changes {
		sandbox.LeaveOut(&left, f, why, c.Together)
	}
	left.Join(c.LeftOut)
	return left
}

// drop records on the executor log that h never will be applied: an apply that
// changes no file and names each, or counts them where c, which did not open,
// is nil. It yields to the entry's own operation, so one that landed unseen is
// not unsaid, and one of a seat removed since is refused as that one would be.
// Where the log refuses what the capture says of itself, it is told the turn and
// the count alone: a drop refused too would hold up the seat's every later one.
func (p harnessPending) drop(ctx context.Context, h coord.HarnessPendingHead, c *sandbox.MemoryCapture,
	why string) (pendingEnd, error) {

	left := executorkeep.LeftOuts{More: h.Changes}
	provenance := executorkeep.TurnProvenance{Turn: h.Turn}
	if c != nil {
		left, provenance = leftAs(*c, executorkeep.LeftUnapplied), c.Provenance
	}
	warnDropped(ctx, h, why)
	minted, ok := statelog.OpMintedAt(h.ID.OpID)
	if !ok {
		minted = h.ID.TakenAt
	}
	at, err := rebasedAt(ctx, p.writes.rebases(), "executor-harness-dropped:"+h.ID.OpID, minted, p.writes.now())
	if err != nil {
		return pendingEnd{}, err
	}
	tell := func(provenance executorkeep.TurnProvenance, left executorkeep.LeftOuts) (executordomain.HarnessResult, error) {
		writing, cancel := context.WithTimeout(ctx, harnessPendingWrite)
		defer cancel()
		return p.writes.log.ApplyHarnessTurn(writing, executordomain.Call{By: sandboxAuthor,
			OpID: executordomain.HarnessApplyOpID(at, h.ID.Handle, h.ID.Harness, h.Turn, h.Launch,
				executorkeep.TakeDropped)},
			executordomain.HarnessTurn{Handle: h.ID.Handle, Harness: h.ID.Harness, Provenance: provenance,
				LeftOut: left, Unless: h.ID.OpID, FiledAt: h.FiledAt})
	}
	res, err := tell(provenance, left)
	if c != nil && errors.Is(err, executordomain.ErrInvalid) {
		res, err = tell(executorkeep.TurnProvenance{Turn: h.Turn}, executorkeep.LeftOuts{More: h.Changes})
	}
	switch {
	case errors.Is(err, executordomain.ErrSeatRemoved):
	case err != nil:
		return pendingEnd{}, err
	case res.Outcome == statelog.OutcomeUnknown:
		return pendingEnd{}, errors.New("the executor log did not say whether its end landed")
	case res.Yielded:
		return pendingEnd{left: &res.LeftOut, version: h.Version}, nil
	}
	if c == nil {
		return pendingEnd{version: h.Version}, nil
	}
	return pendingEnd{left: &left, version: h.Version}, nil
}

// warnDropped says that h never will be applied, and why.
func warnDropped(ctx context.Context, h coord.HarnessPendingHead, why string) {
	log.WarnContext(ctx, "harness_memory_dropped", "seat", h.ID.Handle, "harness", h.ID.Harness, "run", h.Turn,
		"files", h.Changes, "taken_at", h.ID.TakenAt, "detail", why)
}

// settle says on the run's row what became of h, then removes it. THE LOG, THE
// ROW, THEN THE ENTRY, each safe to repeat. An entry whose take has not written
// the row yet stays, ended, for the next drain: that write would put
// [executorkeep.LeftPending] back with nothing left to clear it. One whose
// operation the row names has, though it says the take was not made: the store
// kept an entry it did not answer for.
func (p harnessPending) settle(ctx context.Context, h coord.HarnessPendingHead, end pendingEnd) error {
	if end.elsewhere {
		return nil
	}
	found, marked, err := p.row(ctx, h)
	switch {
	case err != nil:
		return err
	case !marked:
		return nil
	case found:
		if _, err = p.runs.SettleMemoryTake(ctx, h.Turn, h.ID.OpID, end.settles); err != nil {
			return err
		}
	}
	_, err = p.store.PurgeHarnessPending(ctx, h.ID, end.version)
	return err
}

// row reads whether h's run still has its row, and whether its take has marked it,
// true where there is none to mark.
func (p harnessPending) row(ctx context.Context, h coord.HarnessPendingHead) (found, marked bool, _ error) {
	run, found, err := p.runs.Get(ctx, h.Turn)
	if err != nil {
		return false, false, fmt.Errorf("read the run it is of: %w", err)
	}
	return found, !found || run.LaunchID != h.Launch || run.Launch.MemoryTaken || run.MemoryLeftOut.OpID() == h.ID.OpID, nil
}

// settles is what a run's row says once its waiting take ended so, where it
// said was. The end's own word WHOLE, not was with its waiting files taken out:
// the row counts the files past those it names, and a count says no reason.
func (e pendingEnd) settles(was executorkeep.LeftOuts) executorkeep.LeftOuts {
	if e.left != nil {
		return *e.left
	}
	now := executorkeep.LeftOuts{Files: slices.Clone(was.Files), More: was.More}
	for i := range now.Files {
		if now.Files[i].Why == executorkeep.LeftPending {
			now.Files[i].Why = executorkeep.LeftUnapplied
		}
	}
	return now
}

// discard ends everything that waits of handle's, a seat being removed: each
// run's row says its files are [executorkeep.LeftUnapplied], and the log is
// told nothing, since the seat's rows go with it. So does a record that does not
// read, whose run cannot be told.
func (p harnessPending) discard(ctx context.Context, handle string) error {
	listing, err := p.store.ListHarnessPending(ctx, handle)
	if err != nil {
		return err
	}
	var failed []error
	for _, h := range listing.Heads {
		failed = append(failed, p.settle(ctx, h, pendingEnd{version: h.Version}))
	}
	for _, u := range listing.Unread {
		_, err = p.store.PurgeUnreadHarnessPending(ctx, u)
		failed = append(failed, err)
	}
	return errors.Join(failed...)
}

// unread names each record that does not read, and removes one a day after its
// capture, or at once where its key does not say when that was. No node can apply
// it, its run cannot be told, and THE COLLECTOR DELETES NOTHING WHILE IT IS
// THERE, so it does not wait for the operation ledger's horizon as others do.
func (p harnessPending) unread(ctx context.Context, records []coord.UnreadHarnessPending) error {
	var failed []error
	for _, u := range records {
		log.ErrorContext(ctx, "harness_memory_unread", "seat", u.ID.Handle, "harness", u.ID.Harness, "key", u.Key,
			"detail", u.Err.Error())
		if at := u.ID.TakenAt; at.IsZero() || p.writes.now().Sub(at) > harnessPendingUnread {
			_, err := p.store.PurgeUnreadHarnessPending(ctx, u)
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// stillWaits says why a seat's harness memory was not all applied.
func stillWaits(ctx context.Context, handle, harness string, err error) {
	log.WarnContext(ctx, "harness_memory_still_waits", "seat", handle, "harness", harness, "detail", err.Error())
}

// harnessSweepTurn is which of a node's sweeps last came to each set, so however
// many sets use up a sweep, each other one's turn comes. A set that no longer
// waits is forgotten. The maintenance worker's sweeps have one and the node's own
// turns another, each used by its own loop alone, one at a time.
type harnessSweepTurn struct {
	sweeps uint64
	came   map[pendingSet]uint64
}

// pendingSet is one seat's memory of one harness.
type pendingSet struct{ handle, harness string }

// drainSets drains each set of heads whose oldest takes answers for, within half of
// [harnessPendingSweep], until ctx ends, and answers why any stays. THE SET LEFT
// LONGEST by turn GOES FIRST, one it has not come to before any, then the one
// whose oldest has waited longest. One set that stays holds up no other.
func (p harnessPending) drainSets(ctx context.Context, turn *harnessSweepTurn, heads []coord.HarnessPendingHead,
	takes func(oldest coord.HarnessPendingHead) bool) []error {

	setOf := func(h coord.HarnessPendingHead) pendingSet { return pendingSet{h.ID.Handle, h.ID.Harness} }
	slices.SortStableFunc(heads, func(a, b coord.HarnessPendingHead) int {
		return cmp.Or(cmp.Compare(turn.came[setOf(a)], turn.came[setOf(b)]), a.ID.TakenAt.Compare(b.ID.TakenAt))
	})
	turn.sweeps++
	came := map[pendingSet]uint64{}
	for _, h := range heads {
		if last, ok := turn.came[setOf(h)]; ok {
			came[setOf(h)] = last
		}
	}
	turn.came = came
	var failed []error
	seen := map[pendingSet]bool{}
	for _, h := range heads {
		of := setOf(h)
		if seen[of] {
			continue
		}
		seen[of] = true
		if !takes(h) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		came[of] = turn.sweeps
		one, stop := context.WithTimeout(ctx, harnessPendingSweep/2)
		_, err := p.drain(one, of.handle, of.harness)
		stop()
		if err != nil {
			stillWaits(ctx, of.handle, of.harness, err)
			failed = append(failed, err)
		}
	}
	return failed
}

// sweep drains every seat's ([harnessPending.drainSets]), all within
// [harnessPendingSweep], and answers how many entries went. A record that does not
// read is named, and holds up none.
func (p harnessPending) sweep(running context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(running, harnessPendingSweep)
	defer cancel()
	listing, err := p.store.ListHarnessPending(ctx, "")
	if err != nil {
		return 0, fmt.Errorf("engine: list the harness memory that waits: %w", err)
	}
	heads := listing.Heads
	failed := append([]error{p.unread(ctx, listing.Unread)}, p.drainSets(ctx, p.swept, heads,
		func(coord.HarnessPendingHead) bool { return true })...)
	if running.Err() != nil {
		return 0, errors.Join(failed...) // the node is stopping, which waits for no count
	}
	asking, stop := context.WithTimeout(running, harnessPendingAsk)
	defer stop()
	after, err := p.store.ListHarnessPending(asking, "")
	if err != nil {
		return 0, errors.Join(append(failed, err)...)
	}
	stay := map[coord.HarnessPendingID]bool{}
	for _, h := range after.Heads {
		stay[h.ID] = true
	}
	var gone int64
	for _, h := range heads {
		if !stay[h.ID] {
			gone++
		}
	}
	return gone, errors.Join(failed...)
}

// harnessPendingJobs is the sweep's drain of what no launch or take has come
// for: a seat with no more work, or one whose node cannot reach the log. Gated
// on one listing of heads, so an idle tick reads no body.
func (e *Engine) harnessPendingJobs() []maintenance.Job {
	return []maintenance.Job{{Name: "harness_memory_waiting", Scope: maintenance.Fleet,
		Gate: e.harnessPendingWaits,
		Run: func(ctx context.Context, _, _ time.Time) (int64, error) {
			writes, ok := harnessMemoryOf(e).(harnessMemoryWrites)
			if !ok || writes.pending == nil {
				return 0, errors.New("this node reaches no executor log to apply it to")
			}
			gone, err := writes.pending.sweep(ctx)
			if _, unread := e.harnessPendingWaits(ctx); unread != nil {
				err = errors.Join(err, unread)
			}
			return gone, err
		}}}
}

// harnessPendingSample is what the maintenance duty's holder last read of what
// waits, and when.
type harnessPendingSample struct {
	read   time.Time
	waits  int
	bytes  int64
	bound  int64
	oldest time.Time // zero where none waits
	seat   string
	used   float64

	// unread is how many records do not read, and unreadSeat the first's seat,
	// or its key where that names none.
	unread     int
	unreadSeat string

	// missingKey is a key some of it is sealed under that no node says it holds
	// ([missingKey]).
	missingKey string
}

// harnessPendingSampleFor is how long a sample stands: two sweeps and a drain,
// past which nobody has said for too long how much waits.
const harnessPendingSampleFor = 2*maintenance.Interval + harnessPendingSweep

// harnessSweep is how this node's last sweep went for the harness memory that waits.
type harnessSweep int32

const (
	// harnessUnswept is a node whose first sweep is still to come.
	harnessUnswept harnessSweep = iota
	harnessCounted
	// harnessUncounted is a store that didn't say how much waits, or whose duty the sweep is.
	harnessUncounted
	// harnessElsewhere is another node's duty, with the alarm.
	harnessElsewhere
	// harnessLeftOver is the duty of this node's process before this one, which was killed: nobody sweeps until its
	// claim lapses.
	harnessLeftOver
)

// harnessDuty is claim, the sweep's, whose answer also says whose alarm the harness memory that waits is: a claim that
// fails is no word that it's another node's, and no sweep then asks the store. leftOver reports whether a duty that isn't
// this process's is no other node's either, nil where it always is.
func (e *Engine) harnessDuty(claim maintenance.DutyFunc, leftOver func(context.Context) (bool, error)) maintenance.DutyFunc {
	if claim == nil {
		return nil
	}
	return func(ctx context.Context) (bool, error) {
		holds, err := claim(ctx)
		switch {
		case err != nil:
			e.harnessSweepWent.Store(int32(harnessUncounted))
		case !holds:
			went := harnessElsewhere
			if leftOver != nil {
				if over, unread := leftOver(ctx); unread != nil {
					went = harnessUncounted
				} else if over {
					went = harnessLeftOver
				}
			}
			e.harnessSweepWent.Store(int32(went))
		}
		return holds, err
	}
}

// harnessPendingWaits reports whether any harness memory waits, and keeps what
// the listing shows of it for the gauges and the alarm.
func (e *Engine) harnessPendingWaits(ctx context.Context) (waits bool, err error) {
	defer func() {
		if err != nil {
			e.harnessSweepWent.Store(int32(harnessUncounted))
		} else {
			e.harnessSweepWent.Store(int32(harnessCounted))
		}
	}()
	listing, err := e.backends.Fleet.ListHarnessPending(ctx, "")
	if err != nil {
		return false, err
	}
	stored, err := e.backends.Fleet.HarnessPendingBytes(ctx)
	if err != nil {
		return false, err
	}
	s := sampleOf(listing)
	s.read, s.bytes, s.bound = time.Now(), stored, harnessPendingBound(seatCount(e.Company()))
	if missingKey(listing.Heads, e.Cipher(), nil) != "" {
		// THIS NODE LACKS ONE: the others are asked only then, and where they
		// cannot be read the alarm names none.
		if nodes, unread := e.liveHarnessReads(ctx); unread != nil {
			log.WarnContext(ctx, "harness_memory_keys_unread", "error", unread.Error())
		} else {
			s.missingKey = missingKey(listing.Heads, e.Cipher(), nodes)
		}
	}
	e.harnessWaiting.Store(&s)
	return len(listing.Heads)+len(listing.Unread) > 0, nil
}

// sampleOf is what a listing shows: how many wait, since when the oldest, and the
// seat using the most of its own bounds, and what of it does not read.
func sampleOf(listing coord.HarnessPendingListing) harnessPendingSample {
	type held struct{ captures, bytes int }
	s := harnessPendingSample{waits: len(listing.Heads), unread: len(listing.Unread)}
	if s.unread > 0 {
		s.unreadSeat = cmp.Or(listing.Unread[0].ID.Handle, listing.Unread[0].Key)
	}
	sets := map[pendingSet]held{}
	for _, h := range listing.Heads {
		if s.oldest.IsZero() || h.ID.TakenAt.Before(s.oldest) {
			s.oldest = h.ID.TakenAt
		}
		of := pendingSet{h.ID.Handle, h.ID.Harness}
		now := held{sets[of].captures + 1, sets[of].bytes + h.Bytes}
		sets[of] = now
		used := max(float64(now.captures)/coord.MaxHarnessPendingCaptures,
			float64(now.bytes)/coord.MaxHarnessPendingSeatBytes)
		if used > s.used {
			s.seat, s.used = h.ID.Handle, used
		}
	}
	return s
}

// harnessPendingReading fills the alarm reading's harness memory that waits and
// sets its gauges, from this node's last sample, and withdraws them where the
// sample is too old to stand ([harnessPendingSampleFor]), which leaves it unread,
// or where another node has the duty, and the alarm ([harnessSweep]).
func (e *Engine) harnessPendingReading(now time.Time, out *statelog.Reading) {
	e.harnessAsked.CompareAndSwap(nil, &now)
	s, swept := e.harnessWaiting.Load(), harnessSweep(e.harnessSweepWent.Load())
	fresh := s != nil && now.Sub(s.read) <= harnessPendingSampleFor
	switch {
	case swept == harnessUncounted, swept == harnessCounted && !fresh:
		out.Misses(statelog.SourceHarness, fresh)
	case swept == harnessUnswept && !fresh:
		// WHOSE DUTY IT IS shows at the first sweeps: until then what stood before a restart stands.
		out.HarnessMemoryUnasked = now.Sub(*e.harnessAsked.Load()) <= harnessPendingSampleFor
	case swept == harnessLeftOver:
		out.HarnessMemoryUnasked = true
	}
	if s == nil {
		return
	}
	if !fresh || swept == harnessElsewhere {
		e.harnessWaiting.CompareAndSwap(s, nil)
		if e.metrics != nil {
			e.metrics.Unset(metrics.HarnessMemoryWaiting, nil)
			e.metrics.Unset(metrics.HarnessMemoryWaitingBytes, nil)
			e.metrics.Unset(metrics.HarnessMemoryWaitingMaxBytes, nil)
			e.metrics.Unset(metrics.HarnessMemoryWaitingAge, nil)
		}
		return
	}
	var age time.Duration
	if !s.oldest.IsZero() {
		age = max(now.Sub(s.oldest), 0)
	}
	out.HarnessMemoryWaits, out.HarnessMemoryBytes, out.HarnessMemoryMaxBytes = s.waits, s.bytes, s.bound
	out.HarnessMemoryOldest, out.HarnessMemorySeat, out.HarnessMemorySeatUsed = age, s.seat, s.used
	out.HarnessMemoryUnread, out.HarnessMemoryUnreadSeat = s.unread, s.unreadSeat
	out.HarnessMemoryMissingKey = s.missingKey
	if e.metrics != nil {
		e.metrics.Set(metrics.HarnessMemoryWaiting, float64(s.waits), nil)
		e.metrics.Set(metrics.HarnessMemoryWaitingBytes, float64(s.bytes), nil)
		e.metrics.Set(metrics.HarnessMemoryWaitingMaxBytes, float64(s.bound), nil)
		e.metrics.Set(metrics.HarnessMemoryWaitingAge, age.Seconds(), nil)
	}
}
