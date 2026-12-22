package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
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
// whichever node next launches or takes from the seat, or by the maintenance
// sweep ([harnessPending.sweep]). NOTHING EXCLUDES TWO DRAINS: each applies an entry
// under its take's own operation, so the second collapses onto the first.

const (
	// harnessPendingWrite bounds one write of a drain on the executor log, an
	// estate router attempt's own time.
	harnessPendingWrite = 15 * time.Second

	// harnessPendingWait bounds the drain a launch or a take waits for: four
	// such writes. What it leaves waits for the next.
	harnessPendingWait = 4 * harnessPendingWrite

	// harnessPendingSweep bounds the maintenance sweep's drain of every seat's.
	// No launch waits on it, so it has room to copy a database of the most a set
	// holds (128 MiB) at a megabyte a second and to drain other seats beside it.
	harnessPendingSweep = 5 * time.Minute

	// harnessPendingFile is what a take keeps of its own time to file what it
	// could not apply: one write of the drain's.
	harnessPendingFile = harnessPendingWrite

	// harnessPendingRekey is the age past which a drain copies a waiting
	// database to a fresh key before it applies the entry. A row may name a key
	// only within [objstore.RecordWithin] of its minting, which the writer judges
	// again by its own clock, and two clocks differ by twice the assumed skew.
	harnessPendingRekey = objstore.RecordWithin - 2*objstore.AssumedClockSkew

	// The bound on what the company's captures store together: a day of every
	// agent seat's every turn writing memory, 32 captures of 84 KiB (Claude
	// Code's full index and a 4 KB note, sealed), never under what eight seats at
	// their own bound hold, nor past a quarter of [objectsCoordinationFloor].
	harnessPendingSeatShare = 32 * 84 << 10
	harnessPendingLeast     = 64 << 20
	harnessPendingMost      = objectsCoordinationFloor / 4
)

// harnessPendingBound is the bound of a company of seats agent seats.
func harnessPendingBound(seats int) int64 {
	return min(max(int64(seats)*harnessPendingSeatShare, harnessPendingLeast), harnessPendingMost)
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

	// seats is how many agent seats the company runs, and room refuses a record
	// of size bytes the broker's volume has no room for beside what else it
	// keeps, by why. Either failing refuses the record.
	seats func() int
	room  func(ctx context.Context, size int64) error

	// filing is held from the measure of what waits to the write beside it, so
	// two takes of one node never both pass a bound one of them fills.
	filing *sync.Mutex
}

// pendingBody is an entry's body: the capture as its take handed it to be
// applied. Its paths and digests are readable, as the entry's head states its
// databases'; every content is sealed.
type pendingBody struct {
	Provenance executorkeep.TurnProvenance `json:"provenance"`
	MintedAt   time.Time                   `json:"minted_at"`
	LeftOut    executorkeep.LeftOuts       `json:"left_out,omitzero"`
	Changes    []pendingChange             `json:"changes"`

	// Beside is written though empty: nil and empty differ
	// ([executordomain.HarnessTurn]).
	Beside map[string]string `json:"beside"`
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
		Changes: make([]pendingChange, 0, len(c.Changes))}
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
		LeftOut: body.LeftOut, Beside: body.Beside, Launch: p.Launch, State: executorkeep.TakeFinal,
		MintedAt: body.MintedAt, Changes: make([]executorkeep.FileChange, 0, len(body.Changes))}
	for _, change := range body.Changes {
		f := change.File
		if change.Sealed != nil {
			plain, err := cipher.Decrypt(*change.Sealed, pendingAAD(p.ID, f.Path))
			if err != nil {
				// A KEY DROPPED IS FOR GOOD: no node opens it again.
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

// errPendingRefused is a capture that may not wait: a bound is reached or
// unknown.
var errPendingRefused = errors.New("engine: the capture may not wait")

// file files c to wait under opID, or says why it may not. THE NEWEST IS
// REFUSED at every bound, never the oldest dropped: what waits is applied in
// the order it was taken, and each later one was made on the one before.
func (p harnessPending) file(ctx context.Context, opID string, c sandbox.MemoryCapture) error {
	p.filing.Lock()
	defer p.filing.Unlock()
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
	size := int64(len(head) + len(entry.Body))
	switch {
	case len(heads) >= coord.MaxHarnessPendingCaptures:
		return fmt.Errorf("%w: %d of the seat's wait, the most that may", errPendingRefused, len(heads))
	case int64(stored)+size > coord.MaxHarnessPendingSeatBytes:
		return fmt.Errorf("%w: the seat's would hold %d bytes, past the %d they may", errPendingRefused,
			int64(stored)+size, coord.MaxHarnessPendingSeatBytes)
	}
	held, err := p.store.HarnessPendingBytes(ctx)
	if err != nil {
		return fmt.Errorf("%w: how much waits could not be read: %w", errPendingRefused, err)
	}
	if bound := harnessPendingBound(p.seats()); held+size > bound {
		return fmt.Errorf("%w: the company's would hold %d bytes, past the %d they may", errPendingRefused,
			held+size, bound)
	}
	if err = p.room(ctx, size); err != nil {
		return fmt.Errorf("%w: %w", errPendingRefused, err)
	}
	if _, err = p.store.CreateHarnessPending(ctx, entry); err != nil {
		// IT MAY HAVE BEEN FILED: asked again under the same id, a filed one
		// answers that it was.
		_, err = p.store.CreateHarnessPending(ctx, entry)
	}
	return err
}

// before drains what waits ahead of a take's own capture c, within
// [harnessPendingWait], answering what still does and why c must wait behind
// it: nil where nothing is ahead. A store that does not answer may hold an
// earlier one, so c goes behind that too.
func (p harnessPending) before(ctx context.Context, c sandbox.MemoryCapture) ([]coord.HarnessPendingHead, error) {
	ctx, cancel := context.WithTimeout(ctx, harnessPendingWait)
	defer cancel()
	behind := p.drain(ctx, c.Handle, c.Harness)
	if behind == nil {
		return nil, nil
	}
	// ON TIME OF ITS OWN: the drain's may be what ran out.
	listing, stop := context.WithTimeout(context.WithoutCancel(ctx), harnessPendingFile)
	defer stop()
	ahead, err := p.waiting(listing, c.Handle, c.Harness)
	if err != nil {
		return nil, err
	}
	return ahead, behind
}

// waiting is the heads of handle's captures of harness, oldest first.
func (p harnessPending) waiting(ctx context.Context, handle, harness string) ([]coord.HarnessPendingHead, error) {
	heads, err := p.store.SeatHarnessPendingHeads(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("engine: list the harness memory that waits for %s: %w", handle, err)
	}
	return slices.DeleteFunc(heads, func(h coord.HarnessPendingHead) bool { return h.ID.Harness != harness }), nil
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
// taken. IT STOPS AT THE FIRST THAT CANNOT BE ENDED, answering why: a later
// capture was made on the ones before it. An ended one still filed, its run's
// row not marked yet ([harnessPending.settle]), holds nothing up.
func (p harnessPending) drain(ctx context.Context, handle, harness string) error {
	heads, err := p.waiting(ctx, handle, harness)
	if err != nil {
		return err
	}
	for _, h := range heads {
		if err = ctx.Err(); err != nil {
			return err
		}
		end, err := p.attempt(ctx, h)
		if err == nil {
			err = p.settle(ctx, h, end)
		}
		if err != nil {
			return fmt.Errorf("engine: the harness memory taken from %s at %s still waits: %w", handle,
				h.ID.TakenAt.Format(time.RFC3339), err)
		}
	}
	return nil
}

// attempt applies one entry, or records that it never will be, and answers its
// end. An error is an entry that stays.
func (p harnessPending) attempt(ctx context.Context, h coord.HarnessPendingHead) (pendingEnd, error) {
	// THE READERS FIRST: until every node reads a harness record neither an
	// apply nor an end can be written, and nothing below is worth its time.
	if readers := p.writes.readers(ctx); !readers.reads {
		return pendingEnd{}, fmt.Errorf("not every node applying the executor log reads harness files: %s",
			cmp.Or(readers.below, readers.unread))
	}
	if minted, ok := statelog.OpMintedAt(h.ID.OpID); ok && p.writes.now().Sub(minted) > statelog.MintHorizon {
		return p.drop(ctx, h, nil, "it waited past the operation ledger's horizon")
	}
	if !h.Readable() {
		return pendingEnd{}, fmt.Errorf("it is of record version %d, and this build reads %d", h.V,
			coord.HarnessPendingVersion)
	}
	entry, found, err := p.store.HarnessPending(ctx, h.ID)
	switch {
	case err != nil:
		return pendingEnd{}, err
	case !found:
		return pendingEnd{elsewhere: true}, nil
	}
	c, err := openPending(p.cipher(), entry)
	switch {
	case errors.Is(err, errPendingUnreadable):
		return p.drop(ctx, h, nil, err.Error())
	case err != nil:
		return pendingEnd{}, err
	}
	if c, err = p.freshKeys(ctx, &entry, c); err != nil {
		return pendingEnd{}, err
	}
	writing, cancel := context.WithTimeout(ctx, harnessPendingWrite)
	defer cancel()
	res, err := p.writes.apply(writing, c, true)
	switch {
	case errors.Is(err, executordomain.ErrSeatRemoved):
		left := leftAs(c, executorkeep.LeftUnapplied)
		return pendingEnd{left: &left, version: entry.Version}, nil
	case errors.Is(err, executordomain.ErrInvalid), errors.Is(err, queue.ErrTooLarge):
		return p.drop(ctx, entry.HarnessPendingHead, &c, err.Error())
	case err != nil:
		return pendingEnd{}, err
	}
	return pendingEnd{left: &res.LeftOut, version: entry.Version}, nil
}

// freshKeys is c with each database whose object is past [harnessPendingRekey]
// copied to one of a key minted now, written into its entry before it is
// answered, so the collector keeps what the row will name. One whose object is
// gone or does not open is left out as [executorkeep.LeftUnapplied], and the
// rest of c applies without it.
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
	for _, f := range c.Changes {
		if old(f) {
			fresh, err := copyStore(ctx, objects, c, f)
			switch {
			case errors.Is(err, executordomain.ErrUnreadable):
				log.WarnContext(ctx, "harness_memory_database_gone", "seat", c.Handle, "path", f.Path,
					"detail", err.Error())
				sandbox.LeaveOut(&left, f, executorkeep.LeftUnapplied)
				continue
			case err != nil:
				return c, fmt.Errorf("copying %q to a fresh key: %w", f.Path, err)
			}
			f.Object = &fresh
		}
		kept = append(kept, f)
	}
	c.Changes, c.LeftOut = kept, left
	if len(kept) == 0 {
		return c, nil // nothing the row will name, and an entry changes a file
	}
	copied, err := sealPending(p.cipher(), entry.ID, c)
	if err != nil {
		return c, err
	}
	copied.Version = entry.Version
	head, held, err := p.store.UpdateHarnessPending(ctx, copied)
	switch {
	case err != nil:
		return c, err
	case !held:
		return c, errors.New("another node changed or ended it meanwhile")
	}
	entry.HarnessPendingHead, entry.Body = head, copied.Body
	return c, nil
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
		sandbox.LeaveOut(&left, f, why)
	}
	left.Join(c.LeftOut)
	return left
}

// drop records on the executor log that h never will be applied: an apply that
// changes no file and names each, or counts them where c, which did not open,
// is nil. It yields to the entry's own operation, so one that landed unseen is
// not unsaid, and one of a seat removed since is refused as that one would be.
func (p harnessPending) drop(ctx context.Context, h coord.HarnessPendingHead, c *sandbox.MemoryCapture,
	why string) (pendingEnd, error) {

	left := executorkeep.LeftOuts{More: h.Changes}
	provenance := executorkeep.TurnProvenance{Turn: h.Turn}
	if c != nil {
		left, provenance = leftAs(*c, executorkeep.LeftUnapplied), c.Provenance
	}
	log.WarnContext(ctx, "harness_memory_dropped", "seat", h.ID.Handle, "harness", h.ID.Harness, "run", h.Turn,
		"files", h.Changes, "taken_at", h.ID.TakenAt, "detail", why)
	minted, ok := statelog.OpMintedAt(h.ID.OpID)
	if !ok {
		minted = h.ID.TakenAt
	}
	at, err := rebasedAt(ctx, p.writes.rebases(), "executor-harness-dropped:"+h.ID.OpID, minted, p.writes.now())
	if err != nil {
		return pendingEnd{}, err
	}
	writing, cancel := context.WithTimeout(ctx, harnessPendingWrite)
	defer cancel()
	res, err := p.writes.log.ApplyHarnessTurn(writing, executordomain.Call{By: sandboxAuthor,
		OpID: executordomain.HarnessApplyOpID(at, h.ID.Handle, h.ID.Harness, h.Turn, h.Launch,
			executorkeep.TakeDropped)},
		executordomain.HarnessTurn{Handle: h.ID.Handle, Harness: h.ID.Harness, Provenance: provenance,
			LeftOut: left, Unless: h.ID.OpID, Late: true})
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

// settle says on the run's row what became of h, then removes it. THE LOG, THE
// ROW, THEN THE ENTRY, each safe to repeat. An entry whose take has not marked
// the row yet stays, ended, for the next drain: that mark would put
// [executorkeep.LeftPending] back with nothing left to clear it.
func (p harnessPending) settle(ctx context.Context, h coord.HarnessPendingHead, end pendingEnd) error {
	if end.elsewhere {
		return nil
	}
	run, found, err := p.runs.Get(ctx, h.Turn)
	switch {
	case err != nil:
		return fmt.Errorf("read the run it is of: %w", err)
	case found && run.LaunchID == h.Launch && !run.Launch.MemoryTaken:
		return nil
	case found:
		if _, err = p.runs.SettleMemoryTake(ctx, h.Turn, h.ID.OpID, end.settles); err != nil {
			return err
		}
	}
	_, err = p.store.PurgeHarnessPending(ctx, h.ID, end.version)
	return err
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
// told nothing, since the seat's rows go with it.
func (p harnessPending) discard(ctx context.Context, handle string) error {
	heads, err := p.store.SeatHarnessPendingHeads(ctx, handle)
	if err != nil {
		return err
	}
	var failed []error
	for _, h := range heads {
		failed = append(failed, p.settle(ctx, h, pendingEnd{version: h.Version}))
	}
	return errors.Join(failed...)
}

// stillWaits says why a seat's harness memory was not all applied.
func stillWaits(ctx context.Context, handle, harness string, err error) {
	log.WarnContext(ctx, "harness_memory_still_waits", "seat", handle, "harness", harness, "detail", err.Error())
}

// sweep drains every seat's, the set whose oldest has waited longest first,
// each within half of [harnessPendingSweep] and all within the whole, and
// answers how many entries went. One set that stays holds up no other.
func (p harnessPending) sweep(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, harnessPendingSweep)
	defer cancel()
	heads, err := p.store.HarnessPendingHeads(ctx)
	if err != nil {
		return 0, fmt.Errorf("engine: list the harness memory that waits: %w", err)
	}
	slices.SortStableFunc(heads, func(a, b coord.HarnessPendingHead) int { return a.ID.TakenAt.Compare(b.ID.TakenAt) })
	type set struct{ handle, harness string }
	seen := map[set]bool{}
	var failed []error
	for _, h := range heads {
		of := set{h.ID.Handle, h.ID.Harness}
		if seen[of] {
			continue
		}
		seen[of] = true
		if ctx.Err() != nil {
			break
		}
		one, stop := context.WithTimeout(ctx, harnessPendingSweep/2)
		err := p.drain(one, of.handle, of.harness)
		stop()
		if err != nil {
			stillWaits(ctx, of.handle, of.harness, err)
			failed = append(failed, err)
		}
	}
	listing, stop := context.WithTimeout(context.WithoutCancel(ctx), harnessPendingFile)
	defer stop()
	after, err := p.store.HarnessPendingHeads(listing)
	if err != nil {
		return 0, errors.Join(append(failed, err)...)
	}
	stay := map[coord.HarnessPendingID]bool{}
	for _, h := range after {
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
}

// harnessPendingSampleFor is how long a sample stands: two sweeps and a drain,
// past which this node no longer holds the duty, or cannot read the store.
const harnessPendingSampleFor = 2*maintenance.Interval + harnessPendingSweep

// harnessPendingWaits reports whether any harness memory waits, and keeps what
// the listing shows of it for the gauges and the alarm.
func (e *Engine) harnessPendingWaits(ctx context.Context) (bool, error) {
	heads, err := e.backends.Fleet.HarnessPendingHeads(ctx)
	if err != nil {
		return false, err
	}
	stored, err := e.backends.Fleet.HarnessPendingBytes(ctx)
	if err != nil {
		return false, err
	}
	s := sampleOf(heads)
	s.read, s.bytes, s.bound = time.Now(), stored, harnessPendingBound(seatCount(e.Company()))
	e.harnessWaiting.Store(&s)
	return len(heads) > 0, nil
}

// sampleOf is what heads show: how many wait, since when the oldest, and the
// seat using the most of its own bounds.
func sampleOf(heads []coord.HarnessPendingHead) harnessPendingSample {
	type set struct{ handle, harness string }
	type held struct{ captures, bytes int }
	s := harnessPendingSample{waits: len(heads)}
	sets := map[set]held{}
	for _, h := range heads {
		if s.oldest.IsZero() || h.ID.TakenAt.Before(s.oldest) {
			s.oldest = h.ID.TakenAt
		}
		of := set{h.ID.Handle, h.ID.Harness}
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
// sample is too old to stand ([harnessPendingSampleFor]).
func (e *Engine) harnessPendingReading(now time.Time, out *statelog.Reading) {
	s := e.harnessWaiting.Load()
	if s == nil {
		return
	}
	if now.Sub(s.read) > harnessPendingSampleFor {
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
	if e.metrics != nil {
		e.metrics.Set(metrics.HarnessMemoryWaiting, float64(s.waits), nil)
		e.metrics.Set(metrics.HarnessMemoryWaitingBytes, float64(s.bytes), nil)
		e.metrics.Set(metrics.HarnessMemoryWaitingMaxBytes, float64(s.bound), nil)
		e.metrics.Set(metrics.HarnessMemoryWaitingAge, age.Seconds(), nil)
	}
}

// brokerRoom is the embedded broker's room beside what every stream it keeps
// reserves or holds ([jetstream.Queue.CoordinationRoom]).
type brokerRoom interface {
	CoordinationRoom() (int64, bool, error)
}

// harnessPendingRoom refuses a record that would leave the broker in this
// process under three quarters of [objectsCoordinationFloor], the rest of which
// is these records' own ([harnessPendingMost]). A broker elsewhere says no such
// figure, and its operator sizes it (docs/guides/deployment.md).
func (e *Engine) harnessPendingRoom(_ context.Context, size int64) error {
	broker, ok := e.backends.Queue.(brokerRoom)
	if !ok {
		return nil
	}
	room, holds, err := broker.CoordinationRoom()
	switch {
	case err != nil:
		return fmt.Errorf("the broker's room could not be read: %w", err)
	case holds && room-size < objectsCoordinationFloor-harnessPendingMost:
		return fmt.Errorf("the broker has %s left beside its logs and files, and the coordination records "+
			"keep %s of it", objstore.SizeWords(max(room, 0)),
			objstore.SizeWords(objectsCoordinationFloor-harnessPendingMost))
	}
	return nil
}
