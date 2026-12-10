package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A WHOLE ARCHIVE WHOSE TEXT THE BOX GOT WRONG FALLS BACK TO THE TRIMMED ONE.
// A scrub that finds more text inline than the box bounded ([textPastError])
// refuses it after its first readings, before writing a byte. The trimmed
// archive's size is known and its plaintext is the whole one's less what the
// trim cut, so the take prices its scrub at the paces it measured of the
// whole one's (the box's reads, and the rest), unrounded, and takes it where
// the deadline holds that ([sandbox.CarryFellBack]); else it is refused as
// before ([sandbox.CarryNoTime]). One still running at the deadline ends
// there as any take ([sandbox.CarryOverran]); one failing otherwise is
// refused ([sandbox.CarryRefused]). Waits, wire and row are any take's: the
// outcome stamps the archive kept.

// textKept is the most text r's takes keep inline ([Runner.keptText]).
func (r *Runner) textKept() int64 {
	if r.keptText > 0 {
		return r.keptText
	}
	return executorkeep.SessionMaxBytes
}

// boxReads is what a take's reads of its box's archives took: the bytes read,
// and the time spent inside the box's reads, on now's clock.
type boxReads struct {
	now func() time.Time

	mu    sync.Mutex
	bytes int64
	took  time.Duration
}

// timed is body with each of its reads counted in r.
func (r *boxReads) timed(body io.ReadCloser) io.ReadCloser {
	return &timedRead{ReadCloser: body, reads: r}
}

// seen is what r has counted.
func (r *boxReads) seen() (int64, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bytes, r.took
}

// timedRead is a box's archive whose reads [boxReads] counts.
type timedRead struct {
	io.ReadCloser
	reads *boxReads
}

func (t *timedRead) Read(p []byte) (int, error) {
	began := t.reads.now()
	n, err := t.ReadCloser.Read(p)
	took := t.reads.now().Sub(began)
	t.reads.mu.Lock()
	t.reads.bytes += int64(n)
	t.reads.took += took
	t.reads.mu.Unlock()
	return n, err
}

// fallbackPrice is what a take measured of a whole archive's scrub up to its
// refusal, and the trimmed archive it would scrub in its place.
type fallbackPrice struct {
	// readBytes and readTook are the box's reads of the whole archive, both
	// readings; scrubTook the rest of its scrub; wholePlain one reading's
	// plaintext.
	readBytes  int64
	readTook   time.Duration
	scrubTook  time.Duration
	wholePlain int64
	// cutArchive and cutPlain are the trimmed archive's size and plaintext.
	cutArchive, cutPlain int64
}

// priceOf is the price of falling back from whole, whose scrub read plain
// bytes of plaintext a reading and took scrubbed beside what reads counted of
// the box, to cut: its plaintext the whole one's less what its trim cut.
func priceOf(reads *boxReads, scrubbed time.Duration, plain int64, cut sandbox.SessionArchive) fallbackPrice {
	readBytes, readTook := reads.seen()
	return fallbackPrice{readBytes: readBytes, readTook: readTook, scrubTook: max(scrubbed-readTook, 0),
		wholePlain: plain, cutArchive: cut.Size,
		cutPlain: max(plain-(cut.Trim.RecordBytes-cut.Trim.KeptBytes), 0)}
}

// need is the trimmed archive's scrub at the whole one's paces: its archive
// read twice at the box's, its plaintext at the scrub's. False where a pace
// was not measured (no byte read, no plaintext), which prices nothing.
func (p fallbackPrice) need() (time.Duration, bool) {
	if p.readBytes <= 0 || p.wholePlain <= 0 {
		return 0, false
	}
	reads := float64(p.readTook) * float64(2*p.cutArchive) / float64(p.readBytes)
	scrub := float64(p.scrubTook) * float64(p.cutPlain) / float64(p.wholePlain)
	return time.Duration(reads + scrub), true
}

// paces are the box's read pace and the scrub's, in bytes a second: zero
// where one took no time.
func (p fallbackPrice) paces() (read, scrub float64) {
	if p.readTook > 0 {
		read = float64(p.readBytes) / p.readTook.Seconds()
	}
	if p.scrubTook > 0 {
		scrub = float64(p.wholePlain) / p.scrubTook.Seconds()
	}
	return read, scrub
}

// fallbackTry is a take's fall back from a whole archive its scrub refused
// for its text ([textPastError]) to the trimmed one beside it.
type fallbackTry struct {
	price fallbackPrice
	need  time.Duration
	// left is the take's time left once the whole archive was refused; held
	// says the take has a deadline at all.
	left time.Duration
	held bool
	// refused is the whole archive's refusal.
	refused *textPastError
}

// tryFallback is the price of falling back, at now, from the refusal of a whole
// archive to cut, and whether ctx's deadline holds it: always, for a take
// with none.
func tryFallback(ctx context.Context, now time.Time, refused *textPastError, price fallbackPrice) (fallbackTry, bool) {
	try := fallbackTry{price: price, refused: refused}
	need, priced := price.need()
	try.need = need
	deadline, held := ctx.Deadline()
	try.held = held
	if held {
		try.left = deadline.Sub(now)
	}
	return try, priced && (!held || need <= try.left)
}

// openCut opens the trimmed archive cut as its take sized it, refused where
// the box's file is no longer that size.
func openCut(ctx context.Context, box sandbox.Sandbox, cut sandbox.SessionArchive) (io.ReadCloser, error) {
	body, size, err := box.OpenTail(ctx, cut.Path, cut.Size)
	if err != nil {
		return nil, err
	}
	if size != cut.Size {
		_ = body.Close()
		return nil, fmt.Errorf("executor: the trimmed archive is %d bytes, not the %d its take sized", size, cut.Size)
	}
	return body, nil
}

// fallbackEnded is what came of a fall back that tried the trimmed archive,
// err being its open's or its scrub's: nil, kept; the take's deadline passed,
// overran; any other, refused, which the take's refusal says as any take's.
func fallbackEnded(ctx context.Context, err error) sandbox.CarryFallback {
	switch {
	case err == nil:
		return sandbox.CarryFellBack
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return sandbox.CarryOverran
	}
	return sandbox.CarryRefused
}

// logFallback says what came of a take's fall back (executor_session_carry_fallback).
func (r *Runner) logFallback(ctx context.Context, whole, cut sandbox.SessionArchive, try fallbackTry,
	outcome sandbox.CarryFallback, err error) {

	read, scrub := try.price.paces()
	attrs := []any{"harness", r.harness.Name(), "session", whole.SessionID, "reason", string(outcome),
		"estimate_room_bytes", wholeTextRoom(), "text_bytes", try.refused.inline, "text_max_bytes", try.refused.most,
		"archive_bytes", whole.Size, "trimmed_bytes", cut.Size, "trimmed_plain_bytes", try.price.cutPlain,
		"read_bytes_per_second", read, "scrub_bytes_per_second", scrub, "need_seconds", try.need.Seconds()}
	if try.held {
		attrs = append(attrs, "left_seconds", try.left.Seconds())
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	log.WarnContext(ctx, "executor_session_carry_fallback", attrs...)
}
