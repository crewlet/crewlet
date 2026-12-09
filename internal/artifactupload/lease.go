package artifactupload

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- a keyed finalize's lease -------------------------------------------- //

// finalizeLease is one keyed run's hold on its upload record
// ([coord.ClassUploadFinalize]): claimed before the run reads the record,
// renewed [coord.KeptRenewals] times a TTL on its own goroutine, and released
// once the run ends. The run counts on it only inside the window its last
// confirmed claim or renewal certified ([coord.ExclusiveThrough]), on this
// process's monotonic clock, and a silent store closes that window on its own.
type finalizeLease struct {
	leases   Leases
	mono     func() time.Time
	resource string
	owner    string
	ttl      time.Duration
	// every is the renewal interval, and the margin the window is held
	// short of the TTL by.
	every time.Duration

	end  context.CancelFunc
	done chan struct{}
	once sync.Once

	mu sync.Mutex
	// epoch is the tenure held, 0 once the store said it is not; through is
	// the end of the window the last confirmed claim or renewal certified.
	epoch   int64
	through time.Time
}

// holdFinalize claims record's finalize lease for one run, refused as busy
// while another run holds it, on the store's word. An error is UNKNOWN:
// nothing is claimed, and the caller is told to try again, never that a run
// holds it.
func (s *Service) holdFinalize(ctx context.Context, record string, busy error) (*finalizeLease, error) {
	l := &finalizeLease{
		leases: s.leases, mono: s.mono, resource: coord.UploadFinalizeResource(record),
		owner: s.holder + "/" + uuid.NewString(), ttl: s.ttl, every: s.ttl / coord.KeptRenewals,
		done: make(chan struct{}),
	}
	asked := l.mono()
	lease, refusal, err := s.leases.TryAcquire(ctx, l.resource, coord.AcquireOptions{
		// UNGATED: a finalize is no seat's, and a rolling upgrade must not
		// stall publishes behind an older node's seats.
		Owner: l.owner, TTL: l.ttl, Ungated: true,
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("artifactupload: claim upload %s for this publish: %w", record, err)
	case lease == nil:
		return nil, fmt.Errorf("%w (%s)", busy, refusal)
	}
	l.epoch, l.through = lease.Epoch, coord.ExclusiveThrough(asked, l.ttl, l.every)
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	l.end = end
	go l.hold(life)
	return l, nil
}

// stillRunning is the answer while another run holds record's finalize lease
// ([StillRunning]). ONE RENEWAL INTERVAL OF WAIT: the holder confirms its
// lease, or loses it, once an interval, so asking sooner finds the same
// holder, and a whole TTL would hold the caller back past an answer that came
// in the first interval; a holder that died is gone within the TTL, so a
// retry asks at most [coord.KeptRenewals] times in vain.
func (s *Service) stillRunning(record string) error {
	return &StillRunning{Record: record, RetryAfter: s.ttl / coord.KeptRenewals}
}

// hold renews the lease every interval until the run ends.
func (l *finalizeLease) hold(ctx context.Context) {
	defer close(l.done)
	tick := time.NewTicker(l.every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if ctx.Err() != nil || !l.beat(ctx) {
				return
			}
		}
	}
}

// beat renews the tenure once, each call bounded by one interval, reporting
// whether the run still holds it. A renewal the store refuses ends it: another
// run may have taken the record, so this one never claims it again. An
// unanswered one changes nothing; the window closes on its own.
func (l *finalizeLease) beat(ctx context.Context) bool {
	call, cancel := context.WithTimeout(ctx, l.every)
	defer cancel()
	l.mu.Lock()
	epoch := l.epoch
	l.mu.Unlock()
	asked := l.mono()
	renewed, err := l.leases.Renew(call, l.resource, l.owner, epoch, l.ttl)
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case err != nil:
		// A RENEWAL THE RUN'S END CANCELLED went unconfirmed by design.
		if ctx.Err() == nil {
			log.WarnContext(ctx, "artifact_upload_claim_unconfirmed", "resource", l.resource, "error", err.Error())
		}
	case renewed:
		l.through = coord.ExclusiveThrough(asked, l.ttl, l.every)
	default:
		l.epoch, l.through = 0, time.Time{}
		return false
	}
	return true
}

// tenure is the lease's epoch: the fencing token a claim records.
func (l *finalizeLease) tenure() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.epoch
}

// fence answers [ErrFinalizeLapsed] unless the run may still count on its
// lease: what a run asks before it writes the version.
func (l *finalizeLease) fence() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.epoch == 0 || !l.mono().Before(l.through) {
		return ErrFinalizeLapsed
	}
	return nil
}

// stop ends the renewals and gives the lease back, once, on a context no
// cancellation of the run reaches: a release the store does not answer lapses
// on its TTL.
func (l *finalizeLease) stop(ctx context.Context) {
	l.once.Do(func() {
		l.end()
		<-l.done
		l.mu.Lock()
		epoch := l.epoch
		l.mu.Unlock()
		if epoch == 0 {
			return
		}
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.every)
		defer cancel()
		if _, err := l.leases.Release(call, l.resource, l.owner, epoch); err != nil {
			log.WarnContext(ctx, "artifact_upload_claim_unreleased", "resource", l.resource, "error", err.Error())
		}
	})
}

// ---- an upload's window -------------------------------------------------- //

// openWindow opens upload's window for term: a lease the store ends
// ([coord.ClassUploadWindow]), never renewed. EACH ASKING OWNS ITS OWN, so an
// identical intent asking while one is open (a retry of one that wrote no
// record, or its twin in a race) is refused [coord.RefusedHeld] and keeps the
// open window as it is: a claim by the same owner would renew it, and a
// window retried into would end later than its intent said.
func (s *Service) openWindow(ctx context.Context, upload string, term time.Duration) error {
	lease, refusal, err := s.leases.TryAcquire(ctx, coord.UploadWindowResource(upload), coord.AcquireOptions{
		// UNGATED: an upload is no seat's.
		Owner: upload + "/" + uuid.NewString(), TTL: term, Ungated: true,
	})
	switch {
	case err != nil:
		return fmt.Errorf("artifactupload: open upload %s's window: %w", upload, err)
	case lease == nil && refusal != coord.RefusedHeld:
		return fmt.Errorf("artifactupload: open upload %s's window: the store refused it (%s)", upload, refusal)
	}
	return nil
}

// windowOpen reports whether upload's window is open on the store's word. An
// error is UNKNOWN, never a closed window.
func (s *Service) windowOpen(ctx context.Context, upload string) (bool, error) {
	lease, err := s.leases.Get(ctx, coord.UploadWindowResource(upload))
	if err != nil {
		return false, fmt.Errorf("artifactupload: read upload %s's window: %w", upload, err)
	}
	return lease != nil, nil
}

// windowLeft is how long upload's window has left, read on the store's clock
// ([coord.TimeLeft]); refused [ErrUploadExpired] once it has none.
func (s *Service) windowLeft(ctx context.Context, upload string) (time.Duration, error) {
	lease, err := s.leases.Get(ctx, coord.UploadWindowResource(upload))
	if err != nil {
		return 0, fmt.Errorf("artifactupload: read upload %s's window: %w", upload, err)
	}
	if lease == nil {
		return 0, fmt.Errorf("%w: %s", ErrUploadExpired, upload)
	}
	left, err := coord.TimeLeft(ctx, s.leases, coord.ClassUploadWindow)
	if err != nil {
		return 0, fmt.Errorf("artifactupload: read the store's clock for upload %s's window: %w", upload, err)
	}
	if d := left(*lease); d > 0 {
		return d, nil
	}
	return 0, fmt.Errorf("%w: %s", ErrUploadExpired, upload)
}
