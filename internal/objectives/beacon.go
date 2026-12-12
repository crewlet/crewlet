package objectives

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/words"
)

// ReadyOutcome is how a frame ended, as the viewer's browser reports it.
type ReadyOutcome string

const (
	// ReadyOK is a frame whose page said its bridge hello.
	ReadyOK ReadyOutcome = "ready"

	// ReadyFailed is a frame that failed to load, or whose page never said
	// hello before the dashboard gave up on it.
	ReadyFailed ReadyOutcome = "failed"
)

// ReadyOutcomes are every outcome a report may carry, the closed set of the
// `outcome` attribute of [metrics.ArtifactsReadyDuration].
var ReadyOutcomes = []ReadyOutcome{ReadyOK, ReadyFailed}

// Valid reports whether o is an outcome a report may carry.
func (o ReadyOutcome) Valid() bool { return slices.Contains(ReadyOutcomes, o) }

// The beacon's abuse limits.
const (
	// ReadyReportsPerSecond is the sustained rate of reports one credential
	// may send: ONE A SECOND, well past any person's rate of opening
	// artifacts (each report needs a frame, and each frame a ticket the
	// viewer asked for), and low enough that one credential's reports
	// cannot outweigh a busy node's real traffic within an hour.
	ReadyReportsPerSecond = 1

	// ReadyReportsBurst is how many reports one credential may send at once:
	// thirty, a dashboard reopening every frame it had open after a
	// reconnect.
	ReadyReportsBurst = 30

	// MaxRememberedFrames bounds the frames whose report this node
	// remembers, each until its ticket ends: 65 536, a few megabytes, an
	// hour of a thousand people each opening a frame a minute. Past it a
	// report is refused for a moment rather than remembered loosely, since
	// a frame counted twice skews the objective and a report dropped does
	// not.
	MaxRememberedFrames = 1 << 16

	// maxViewers bounds the credentials whose buckets are kept. Past it,
	// every bucket that has refilled is dropped, which changes no answer: a
	// full bucket and an absent one admit alike.
	maxViewers = 4096
)

// ErrReported refuses a second report of one frame: each frame is one event.
var ErrReported = errors.New("objectives: this frame's readiness was already reported")

// ErrImplausible refuses a report whose numbers could not have been measured:
// a time longer than the frame has existed, a negative time, an outcome
// outside the closed set, or a frame whose ticket has ended.
var ErrImplausible = errors.New("objectives: the report could not have been measured")

// Throttled refuses a report past the beacon's limits, naming when one will be
// admitted again.
type Throttled struct {
	RetryAfter time.Duration
}

func (e *Throttled) Error() string {
	return fmt.Sprintf("objectives: too many readiness reports; send the next in %s",
		e.RetryAfter.Round(time.Millisecond))
}

// ReadyReport is one frame's ready time, as the dashboard reported it and the
// API bound it to a frame this fleet minted.
type ReadyReport struct {
	// Viewer is the credential the frame was minted for, whose limits the
	// report is held to.
	Viewer string

	// Frame identifies the frame (its bridge nonce): one report per frame.
	Frame string

	// Expires is the frame's ticket's expiry, stamped where it was minted at
	// most [artifacts.TicketLifetime] after the mint (ADR-0203). No frame
	// measures a time longer than it has existed, and none is remembered
	// past its ticket.
	Expires fleettime.Deadline

	// Outcome is how the frame ended and Elapsed how long after its ticket
	// was minted, by the browser's clock.
	Outcome ReadyOutcome
	Elapsed time.Duration
}

// Beacon admits the browser-reported ready times into the meter.
//
// SAFE FOR CONCURRENT USE. Its memory is per node: a frame reported to two
// nodes is counted once on each, which the per-credential limit bounds and
// which a fleet-wide set would cost a coordination write per page view to
// prevent.
type Beacon struct {
	meter *Meter
	// clock is the fleet's time a ticket's expiry is judged on, held to
	// iam.WindowClockErr as its mint was; now times the buckets alone.
	clock fleettime.Clock
	now   func() time.Time

	// maxFrames is [MaxRememberedFrames], held on the beacon so a test can
	// reach the bound without remembering sixty-five thousand frames.
	maxFrames int

	mu sync.Mutex
	// frames are the reported frames by nonce, each until its ticket's
	// expiry passes: node memory, judged on clock like the report was.
	frames  map[string]fleettime.Deadline
	viewers map[string]*bucket
}

// bucket is one credential's token bucket: tokens held at last.
type bucket struct {
	tokens float64
	last   time.Time
}

// NewBeacon builds the beacon over meter, judging each report's ticket on
// clock, the fleet's time its ticket was minted on (the engine's FleetTime()),
// and timing each credential's bucket on now (nil is UTC wall time).
func NewBeacon(meter *Meter, now func() time.Time, clock fleettime.Clock) (*Beacon, error) {
	switch {
	case meter == nil:
		return nil, errors.New("objectives: the beacon needs the meter its reports are counted into")
	case clock.IsZero():
		return nil, errors.New("objectives: NewBeacon's clock is unset; pass the engine's FleetTime()")
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Beacon{meter: meter, clock: clock.WithinAtMost(iam.WindowClockErr), now: now,
		maxFrames: MaxRememberedFrames, frames: map[string]fleettime.Deadline{},
		viewers: map[string]*bucket{}}, nil
}

// Accept admits one report and counts it: into `crewlet.artifacts.ready.duration`
// by its outcome, and into the meter as one [ArtifactReady] event. It refuses
// an implausible report ([ErrImplausible]), a frame already reported
// ([ErrReported]) and a credential past its rate ([Throttled]), counting
// nothing for any of them.
func (b *Beacon) Accept(r ReadyReport) error {
	now, fleet := b.now(), b.clock.Pinned()
	switch {
	case strings.TrimSpace(r.Viewer) == "" || strings.TrimSpace(r.Frame) == "":
		return fmt.Errorf("%w: it names no viewer or no frame", ErrImplausible)
	case !r.Outcome.Valid():
		return fmt.Errorf("%w: outcome %q is not one of %s", ErrImplausible, r.Outcome, words.Or(ReadyOutcomes))
	case r.Elapsed < 0:
		return fmt.Errorf("%w: a negative time", ErrImplausible)
	case r.Expires.Passed(fleet):
		return fmt.Errorf("%w: the frame's ticket has ended", ErrImplausible)
	case r.Elapsed > longestElapsed(r.Expires, fleet):
		return fmt.Errorf("%w: %s is longer than the frame has existed", ErrImplausible, r.Elapsed)
	}

	b.mu.Lock()
	if _, seen := b.frames[r.Frame]; seen {
		b.mu.Unlock()
		return ErrReported
	}
	if wait := b.roomFor(fleet); wait > 0 {
		b.mu.Unlock()
		return &Throttled{RetryAfter: wait}
	}
	if wait := b.take(r.Viewer, now); wait > 0 {
		b.mu.Unlock()
		return &Throttled{RetryAfter: wait}
	}
	b.frames[r.Frame] = r.Expires
	b.mu.Unlock()

	if b.meter.rec != nil {
		b.meter.rec.Observe(metrics.ArtifactsReadyDuration, r.Elapsed,
			metrics.Attrs{"outcome": string(r.Outcome)})
	}
	b.meter.Record(ArtifactReady, r.Elapsed, r.Outcome == ReadyOK)
	return nil
}

// longestElapsed is the longest an honest report of a frame whose ticket ends
// at expires can be, judged on fleet.
//
// THE LEAST TRUE TIME THE FRAME CAN HAVE EXISTED is the judge's earliest now
// less the mint's latest, and an expiry at most [artifacts.TicketLifetime]
// past that latest makes the lifetime less [fleettime.Deadline.Until] no
// shorter. The true time is at most that plus both edges' widths, the mint's
// and this judge's, each twice [iam.WindowClockErr], and an honest Elapsed,
// by the browser's clock from after the mint, is at most the true time.
func longestElapsed(expires fleettime.Deadline, fleet fleettime.Clock) time.Duration {
	return artifacts.TicketLifetime - expires.Until(fleet) + 4*iam.WindowClockErr
}

// roomFor makes room for one more remembered frame, forgetting every frame
// whose ticket has passed on fleet, and answers how long until there is room
// when every remembered frame's ticket is still live. Callers hold the lock.
func (b *Beacon) roomFor(fleet fleettime.Clock) time.Duration {
	if len(b.frames) < b.maxFrames {
		return 0
	}
	var first fleettime.Deadline
	for frame, expires := range b.frames {
		if expires.Passed(fleet) {
			delete(b.frames, frame)
			continue
		}
		if first.IsZero() {
			first = expires
		}
		first = first.Sooner(expires)
	}
	if len(b.frames) < b.maxFrames {
		return 0
	}
	return first.Until(fleet)
}

// take charges one report to viewer's bucket, answering how long until the
// bucket holds one when it is empty. Callers hold the lock.
func (b *Beacon) take(viewer string, now time.Time) time.Duration {
	if len(b.viewers) >= maxViewers {
		for v, k := range b.viewers {
			if refill(k, now) >= ReadyReportsBurst {
				delete(b.viewers, v)
			}
		}
	}
	k := b.viewers[viewer]
	if k == nil {
		k = &bucket{tokens: ReadyReportsBurst, last: now}
		b.viewers[viewer] = k
	}
	k.tokens, k.last = refill(k, now), now
	if k.tokens < 1 {
		return time.Duration((1 - k.tokens) / ReadyReportsPerSecond * float64(time.Second))
	}
	k.tokens--
	return 0
}

// refill is what k holds at now: its tokens at last plus the sustained rate
// since, never past the burst.
func refill(k *bucket, now time.Time) float64 {
	elapsed := now.Sub(k.last).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	return min(float64(ReadyReportsBurst), k.tokens+elapsed*ReadyReportsPerSecond)
}
