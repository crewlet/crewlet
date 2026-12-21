package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A WHOLE ARCHIVE WHOSE TEXT THE BOX GOT WRONG FALLS BACK TO THE TRIMMED ONE
// WHERE THE TIME LEFT HOLDS IT AT THE PACES THE TAKE MEASURED, though not at
// the floor's (`fell_back`); is refused as too large where it does not
// (`no_time`); and ends at the deadline where the trimmed one's scrub is still
// running (`overran`); one whose trimmed archive changed size since the take
// sized it is refused (`refused`). The whole one's history before its
// compaction holds text the trim cut, and the case keeps a byte inline. The
// box's reads and spool advance the case's clock at its paces, and the time
// left is set as the whole archive's first reading is spooled.
//
// Mutation: price at the floor paces (`fell_back` goes red), ignore the time
// left (`no_time`), or leave an overrun (`overran`) or a refusal unsaid.
func TestAWholeArchiveWhoseTextTheBoxGotWrongFallsBackToTheTrimmedOne(t *testing.T) {
	t.Parallel()
	pack := packedWholeOf(t, wordyBeforeCompaction(t))
	// HALF WHAT THE FLOOR READ PACE PRICES THE TRIMMED ARCHIVE'S TWO READS AT,
	// a mebibyte a second, so that price alone is past it.
	left := time.Duration(int64(len(pack.trimmed)) * int64(time.Second) / (1 << 20))
	const fast = 1 << 30
	for name, c := range map[string]struct {
		readPace float64
		expire   bool
		grown    bool
		want     sandbox.CarryFallback
	}{
		"fits at the measured paces":    {readPace: fast, want: sandbox.CarryFellBack},
		"past the time left":            {readPace: 1 << 18, want: sandbox.CarryNoTime},
		"overruns once it is started":   {readPace: fast, expire: true, want: sandbox.CarryOverran},
		"grown since the take sized it": {readPace: fast, grown: true, want: sandbox.CarryRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clock := &takeClock{at: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)}
			ctx := &takeDeadline{Context: t.Context(), done: make(chan struct{})}
			box := &pacedBox{FakeSandbox: pack.boxed(pack.word), clock: clock, pace: c.readPace, ctx: ctx}
			box.cut = PathsFor(box).SessionCapture()
			switch {
			case c.expire:
				box.cutOpened = ctx.expire
			case c.grown:
				box.cutOpening = func() { box.Put(box.cut, string(pack.trimmed)+"\n") }
			}
			r := NewCodex()
			r.now, r.keptText = clock.now, 1
			spool := sandbox.SessionSpool{Dir: t.TempDir(), Give: func(int64) {},
				Rebuild: rebuildAnywhere,
				Take:    func(n int64) error { clock.advance(n, fast); return nil },
				Spooled: func() { ctx.leave(clock.now(), left) }}
			taken, err := r.TakeSession(ctx, box, sandbox.SessionTake{Spool: spool,
				MaxBytes: executorkeep.SessionKeptMaxBytes, Session: codexThread, MediaApart: true, KeepPaceMiB: 1})
			if err != nil || taken.Body == nil || taken.Fallback == nil {
				t.Fatalf("the take: %+v, %v", taken, err)
			}
			if taken.Archive.Path != wholeArchiveOf(box.cut) {
				t.Fatalf("the take read %s, want the whole archive", taken.Archive.Path)
			}
			_, readErr := io.Copy(io.Discard, taken.Body)
			_ = taken.Body.Close()
			got, kept := taken.Fallback()
			if got != c.want {
				t.Fatalf("the take's fall back is %q (%v), want %q", got, readErr, c.want)
			}
			switch c.want {
			case sandbox.CarryFellBack:
				if readErr != nil || kept.Path != box.cut || kept.Size != int64(len(pack.trimmed)) ||
					!kept.Trim.Trimmed() || kept.Trim.Whole != sandbox.WholeText {
					t.Errorf("the take kept %+v (%v), want the trimmed archive of %d bytes, whole refused for its "+
						"text", kept, readErr, len(pack.trimmed))
				}
			case sandbox.CarryNoTime, sandbox.CarryRefused:
				if !errors.Is(readErr, executorkeep.ErrSessionTooLarge) || kept.Path != "" {
					t.Errorf("the take ended %v, keeping %+v; want it refused as too large", readErr, kept)
				}
			case sandbox.CarryOverran:
				if !errors.Is(readErr, context.DeadlineExceeded) || kept.Path != "" {
					t.Errorf("the take ended %v, keeping %+v; want it ended at its deadline", readErr, kept)
				}
			}
		})
	}
}

// A TAKE CLOSED WHILE THE BOX STALLS ITS OPEN OF THE TRIMMED ARCHIVE ENDS AT
// ONCE: the open runs under the scrub's context, which the reader's close
// ends, never the take's alone, which would hold the close (and the fall
// back's word) until the take's deadline.
//
// Mutation: open the trimmed archive under the take's context, and the close
// waits on the stalled open; close without waiting for the stall, and the
// close is caught proving nothing.
func TestATakeClosedWhileTheBoxStallsItsTrimmedArchiveEndsAtOnce(t *testing.T) {
	t.Parallel()
	pack := packedWholeOf(t, wordyBeforeCompaction(t))
	left := time.Duration(int64(len(pack.trimmed)) * int64(time.Second) / (1 << 20))
	const fast = 1 << 30
	clock := &takeClock{at: time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)}
	ctx := &takeDeadline{Context: t.Context(), done: make(chan struct{})}
	defer ctx.expire()
	box := &pacedBox{FakeSandbox: pack.boxed(pack.word), clock: clock, pace: fast, ctx: ctx,
		cutStalled: make(chan struct{})}
	box.cut = PathsFor(box).SessionCapture()
	r := NewCodex()
	r.now, r.keptText = clock.now, 1
	spool := sandbox.SessionSpool{Dir: t.TempDir(), Give: func(int64) {},
		Rebuild: rebuildAnywhere,
		Take:    func(n int64) error { clock.advance(n, fast); return nil },
		Spooled: func() { ctx.leave(clock.now(), left) }}
	taken, err := r.TakeSession(ctx, box, sandbox.SessionTake{Spool: spool,
		MaxBytes: executorkeep.SessionKeptMaxBytes, Session: codexThread, MediaApart: true, KeepPaceMiB: 1})
	if err != nil || taken.Body == nil || taken.Fallback == nil {
		t.Fatalf("the take: %+v, %v", taken, err)
	}
	// THE TAKE'S OWN PROGRESS, never the wall clock, decides when it reached
	// the open: its whole archive's scrub is CPU work that a loaded shard
	// under -race can stretch past any bound, so the case waits for the stall
	// or for the take ending without it.
	select {
	case <-box.cutStalled:
	case <-taken.Body.(*takenBody).done:
		t.Fatal("the take ended without opening the trimmed archive")
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = taken.Body.Close()
		taken.Fallback()
	}()
	select {
	case <-closed:
	case <-time.After(10 * time.Second): //fixedwait:liveness
		t.Fatal("the take's close waited on the box's stalled open of the trimmed archive")
	}
	select {
	case <-box.cutStalled:
	default:
		t.Fatal("the take was closed before it opened the trimmed archive, so its close proved nothing")
	}
}

// wordyBeforeCompaction is the Codex fixture with 400 KB of words no
// redaction or payload rule matches added to an answer before its compaction,
// which a trim cuts: past what a spool's members may hold
// (executorkeep.SpoolMembersMostBytes), however it gzips.
func wordyBeforeCompaction(t *testing.T) []byte {
	t.Helper()
	words := make([]byte, 0, 400<<10)
	rng := rand.New(rand.NewPCG(1, 2))
	for len(words) < 400<<10 {
		for range 3 + rng.IntN(6) {
			words = append(words, byte('a'+rng.IntN(26)))
		}
		words = append(words, ' ')
	}
	const at = `"text":"SUMMARY-FROM-FAKE: `
	raw := codexFixture(t, "compaction-note-before.jsonl")
	if bytes.Count(raw, []byte(at)) != 1 {
		t.Fatalf("the fixture holds no one answer %s", at)
	}
	return bytes.Replace(raw, []byte(at), append([]byte(at), words...), 1)
}

// takeClock is a take's clock that the box's reads and its scrub's spool
// advance at the paces a case sets.
type takeClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *takeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// advance moves the clock on by n bytes at perSecond.
func (c *takeClock) advance(n int64, perSecond float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(time.Duration(float64(n) / perSecond * float64(time.Second)))
}

// takeDeadline is a take's context whose deadline is set on the case's clock
// once the whole archive is spooled ([takeDeadline.leave]), and which a case
// ends as a deadline does ([takeDeadline.expire]).
type takeDeadline struct {
	context.Context

	mu   sync.Mutex
	at   time.Time
	set  bool
	done chan struct{}
	once sync.Once
}

func (d *takeDeadline) Deadline() (time.Time, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.at, d.set
}

func (d *takeDeadline) Done() <-chan struct{} { return d.done }

func (d *takeDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// leave sets the deadline left past now, once.
func (d *takeDeadline) leave(now time.Time, left time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.set {
		d.at, d.set = now.Add(left), true
	}
}

func (d *takeDeadline) expire() { d.once.Do(func() { close(d.done) }) }

// pacedBox is a box whose reads advance clock at pace bytes a second and fail
// once ctx has ended, as a real box's stream does; cutOpening and cutOpened,
// where set, run as the take opens the trimmed archive at cut sized
// ([openSized]): before the open and after it. Where cutStalled is set, that
// open is closed on it and stalls until its own context ends.
type pacedBox struct {
	*sandbox.FakeSandbox
	clock      *takeClock
	pace       float64
	ctx        context.Context
	cut        string
	cutOpening func()
	cutOpened  func()
	cutStalled chan struct{}
}

func (b *pacedBox) paced(body io.ReadCloser) io.ReadCloser {
	return &pacedBody{ReadCloser: body, box: b}
}

func (b *pacedBox) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	sized := p == b.cut && n != math.MaxInt64
	if sized && b.cutOpening != nil {
		b.cutOpening()
	}
	if sized && b.cutStalled != nil {
		close(b.cutStalled)
		<-ctx.Done()
		return nil, 0, ctx.Err()
	}
	body, size, err := b.FakeSandbox.OpenTail(ctx, p, n)
	if err != nil {
		return nil, 0, err
	}
	if sized && b.cutOpened != nil {
		b.cutOpened()
	}
	return b.paced(body), size, nil
}

func (b *pacedBox) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	body, err := b.FakeSandbox.OpenFile(ctx, p)
	if err != nil {
		return nil, err
	}
	return b.paced(body), nil
}

// pacedBody is a [pacedBox]'s stream.
type pacedBody struct {
	io.ReadCloser
	box *pacedBox
}

func (p *pacedBody) Read(buf []byte) (int, error) {
	if err := p.box.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := p.ReadCloser.Read(buf)
	p.box.clock.advance(int64(n), p.box.pace)
	return n, err
}
