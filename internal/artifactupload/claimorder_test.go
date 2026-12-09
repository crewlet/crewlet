package artifactupload_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/coord"
)

// ---- a closed record answers; the lease's tenure orders claims ----------- //

// A RETRY OF A PUBLISH THAT CLOSED ITS RECORD IS ANSWERED FROM ITS OUTCOME,
// whoever still holds the lease: the run that landed it is still deleting what
// its version does not name, or its node died after it answered. The retry
// asks no lease and is answered with the landed version, on an upload and on
// the publish's own reservation alike, never told its key is reused (which
// sends the caller to upload and publish again) nor that it is still running.
//
// Mutation: ask the lease before a closed record's outcome, in newRun or in
// takeStage, and the retry is refused while the finished run holds it.
func TestARetryOfAClosedPublishIsAnsweredFromItsOutcome(t *testing.T) {
	t.Parallel()
	for name, upload := range map[string]bool{"an upload": true, "its own reservation": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			ctx := t.Context()
			id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
			c := h.person("ada", h.opKey("publish"))
			req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
			if upload {
				req.Upload = h.upload(h.person("ada", h.opKey("upload")), id,
					map[string]string{"a.txt": "uploaded"})
				req.Files = append(req.Files, artifactupload.FileSpec{Path: "a.txt", Upload: true})
			}
			landed, _, err := h.svc.Publish(ctx, c, req)
			if err != nil {
				t.Fatalf("premise: the first attempt answered %v", err)
			}
			if err := artifactupload.HoldPublishLease(ctx, h.svc, c, req); err != nil {
				t.Fatalf("premise: hold the finished run's lease: %v", err)
			}
			got, _, err := h.svc.Publish(ctx, c, req)
			if err != nil || got.Number != landed.Number || got.VersionID != landed.VersionID {
				t.Errorf("the retry beside the finished run's lease answered version %d, %v; want the landed "+
					"version %d", got.Number, err, landed.Number)
			}
		})
	}
}

// AN OPEN UPLOAD WHOSE LEASE A PUBLISH HOLDS IS STILL RUNNING to another: that
// publish is about to claim it, and its answer decides the upload, so the
// other is told to send its request again once it has, never that the upload
// is used (which sends its caller to upload again, a second operation).
//
// Mutation: answer an open upload's busy lease as claimed by another publish.
func TestAnOpenUploadWhoseLeaseAPublishHoldsIsStillRunning(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
		Upload: h.upload(h.person("ada", h.opKey("upload")), id, map[string]string{"a.txt": "uploaded"}),
		Files:  []artifactupload.FileSpec{{Path: "a.txt", Upload: true}}}
	if err := artifactupload.HoldPublishLease(ctx, h.svc, h.person("ada", h.opKey("holder")), req); err != nil {
		t.Fatalf("premise: hold the upload's lease: %v", err)
	}
	if _, _, err := h.svc.Publish(ctx, h.person("ada", h.opKey("other")), req); !errors.Is(err,
		artifactupload.ErrStillRunning) {
		t.Errorf("a publish of the open upload whose lease another holds answered %v, want it still "+
			"running", err)
	}
}

// heldAcquire is leases with the first claim the store grants held until
// released: a run holding its finalize lease that has yet to claim its record.
type heldAcquire struct {
	artifactupload.Leases
	once               sync.Once
	acquired, released chan struct{}
}

func newHeldAcquire(leases artifactupload.Leases) *heldAcquire {
	return &heldAcquire{Leases: leases, acquired: make(chan struct{}), released: make(chan struct{})}
}

func (l *heldAcquire) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (
	*coord.Lease, coord.Refusal, error) {
	lease, refusal, err := l.Leases.TryAcquire(ctx, resource, opts)
	if lease != nil {
		l.once.Do(func() {
			close(l.acquired)
			<-l.released
		})
	}
	return lease, refusal, err
}

// stalled starts publish on node and answers once its run holds its lease
// and has yet to claim, with a release that lets it claim and answers what
// it came to.
func stalled(t *testing.T, leases *heldAcquire, publish func() error) (release func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- publish() }()
	select {
	case <-leases.acquired:
	case err := <-done:
		t.Fatalf("premise: the publish answered %v before it held its lease", err)
	}
	return func() error { close(leases.released); return <-done }
}

// A RUN NEVER TAKES A RECORD FROM A LATER TENURE: it holds its finalize lease
// and stalls before its claim while the store lets the lease lapse; a retry
// takes the lease, under a later tenure, and claims the upload. The stalled
// run, its own clock still inside its window, then reaches the record: it is
// refused, writes nothing, and the retry lands.
//
// Mutation: let a takeover ignore the record's tenure, and the stalled run
// takes the record from the retry, whose every write is then refused.
func TestARunNeverTakesARecordFromALaterTenure(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	c := h.person("ada", h.opKey("publish"))
	up := h.upload(c, id, map[string]string{"notes.txt": "first notes"})
	req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch, Upload: up,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
	leases := newHeldAcquire(newRenewals(h, h.clock.Now().Add(caseTTL), unanswered))
	deps := h.deps
	frozen := h.clock.Now()
	deps.Leases, deps.FinalizeTTL = leases, caseTTL
	deps.Monotonic = func() time.Time { return frozen }
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	release := stalled(t, leases, func() error {
		_, _, err := node.Publish(context.WithoutCancel(ctx), c, req)
		return err
	})
	h.clock.advance(caseTTL)
	retry := h.paused(func() error {
		_, _, err := h.svc.Publish(context.WithoutCancel(ctx), c, req)
		return err
	})
	before, rev, err := h.fleet.UploadRecord(ctx, up)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); !errors.Is(err, artifactupload.ErrFinalizeLapsed) {
		t.Errorf("the run whose lease a later tenure took answered %v, want its claim lapsed", err)
	}
	if after, revAfter, err := h.fleet.UploadRecord(ctx, up); err != nil || revAfter != rev ||
		string(after) != string(before) {
		t.Errorf("the stalled run wrote the record the retry holds (%v):\n%s\nthe retry had it:\n%s", err,
			after, before)
	}
	if err := retry(); err != nil {
		t.Fatalf("the retry holding the later tenure answered %v, want its version landed", err)
	}
	if got := h.file(h.version(id, 2), "notes.txt"); got != "first notes" {
		t.Errorf("the landed version's notes read %q", got)
	}
}

// A RUN PAST ITS LEASE NEVER TAKES A RECORD UP: an earlier attempt's node died
// with the upload claimed; a retry holds the lease and stalls before its
// claim until its own window has passed. Reaching the record, it is refused
// and writes nothing, so the next retry, under a live lease, takes it up and
// lands.
//
// Mutation: let a takeover skip the run's fence, and the lapsed run takes the
// record up past its lease.
func TestARunPastItsLeaseNeverTakesARecordUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	c := h.person("ada", h.opKey("publish"))
	up := h.upload(c, id, map[string]string{"notes.txt": "first notes"})
	req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch, Upload: up,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
	if err := artifactupload.ClaimUpload(ctx, h.svc, c, req); err != nil {
		t.Fatalf("premise: claim the upload as a run whose node died: %v", err)
	}
	h.clock.advance(finalizeTTL)
	leases := newHeldAcquire(newRenewals(h, h.clock.Now().Add(caseTTL), unanswered))
	deps := h.deps
	deps.Leases, deps.FinalizeTTL = leases, caseTTL
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	release := stalled(t, leases, func() error {
		_, _, err := node.Publish(context.WithoutCancel(ctx), c, req)
		return err
	})
	h.clock.advance(caseTTL)
	before, rev, err := h.fleet.UploadRecord(ctx, up)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); !errors.Is(err, artifactupload.ErrFinalizeLapsed) {
		t.Errorf("the run past its lease answered %v, want its claim lapsed", err)
	}
	if after, revAfter, err := h.fleet.UploadRecord(ctx, up); err != nil || revAfter != rev ||
		string(after) != string(before) {
		t.Errorf("the run past its lease wrote the record (%v):\n%s\nthe node that died left it:\n%s", err,
			after, before)
	}
	if got, _, err := h.svc.Publish(ctx, c, req); err != nil || got.Number != 2 {
		t.Errorf("the next retry answered version %d, %v; want it landed", got.Number, err)
	}
}

// heldCreation is reservations with the first record a run creates held, once
// written, until released: a run that made its stage and has yet to store a
// byte under it.
type heldCreation struct {
	artifactupload.Reservations
	once              sync.Once
	created, released chan struct{}
}

func (r *heldCreation) SwapUploadRecord(ctx context.Context, upload string, value []byte, revision uint64) (
	uint64, error) {
	wrote, err := r.Reservations.SwapUploadRecord(ctx, upload, value, revision)
	if revision == 0 && wrote != 0 {
		r.once.Do(func() {
			close(r.created)
			<-r.released
		})
	}
	return wrote, err
}

// pausedAt starts publish and answers once it reads the version it carries
// on, its stage decided and not yet written, with a resume that lets it go on
// and the channel its answer arrives on.
func pausedAt(t *testing.T, h *harness, publish func() error) (resume func(), done <-chan error) {
	t.Helper()
	entered, cont, answered := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	h.during(func() { close(entered); <-cont })
	go func() { answered <- publish() }()
	select {
	case <-entered:
	case err := <-answered:
		t.Fatalf("premise: the publish answered %v before it decided its stage", err)
	}
	return func() { close(cont) }, answered
}

// A STAGE NOBODY MADE IS CLAIMED BY TENURE TOO: two attempts of a publish
// naming no upload both find its reservation missing, the earlier one's lease
// lapsing first. Past its lease, the earlier one creates nothing; inside its
// window on its own clock (a suspended host), it creates the stage first, and
// the later one's creation loses and takes the stage up under its later
// tenure. Either way the later one lands and the earlier one answers an
// outcome it cannot establish.
//
// Mutation: let the creation skip run.succeeds, and the lapsed attempt makes
// the stage; refuse a lost creation instead of taking it up, and the attempt
// holding the live lease fails.
func TestAStageNobodyMadeIsClaimedByTenureToo(t *testing.T) {
	t.Parallel()
	for name, suspended := range map[string]bool{"past its lease": false, "on a suspended host": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			ctx := t.Context()
			id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
			c := h.person("ada", h.opKey("publish"))
			req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("first notes")}}}
			stage, err := artifactupload.PublishStage(c, req)
			if err != nil {
				t.Fatal(err)
			}
			held := &heldCreation{Reservations: h.deps.Reservations, created: make(chan struct{}),
				released: make(chan struct{})}
			deps := h.deps
			deps.Reservations = held
			deps.Leases, deps.FinalizeTTL = newRenewals(h, h.clock.Now().Add(caseTTL), unanswered), caseTTL
			if suspended {
				frozen := h.clock.Now()
				deps.Monotonic = func() time.Time { return frozen }
			} else {
				close(held.released)
			}
			node, err := artifactupload.New(deps)
			if err != nil {
				t.Fatal(err)
			}
			publish := func(s *artifactupload.Service) func() error {
				return func() error {
					_, _, err := s.Publish(context.WithoutCancel(ctx), c, req)
					return err
				}
			}
			resumeEarlier, earlier := pausedAt(t, h, publish(node))
			h.clock.advance(caseTTL)
			resumeLater, later := pausedAt(t, h, publish(h.svc))
			resumeEarlier()
			if suspended {
				select {
				case <-held.created:
				case err := <-earlier:
					t.Fatalf("premise: the earlier attempt answered %v before it made the stage", err)
				}
				resumeLater()
				if err := <-later; err != nil {
					t.Errorf("the attempt whose creation lost to an earlier tenure answered %v, want it landed", err)
				}
				close(held.released)
				if err := <-earlier; !errors.Is(err, artifactupload.ErrFinalizeLapsed) {
					t.Errorf("the earlier attempt answered %v, want its claim lapsed", err)
				}
			} else {
				if err := <-earlier; !errors.Is(err, artifactupload.ErrFinalizeLapsed) {
					t.Errorf("the attempt past its lease answered %v, want its claim lapsed", err)
				}
				if raw, _, err := h.fleet.UploadRecord(ctx, stage); err != nil || raw != nil {
					t.Errorf("the attempt past its lease made the stage (%v):\n%s", err, raw)
				}
				resumeLater()
				if err := <-later; err != nil {
					t.Errorf("the attempt holding the live lease answered %v, want it landed", err)
				}
			}
			if got := h.file(h.version(id, 2), "notes.txt"); got != "first notes" {
				t.Errorf("the landed version's notes read %q", got)
			}
		})
	}
}
