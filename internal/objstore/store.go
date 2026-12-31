package objstore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
)

// ErrTooLarge is an object past the limit its caller set.
var ErrTooLarge = errors.New("objstore: the object is over its size limit")

// Store is the object store as every caller uses it: a [Backend] whose every
// put is counted and hashed on the way in and minted a key of its own, and
// whose every read is checked against the row that names the object on the
// way out.
type Store struct {
	keeping Keeping
	now     func() time.Time

	// stall is [Stall], a field so a test can watch a stall end a read
	// without waiting a minute for it.
	stall time.Duration

	// room holds every put to the storage limit, nil where none is set
	// ([Store.LimitRoom], [Store.Unlimited]).
	room Room

	// served is the node's [ServedReads] ([Store.OpenServed]) and gzips its
	// [StreamedGzips] ([Store.TakeGzip]).
	served, gzips *semaphore.Weighted
}

// NewStore builds the store over backend, minting keys on the wall clock.
func NewStore(backend Backend) (*Store, error) { return NewStoreAt(backend, time.Now) }

// NewStoreAt builds the store over backend, minting every key at the instant
// now answers — so a test can mint keys at the instant its own clock says,
// which is what a write and the collector both judge a key's age by.
func NewStoreAt(backend Backend, now func() time.Time) (*Store, error) {
	if backend == nil {
		return nil, errors.New("objstore: a store needs a backend and a clock")
	}
	return NewStoreKept(always{backend}, now)
}

// NewStoreKept is [NewStoreAt] over whichever backends keeping says.
func NewStoreKept(keeping Keeping, now func() time.Time) (*Store, error) {
	if keeping == nil || now == nil {
		return nil, errors.New("objstore: a store needs a backend and a clock")
	}
	return &Store{keeping: keeping, now: now, stall: Stall,
		served: semaphore.NewWeighted(ServedReads), gzips: semaphore.NewWeighted(StreamedGzips)}, nil
}

// In is where new objects go, for the collector.
func (s *Store) In() Place { return s.keeping.Kept().In }

// Backend is the backend there, for the backup.
func (s *Store) Backend() Backend { return s.In().Backend }

// Put streams r into a new object, under a key minted for it, and answers what
// a row names it by: the key, and the digest and size of what r yielded.
//
// At most limit bytes are read; one more fails the put with [ErrTooLarge]
// having read one byte past it, not the whole upload.
//
// EVERY FAILURE REACHES THE BACKEND AS A FAILED READ (limit, ctx, r's own),
// the one failure every backend cleans up after with a working context
// ([Backend.Put]); the recorded failure is the one Put answers, so errors.Is
// sees [ErrTooLarge] or the reader's error on every backend. THE DIGEST AND
// SIZE ARE THIS STORE'S OWN, counted over what it handed the backend, never a
// backend's account of what it stored.
func (s *Store) Put(ctx context.Context, r io.Reader, limit int64, m PutMeta) (Object, error) {
	return s.put(ctx, KeyAt(s.now()), r, limit, m)
}

// PutMinted streams r into the object k names, a key this store minted
// ([Store.Mint]) for one upload a caller reserved before any byte moved, and
// answers what a row names it by, exactly as [Store.Put] does.
//
// Reserving first (an artifact's upload intent) makes one key both what a
// presigned put signs and what the engine streams into, so the reservation
// knows every object it may answer for. Minted on this store's clock, never
// by a client. A NAME IS PUT ONCE: the caller holds a claim that no other put
// of k runs or has run to its end ([Backend]'s rule); a failed put leaves
// nothing another does not replace, so another may follow. A key too old to be
// named is refused before a byte is read: bytes under it could never be
// recorded.
func (s *Store) PutMinted(ctx context.Context, k Key, r io.Reader, limit int64, m PutMeta) (Object, error) {
	if k.IsZero() {
		return Object{}, errors.New("objstore: a put under a minted key names no key")
	}
	if age := s.now().Sub(k.Minted()); age > RecordWithin {
		return Object{}, fmt.Errorf("objstore: %s was minted %s ago, and no write may name "+
			"a key minted more than %s before it: mint a fresh key", k,
			age.Truncate(time.Second), RecordWithin)
	}
	return s.put(ctx, k, r, limit, m)
}

// put is the one put both [Store.Put] and [Store.PutMinted] make.
func (s *Store) put(ctx context.Context, key Key, r io.Reader, limit int64, m PutMeta) (Object, error) {
	if limit < 0 {
		return Object{}, fmt.Errorf("objstore: a put limited to %d bytes", limit)
	}
	// THE STORAGE LIMIT, taken as the bytes move: refused at it before a
	// byte does, and cut at the byte past it, as a full store is, since
	// nobody uploading can make the room. A failed put stored nothing.
	held, err := s.Hold(ctx)
	if err != nil {
		return Object{}, err
	}
	defer held.Release()
	if err = held.Take(0); err != nil {
		return Object{}, fmt.Errorf("objstore: store the object: %w", err)
	}
	in := &metered{ctx: ctx, r: r, limit: limit, digest: sha256.New(), held: held}
	into, done := s.keeping.Putting()
	defer done()
	err = into.Backend.Put(ctx, key.Name(), in, m)
	switch {
	case in.err != nil:
		return Object{}, in.err
	case errors.Is(err, ErrFull):
		// NOBODY HAS ROOM TO MAKE where objects go no more: that is said first,
		// as it would be of one that was taken.
		return Object{}, untaken(ctx, cmp.Or(s.keeping.Landed(ctx, into.Name), err))
	case err != nil:
		return Object{}, untaken(ctx, err)
	case !in.ended:
		// A BACKEND THAT STOPPED READING BEFORE THE END stored part of
		// the content, and the row would record the part as the whole.
		return Object{}, fmt.Errorf("objstore: the backend stored %s after %d bytes, "+
			"before the content ended", key, in.n)
	}
	if err = s.keeping.Landed(ctx, into.Name); err != nil {
		return Object{}, untaken(ctx, err)
	}
	held.Stored()
	return Object{Key: key, Hash: Hash(hex.EncodeToString(in.digest.Sum(nil))), Size: in.n}, nil
}

// untaken is err, for which an object's bytes weren't taken, as every surface
// tells one such from another.
func untaken(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		// THE CALLER'S OWN CONTEXT ENDED while the backend held the put,
		// which says so whatever the backend's library called it.
		return fmt.Errorf("objstore: store the object: %w: %w", ctx.Err(), err)
	case !errors.Is(err, ErrFull):
		return fmt.Errorf("objstore: store the object: %w: %w", ErrUnanswered, err)
	}
	return fmt.Errorf("objstore: store the object: %w", err)
}

// metered is a put's reader: counted, hashed, held to its limit, the storage
// limit and its context, every failure recorded so [Store.Put] answers it.
type metered struct {
	ctx    context.Context
	r      io.Reader
	limit  int64
	digest hash.Hash
	held   Held

	n     int64
	ended bool
	err   error
}

// Most is the most bytes the put yields: its limit, or less where its body
// says so ([MostOf]). Read before the first byte, as a backend does.
func (m *metered) Most() (int64, bool) {
	if inner, ok := MostOf(m.r); ok && inner < m.limit {
		return inner, true
	}
	return m.limit, true
}

func (m *metered) Read(p []byte) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	if m.ended {
		return 0, io.EOF
	}
	if err := m.ctx.Err(); err != nil {
		m.err = err
		return 0, err
	}
	n, err := m.r.Read(p)
	if m.n+int64(n) > m.limit {
		m.err = fmt.Errorf("%w (%d bytes)", ErrTooLarge, m.limit)
		return 0, m.err
	}
	if n > 0 {
		if full := m.held.Take(int64(n)); full != nil {
			m.err = fmt.Errorf("objstore: store the object: %w", full)
			return 0, m.err
		}
	}
	m.n += int64(n)
	_, _ = m.digest.Write(p[:n])
	switch {
	case err == io.EOF:
		// THE END IS io.EOF ITSELF, for [Fill]'s reason: a wrapped one,
		// or a cut body's io.ErrUnexpectedEOF, is a failure.
		m.ended = true
		return n, io.EOF
	case err != nil:
		m.err = fmt.Errorf("objstore: read the object: %w", err)
		return n, m.err
	}
	return n, nil
}

// Open streams the object o names back, checked against it: every byte is
// counted and hashed, and the stream ends in [ErrCorrupt], never io.EOF,
// where the backend's bytes are not o's. THE LAST BYTE IS HELD BACK until the
// object ENDED and the bytes before it hash to o's digest, else a caller
// would hold a whole damaged file before the damage was known.
//
// EVERY READ IS BOUNDED TWICE: the whole under [ReadBudget] (or ctx's sooner
// deadline), each backend wait ([Store.begin], each Read) under [Stall], so a
// dead connection ends the read in a minute, not at a budget of hours. Neither
// counts a wait for a turn at the backend ([WaitingTurn]).
// A missing object is [ErrNotFound] here, before the first byte.
func (s *Store) Open(ctx context.Context, o Object) (io.ReadCloser, error) {
	return s.OpenSpanning(ctx, o, o.Size)
}

// OpenSpanning is [Store.Open] for a caller that holds o open while span bytes
// in all stream through it, o's own and those of the objects it reads between
// o's reads (a container whose frames splice other objects in): the whole is
// budgeted for span bytes ([ReadBudget]), never for fewer than o's own, since
// o's deadline runs while the others stream. Each of those objects' own opens
// keeps its own budget, and every wait on the backend is held to [Stall].
func (s *Store) OpenSpanning(ctx context.Context, o Object, span int64) (io.ReadCloser, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	v, err := s.open(ctx, o.Key.Name(), o, span, s.reads(plain))
	if err != nil {
		return nil, err
	}
	return v, nil
}

// OpenListed is [Store.Open] of what a listing named and no row does, or none that this build reads: it is checked
// against what the listing says of it, its size and, where the backend keeps one, its digest.
func (s *Store) OpenListed(ctx context.Context, i Info) (io.ReadCloser, error) {
	v, err := s.open(ctx, i.Name, Object{Hash: i.Digest, Size: i.Size}, i.Size, s.reads(plain))
	if err != nil {
		return nil, err
	}
	return v, nil
}

// OpenServed is [Store.Open] for a reader the engine does not pace: a download
// a person's client takes at its own speed, read through the backend's way for
// such reads where it keeps one apart ([Served]), so a slow client never holds
// what an upload or the engine's own read waits for.
//
// IT WAITS ITS TURN FIRST, one of the node's [ServedReads], in arrival order
// and for as long as ctx lets it, and holds it until it is closed. Its budget
// and stall watchdog start at its turn (the package doc's "Served reads wait
// their turn").
func (s *Store) OpenServed(ctx context.Context, o Object) (io.ReadCloser, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if err := s.served.Acquire(ctx, 1); err != nil {
		return nil, fmt.Errorf("objstore: open %s: wait for a served read's turn: %w", o.Key,
			context.Cause(ctx))
	}
	release := sync.OnceFunc(func() { s.served.Release(1) })
	v, err := s.open(ctx, o.Key.Name(), o, o.Size, s.reads(served))
	if err != nil {
		release()
		return nil, err
	}
	return &turnHeld{verifier: v, release: release}, nil
}

// ServedReads is how many served reads the node streams at once
// ([Store.OpenServed]); more wait their turn in arrival order.
//
// THIRTY-TWO, a JUDGMENT: an admission bound for downloads their clients
// pace, with no fan-out inside the engine to derive it from. It is what makes
// each backend's served term (its BufferBytes) a bound: a served read holds
// what the term counts for each of them.
const ServedReads = 32

// turnHeld is a served read holding its turn until it is closed.
type turnHeld struct {
	*verifier
	release func()
}

// Close closes the read and gives its turn back.
func (t *turnHeld) Close() error {
	defer t.release()
	return t.verifier.Close()
}

// StreamedGzips is how many served downloads the node gzips as they stream at
// once ([Store.TakeGzip]); one past them is sent uncompressed.
//
// TWO, a JUDGMENT. Streamed gzip is rare: only a compressible file over the
// size kept compressed (4 MiB, internal/artifactserve) asked for whole, never
// a range. Each holds a compressor, [GzipHeldBytes] more than a plain
// download, counted for every slot in each backend's BufferBytes. Past the
// cap a download costs bytes sent, about three times a text file's gzip,
// never its correctness. What would move it: the origin's
// artifacts_serve_gzip_busy lines showing downloads sent plain often, on nodes
// with memory to spare.
const StreamedGzips = 2

// GzipHeldBytes is what a download gzipped as it streams holds past a plain
// one: the compressor (level 6) and its output waiting for the client.
//
// 1,893 KiB, half again the most measured, rounded up to the KiB: 1,446,234
// bytes a gzipped download against a plain one's 154,037, each the most of 32
// served to clients reading 160 KiB/s in ten runs of each build.
const GzipHeldBytes = 1893 << 10

// TakeGzip is a slot of the node's [StreamedGzips] for a served download
// about to be gzipped as it streams, released once, when the download ends;
// ok is false, and no slot taken, while every slot is held. IT NEVER WAITS:
// a download past the cap is sent uncompressed, at once.
func (s *Store) TakeGzip() (release func(), ok bool) {
	if !s.gzips.TryAcquire(1) {
		return nil, false
	}
	return sync.OnceFunc(func() { s.gzips.Release(1) }), true
}

// getter is one of a backend's reads: [Backend.Get] or [Served.GetServed].
type getter func(ctx context.Context, name string, off, n int64) (io.ReadCloser, error)

// plain is b's way for the engine's own reads, and served the one for reads that the engine does not pace.
func plain(b Backend) getter { return b.Get }

func served(b Backend) getter {
	if apart, ok := b.(Served); ok {
		return apart.GetServed
	}
	return b.Get
}

// open is [Store.OpenSpanning] of what is held under name, through get. An o without a digest is checked for its size.
func (s *Store) open(ctx context.Context, name string, o Object, span int64, get getter) (*verifier, error) {
	what := strings.TrimPrefix(name, Namespace)
	ctx, cancel, t := withBudget(ctx, ReadBudget(max(span, o.Size)))
	body, err := s.begin(ctx, cancel, t, name, 0, -1, get)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("objstore: open %s: %w", what, err)
	}
	return &verifier{
		what: what, object: o, digest: sha256.New(),
		body: &watched{ctx: ctx, cancel: cancel, r: body, what: what, stall: s.stall, turns: t},
	}, nil
}

// Most is what is left of the object to hand out, so a put copying it takes
// a buffer of its size ([MostOf]).
func (v *verifier) Most() (int64, bool) { return v.object.Size - v.n + int64(len(v.held)), true }

// verifier is an open object's reader: see [Store.Open].
type verifier struct {
	what   string
	object Object
	body   *watched
	digest hash.Hash

	// n is how many bytes the backend has handed over, held ones included.
	n int64
	// held is the verified tail, handed out once the whole is checked.
	held []byte
	// end is set once the whole object is verified and every held byte
	// handed out, and err once the read has failed — both for good.
	end bool
	err error
}

func (v *verifier) Read(p []byte) (int, error) {
	switch {
	case len(v.held) > 0:
		n := copy(p, v.held)
		v.held = v.held[n:]
		return n, nil
	case v.err != nil:
		return 0, v.err
	case v.end:
		return 0, io.EOF
	case len(p) == 0:
		return 0, nil
	}
	if rest := v.object.Size - v.n; rest > 1 {
		// A READ THAT CANNOT COMPLETE THE FILE is handed out as it
		// comes: at most every byte but the last, which [verifier.tail]
		// reads and checks before anything of it is handed out.
		n, err := v.body.Read(p[:min(int64(len(p)), rest-1)])
		v.n += int64(n)
		_, _ = v.digest.Write(p[:n])
		switch {
		case err == io.EOF: //nolint:errorlint // the end is io.EOF itself, as [Fill] reads it
			v.err = fmt.Errorf("%w: %s ended at %d of the %d bytes it was stored as",
				ErrCorrupt, v.what, v.n, v.object.Size)
			return n, v.err
		case err != nil:
			v.err = fmt.Errorf("objstore: read %s at %d of %d bytes: %w",
				v.what, v.n, v.object.Size, err)
			return n, v.err
		}
		return n, nil
	}
	if err := v.tail(); err != nil {
		v.err = err
		return 0, err
	}
	v.end = true
	return v.Read(p)
}

// tail reads the object's last byte, if it has one, and the end after it, and
// checks the whole against the row before anything of it is handed out.
//
// ONE BYTE PAST THE SIZE IS ASKED FOR, so an object holding more than its row
// says fails here rather than ending as though it were whole.
func (v *verifier) tail() error {
	left := v.object.Size - v.n
	buf := make([]byte, left+1)
	n, end, err := Fill(v.body, buf)
	v.n += int64(n)
	switch {
	case err != nil:
		return fmt.Errorf("objstore: read %s at %d of %d bytes: %w",
			v.what, v.n, v.object.Size, err)
	case !end || int64(n) > left:
		return fmt.Errorf("%w: %s holds more than the %d bytes it was stored as",
			ErrCorrupt, v.what, v.object.Size)
	case int64(n) < left:
		return fmt.Errorf("%w: %s ended at %d of the %d bytes it was stored as",
			ErrCorrupt, v.what, v.n, v.object.Size)
	}
	_, _ = v.digest.Write(buf[:n])
	if got := Hash(hex.EncodeToString(v.digest.Sum(nil))); v.object.Hash != "" && got != v.object.Hash {
		return fmt.Errorf("%w: %s hashes to %s and was stored as %s",
			ErrCorrupt, v.what, got, v.object.Hash)
	}
	v.held = buf[:n]
	return nil
}

// Close ends the read, the backend's stream with it.
func (v *verifier) Close() error { return v.body.Close() }

// begin asks the backend for n bytes of name from off — to the end where n is
// negative — under the stall watchdog: a backend that has handed back no
// stream within [Stall] has the read's context cancelled (cancel) and the
// read fails as [ErrStalled], as a Read waiting as long does ([watched]). A
// wait for its turn at the backend is not counted ([WaitingTurn]).
//
// THE OPEN IS A WAIT ON THE BACKEND LIKE ANY READ, and the longest: it looks
// the object up and fetches the first bytes before returning a stream, and no
// Read exists for [watched] to time. Unwatched, an open the backend kept
// failing and retrying held the read and its node slot for the whole budget,
// hours for a pack bundle near its ceiling.
func (s *Store) begin(ctx context.Context, cancel context.CancelFunc, t *turns, name string, off, n int64,
	get getter) (io.ReadCloser, error) {

	stop := t.watch(s.stall, cancel)
	body, err := get(ctx, name, off, n)
	if stop() {
		return body, err
	}
	// THE WATCHDOG FIRED, whatever the backend then answered: the read's
	// context is cancelled, so a stream it handed back as the watchdog
	// fired would fail at its first Read — and the open is what stalled.
	if err == nil {
		_ = body.Close()
		err = context.Cause(ctx)
	}
	return nil, fmt.Errorf("%w: the backend began no stream for %v: %w", ErrStalled, s.stall, err)
}

// watched is a backend's stream under the stall watchdog: a Read that waits
// longer than [Stall], its waits for a turn not counted ([WaitingTurn]),
// cancels ctx — which every backend's stream answers by ending
// ([Backend.Get]) — and fails as stalled ([ErrStalled]).
type watched struct {
	ctx    context.Context
	cancel context.CancelFunc
	r      io.ReadCloser
	what   string
	stall  time.Duration
	turns  *turns

	closeOnce sync.Once
	closeErr  error
}

func (w *watched) Read(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	stop := w.turns.watch(w.stall, w.cancel)
	n, err := w.r.Read(p)
	if stalled := !stop(); stalled && err != nil && err != io.EOF {
		return n, fmt.Errorf("objstore: %s %w: the backend handed over nothing "+
			"for %v: %w", w.what, ErrStalled, w.stall, err)
	}
	return n, err
}

// Close ends the read once, the watchdog's context with it.
func (w *watched) Close() error {
	w.closeOnce.Do(func() {
		w.cancel()
		w.closeErr = w.r.Close()
	})
	return w.closeErr
}

// ReadAt answers the bytes of o from offset off, at most n of them: fewer at
// the end of the object, and none — without asking the backend — at or past
// it.
//
// CHECKED FOR ITS LENGTH ONLY: a page cannot be checked against the whole
// object's digest. A page not the length the row's size implies is
// [ErrCorrupt], as is a LAST page with a byte after it (an object longer than
// its row); otherwise it is whatever the backend holds there. Bounded as
// [Store.Open] is, by the budget of every byte up to the page's end, since a
// backend with no ranged read (the broker's) walks to the offset inside the
// open.
func (s *Store) ReadAt(ctx context.Context, o Object, off, n int64) ([]byte, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if off < 0 || n < 0 {
		return nil, fmt.Errorf("objstore: a read of %d bytes at offset %d", n, off)
	}
	end := min(off+n, o.Size)
	if off >= end {
		return []byte{}, nil
	}
	want := end - off
	// THE LAST PAGE ASKS FOR ONE BYTE MORE THAN THE ROW SAYS IS THERE.
	// Every backend caps its answer at the range it was asked for, so a
	// page that asked for exactly `want` could never see an object held
	// longer than its row; a range running past the end is answered short
	// ([Backend.Get]), so on a sound object the probe costs nothing. An
	// interior page asks for its own range: the byte after it is the
	// object's next one, which proves nothing.
	ask := want
	if end == o.Size {
		ask++
	}
	ctx, cancel, t := withBudget(ctx, ReadBudget(off+ask))
	body, err := s.begin(ctx, cancel, t, o.Key.Name(), off, ask, s.reads(plain))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("objstore: read %s: %w", o.Key, err)
	}
	r := &watched{ctx: ctx, cancel: cancel, r: body, what: o.Key.String(), stall: s.stall, turns: t}
	defer func() { _ = r.Close() }()
	// ONE BYTE PAST THE PAGE, so a backend answering more than the page —
	// the probe's byte, or one that ignored its range — is caught rather
	// than cut to fit.
	page, err := io.ReadAll(io.LimitReader(r, want+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("objstore: read %s at %d: %w", o.Key, off, err)
	case int64(len(page)) > want && end == o.Size:
		return nil, fmt.Errorf("%w: %s holds more than the %d bytes its row says it has",
			ErrCorrupt, o.Key, o.Size)
	case int64(len(page)) != want:
		return nil, fmt.Errorf("%w: %s answered %d bytes at %d, and its row says %d are there",
			ErrCorrupt, o.Key, len(page), off, want)
	}
	return page, nil
}

// Stat answers what is held under k — for the collector's audit and the
// backup, each of which checks that an object a required table names is
// there.
func (s *Store) Stat(ctx context.Context, k Key) (Info, error) {
	found, err := s.looks(ctx, k.Name())
	if err != nil {
		return Info{}, fmt.Errorf("objstore: stat %s: %w", k, err)
	}
	return found.info, nil
}

// Ranged reports whether the objects are in one backend, which can list a range
// of its names in order ([Ranged]) — whether [Store.ListKeys] can answer at all.
func (s *Store) Ranged() bool {
	at, alone := s.alone()
	_, ok := at.Backend.(Ranged)
	return alone && ok
}

// ListKeys hands visit every object the store holds whose key comes after
// after — the zero key: from the first — and at or before through, in key
// order ([Key.Compare]), with what the backend lists of it; a name in the range
// that is not a key the store would have written is passed over, as the
// collector passes it over.
//
// THE ORDER IS CHECKED, NOT TRUSTED: a backend that hands back a name at or
// before one it already handed back, or outside the range, fails the listing
// with [ErrUnordered] — every caller reads an object missing from a range as
// one the store does not hold, so a listing that broke its order would have
// it read objects the store holds as lost. A backend that is not [Ranged]
// answers ErrUnordered at once, and so do objects in several.
func (s *Store) ListKeys(ctx context.Context, after, through Key, visit func(Key, Info) error) error {
	at, alone := s.alone()
	if !alone {
		return fmt.Errorf("%w: the objects are being moved, and are in several backends until then", ErrUnordered)
	}
	r, ok := at.Backend.(Ranged)
	if !ok {
		return fmt.Errorf("%w: this backend keeps no order", ErrUnordered)
	}
	// EVERY KEY'S NAME SORTS AFTER THE NAMESPACE ITSELF, which is a proper
	// prefix of it — so from there is from the first key, past every name
	// outside the namespace that sorts before it.
	prev := Namespace
	if !after.IsZero() {
		prev = after.Name()
	}
	last := through.Name()
	return r.ListRange(ctx, prev, last, func(info Info) error {
		if info.Name <= prev || info.Name > last {
			return fmt.Errorf("%w: %q came after %q, in a listing through %q",
				ErrUnordered, info.Name, prev, last)
		}
		prev = info.Name
		if k, err := KeyOfName(info.Name); err == nil {
			return visit(k, info)
		}
		return nil
	})
}

// Delete removes k's object from wherever it is. Deleting what is not there is
// not an error.
func (s *Store) Delete(ctx context.Context, k Key) error {
	var failed []error
	for _, p := range s.keeping.Kept().each() {
		failed = append(failed, p.Backend.Delete(ctx, k.Name()))
	}
	if err := errors.Join(failed...); err != nil {
		return fmt.Errorf("objstore: delete %s: %w", k, err)
	}
	return nil
}

// BatchDeletes reports whether the objects are in one backend, which can delete
// many in one request ([BatchDeleter]) — whether [Store.DeleteKeys] can answer
// at all.
func (s *Store) BatchDeletes() bool {
	at, alone := s.alone()
	_, ok := at.Backend.(BatchDeleter)
	return alone && ok
}

// DeleteKeys removes the objects of keys — at most [MaxDeleteBatch] — in one
// batch deletion, answering how many the store says it removed: all of them
// when err is nil; all but the names a [*DeleteBatchError] gives when the store
// answered name by name; and none it can count otherwise — for [ErrNoBatch], a
// store that refused the request, a backend with no such verb or objects in
// several, none at all. Deleting what is not there is not an error.
func (s *Store) DeleteKeys(ctx context.Context, keys []Key) (int, error) {
	in, alone := s.alone()
	if !alone {
		return 0, fmt.Errorf("%w: the objects are being moved, and are in several backends until then", ErrNoBatch)
	}
	b, ok := in.Backend.(BatchDeleter)
	if !ok {
		return 0, fmt.Errorf("%w: this backend deletes one name a request", ErrNoBatch)
	}
	if len(keys) > MaxDeleteBatch {
		return 0, fmt.Errorf("objstore: a batch deletion of %d objects, past the %d one takes",
			len(keys), MaxDeleteBatch)
	}
	if len(keys) == 0 {
		return 0, nil
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.Name()
	}
	err := b.DeleteBatch(ctx, names)
	if err == nil {
		return len(keys), nil
	}
	var refused *DeleteBatchError
	if errors.As(err, &refused) {
		return len(keys) - len(refused.Failed), fmt.Errorf("objstore: delete %d objects: %w", len(keys), err)
	}
	return 0, fmt.Errorf("objstore: delete %d objects: %w", len(keys), err)
}
