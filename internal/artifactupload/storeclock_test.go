package artifactupload_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
)

// ---- no node's clock decides a claim ------------------------------------ //

// These cases run a node whose clock stands two hours from the store's, the
// most two machines may stand apart before clock_skew is raised
// (objstore.AssumedClockSkew): the harness's clock is the store's, and
// [harness.nodeAt] builds the node.
const skew = 2 * objstore.AssumedClockSkew

// during runs fn as the next publish reads the version it carries on, once,
// while that publish's run holds its upload.
func (h *harness) during(fn func()) {
	h.mu.Lock()
	h.carried = fn
	h.mu.Unlock()
}

// paused starts publish and answers once its run holds its upload, with a
// release that lets it go on and answers what it came to.
func (h *harness) paused(publish func() error) (release func() error) {
	entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	h.during(func() { close(entered); <-resume })
	go func() { done <- publish() }()
	select {
	case <-entered:
	case err := <-done:
		h.t.Fatalf("the publish ended before its run held its upload: %v", err)
	}
	return func() error { close(resume); return <-done }
}

// A PUBLISH RETRIED ON A NODE AHEAD NEVER RUNS BESIDE THE FIRST, and one on a
// node behind is held only while the store holds the first: the claim is a
// lease the store keeps, never an instant one node stamped and another reads
// on its own clock, which a node ahead by more than the claim's window read as
// lapsed and ran the operation a second time.
func TestARetriedPublishRunsOnlyOnceTheStoreSaysTheFirstEnded(t *testing.T) {
	t.Parallel()
	for name, offset := range map[string]time.Duration{"two hours ahead": skew, "two hours behind": -skew} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
			c := h.person("ada", h.opKey("publish"))
			up := h.upload(c, created.Artifact, map[string]string{"notes.txt": "first notes"})
			req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
				Upload: up, Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
			other := h.nodeAt(offset)
			release := h.paused(func() error {
				_, _, err := h.svc.Publish(context.Background(), c, req)
				return err
			})
			if _, _, err := other.Publish(t.Context(), c, req); !errors.Is(err, artifactupload.ErrStillRunning) {
				t.Errorf("the retry beside a run the store holds answered %v, want it told to wait", err)
			}
			if err := release(); err != nil {
				t.Fatalf("the first run answered %v", err)
			}
			if got, _, err := other.Publish(t.Context(), c, req); err != nil || got.Number != 2 {
				t.Fatalf("the retry after the first ended answered version %d, %v; want its outcome", got.Number, err)
			}
		})
	}
}

// renewals is the store's leases on the harness's clock with each renewal of
// the one run holding through it answered as its case says (renew). settled
// closes once the run took in the answer to a renewal it asked with the clock
// at after or past it.
//
// THE NEXT CALL IS THE SIGNAL, never a call's own return: a run stamps a
// renewal's asking before the call and keeps its answer after it, on the one
// goroutine that asks them all. So a call asked past after is one that follows
// another made there, and its answer is in once the run asks again.
type renewals struct {
	h       *harness
	renew   func(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error)
	after   time.Time
	settled chan struct{}

	mu sync.Mutex
	// reached is whether the clock was at after as the last call was made, and
	// taken how many calls were asked past it.
	reached bool
	taken   int
}

func newRenewals(h *harness, after time.Time,
	renew func(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error)) *renewals {
	s := &renewals{h: h, renew: renew, after: after, settled: make(chan struct{})}
	s.reached = s.atAfter()
	return s
}

func (s *renewals) atAfter() bool {
	return !s.h.clock.Now().Before(s.after) //fixedwait:stated the harness's clock, which only the case moves
}

// asked counts one renewal's asking, closing settled on the first after one
// asked past after.
func (s *renewals) asked() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reached {
		if s.taken++; s.taken == 2 {
			close(s.settled)
		}
	}
	s.reached = s.atAfter()
}

// answered is a renewal the store answers however late: the run's own bound on
// a call is real time, which a busy machine outlasts on a clock that stands
// still.
func (h *harness) answered(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error) {
	return h.leases.Renew(context.WithoutCancel(ctx), resource, owner, epoch, ttl)
}

// unanswered is a renewal the store never answers: none returns but its
// caller's own bound.
func unanswered(ctx context.Context, _, _ string, _ int64, _ time.Duration) (bool, error) {
	<-ctx.Done()
	return false, fmt.Errorf("%w: the renewal was never answered", coord.ErrUnavailable)
}

func (s *renewals) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (
	*coord.Lease, coord.Refusal, error) {
	return s.h.leases.TryAcquire(ctx, resource, opts)
}

func (s *renewals) Renew(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error) {
	s.asked()
	return s.renew(ctx, resource, owner, epoch, ttl)
}

func (s *renewals) Release(ctx context.Context, resource, owner string, epoch int64) (bool, error) {
	return s.h.leases.Release(ctx, resource, owner, epoch)
}

func (s *renewals) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	return s.h.leases.Get(ctx, resource)
}

func (s *renewals) Now(ctx context.Context, class coord.Class) (time.Time, error) {
	return s.h.leases.Now(ctx, class)
}

// The finalize lease these cases hold: renewed every ttl/4, so a run counts
// on it until three quarters of a TTL past its last confirmed asking.
const (
	caseTTL   = 40 * time.Millisecond
	caseEvery = caseTTL / coord.KeptRenewals
)

// nodeWith is a node of h's fleet holding its finalize leases through leases
// at caseTTL.
func (h *harness) nodeWith(leases artifactupload.Leases) *artifactupload.Service {
	h.t.Helper()
	deps := h.deps
	deps.Leases, deps.FinalizeTTL = leases, caseTTL
	node, err := artifactupload.New(deps)
	if err != nil {
		h.t.Fatal(err)
	}
	return node
}

// A RUN WHOSE RENEWALS GO UNANSWERED PAST ITS WINDOW WRITES NO VERSION: it
// cannot tell its claim from one lapsed and taken by a retry, so it ends
// [artifactupload.ErrFinalizeLapsed], the store's unavailability, and the
// retry, once the store lets the claim go, publishes the one version. The
// clock alone decides nothing: past the same instant, a run whose renewal the
// store answered writes its version.
func TestARunWhoseRenewalsGoUnansweredWritesNoVersion(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]bool{"unanswered": false, "answered": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
			// PAST THE WINDOW the claim certified, short of the TTL: only a
			// renewal asked here and answered keeps the run's claim.
			past := caseTTL - caseEvery/2
			renew := unanswered
			if answered {
				renew = h.answered
			}
			leases := newRenewals(h, h.clock.Now().Add(past), renew)
			node := h.nodeWith(leases)
			c := h.person("ada", h.opKey("publish"))
			req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
			h.during(func() {
				h.clock.advance(past)
				<-leases.settled
			})
			_, _, err := node.Publish(t.Context(), c, req)
			if answered {
				if err != nil {
					t.Fatalf("a run whose renewal was answered answered %v, want its version", err)
				}
				return
			}
			if !errors.Is(err, artifactupload.ErrFinalizeLapsed) || !errors.Is(err, coord.ErrUnavailable) {
				t.Fatalf("a run whose claim went unconfirmed answered %v, want the lapsed claim, unavailable", err)
			}
			if _, err := h.domain.reader.Version(t.Context(), created.Artifact, 2); err == nil {
				t.Fatal("the run whose claim went unconfirmed wrote version 2")
			}
			// A RETRY ON A NODE BEHIND runs once the store has let the claim
			// go, however far its own clock stands from the run's.
			got, _, err := h.nodeAt(-skew).Publish(t.Context(), c, req)
			if err != nil || got.Number != 2 {
				t.Fatalf("the retry answered version %d, %v; want version 2, the only one", got.Number, err)
			}
		})
	}
}

// A RENEWAL CERTIFIES FROM ITS ASKING, NOT ITS ANSWER: the store dates the
// lease when it applies the call, later on the store's clock, so a run
// counting from the answer would count on time the store never gave it. Here
// the store answers a renewal a long while after it was asked, and nothing
// after: past the asking's window, the run writes no version.
//
// Mutation: stamp the asking after Renew answers in finalizeLease.beat.
func TestARenewalCertifiesFromItsAsking(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	var first sync.Once
	slow := func(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error) {
		answer := false
		first.Do(func() { answer = true })
		if !answer {
			return unanswered(ctx, resource, owner, epoch, ttl)
		}
		h.clock.advance(caseTTL - caseEvery - caseEvery/2)
		return h.answered(ctx, resource, owner, epoch, ttl)
	}
	leases := newRenewals(h, h.clock.Now(), slow)
	node := h.nodeWith(leases)
	c := h.person("ada", h.opKey("publish"))
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
	// PAST THE ASKING'S WINDOW, inside the answer's.
	h.during(func() {
		<-leases.settled
		h.clock.advance(caseEvery)
	})
	if _, _, err := node.Publish(t.Context(), c, req); !errors.Is(err, artifactupload.ErrFinalizeLapsed) {
		t.Fatalf("a run past its asking's window answered %v, want the lapsed claim", err)
	}
}

// hookedWrites is the domain's writes with before run ahead of a publish's
// write, and the write refused as a moved head where refuse says: what a
// write landing behind another run's meets.
type hookedWrites struct {
	artifactupload.Writes
	before func()
	refuse bool
}

func (w hookedWrites) Publish(ctx context.Context, c artifactsdomain.Call, in artifactsdomain.PublishInput) (
	artifactsdomain.Published, error) {
	if w.before != nil {
		w.before()
	}
	if w.refuse {
		return artifactsdomain.Published{}, &artifactsdomain.VersionMoved{}
	}
	return w.Writes.Publish(ctx, c, in)
}

// A RUN WHOSE CLAIM LAPSED UNDOES NOTHING ON A REFUSAL: past its fence a retry
// holds the upload and is composing on it, and a refusal's undo reopens the
// upload, releases its hold and deletes files, so a third publish could claim
// what the retry finishes with. The lapsed run leaves the record and the hold
// as the retry has them, and answers its lapse, not the refusal.
//
// Mutation: drop the claim check from run.undo.
func TestALapsedRunUndoesNothingOnARefusal(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	c := h.person("ada", h.opKey("publish"))
	up := h.upload(c, created.Artifact, map[string]string{"notes.txt": "first notes"})
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Upload: up, Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
	leases := newRenewals(h, h.clock.Now().Add(caseTTL), unanswered)
	var (
		release   func() error
		heldState string
		heldFiles map[string]string
		heldBytes int64
	)
	deps := h.deps
	deps.Leases, deps.FinalizeTTL = leases, caseTTL
	deps.Writes = hookedWrites{Writes: h.deps.Writes, refuse: true, before: func() {
		// THE CLAIM LAPSES past the fence, unconfirmed, and the retry takes
		// the upload and composes.
		h.clock.advance(caseTTL)
		<-leases.settled
		release = h.paused(func() error {
			_, _, err := h.svc.Publish(context.Background(), c, req)
			return err
		})
		var err error
		if heldState, heldFiles, err = artifactupload.UploadState(t.Context(), h.svc, up); err != nil {
			t.Error(err)
		}
		if heldBytes, err = artifactupload.HeldBytes(t.Context(), h.svc); err != nil {
			t.Error(err)
		}
	}}
	lapsed, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = lapsed.Publish(t.Context(), c, req)
	var moved *artifactsdomain.VersionMoved
	if !errors.Is(err, artifactupload.ErrFinalizeLapsed) || errors.As(err, &moved) {
		t.Errorf("the lapsed run met a refusal and answered %v, want its lapse", err)
	}
	state, files, err := artifactupload.UploadState(t.Context(), h.svc, up)
	if err != nil {
		t.Fatal(err)
	}
	held, err := artifactupload.HeldBytes(t.Context(), h.svc)
	if err != nil {
		t.Fatal(err)
	}
	if state != heldState || !maps.Equal(files, heldFiles) || held != heldBytes {
		t.Errorf("the lapsed run left the upload %s %v holding %d bytes; the retry had it %s %v holding %d",
			state, files, held, heldState, heldFiles, heldBytes)
	}
	if err := release(); err != nil {
		t.Fatalf("the retry answered %v", err)
	}
}

// A LAPSED RUN'S LATE WRITE IS THE RETRY'S ONE VERSION: the fence is a check,
// so a run past it whose claim then lapses may still write after the retry
// that took the upload wrote. Its write is named by what its request asked, as
// the retry's is, so the state log answers it with the retry's version, and a
// forced publish, which no moved head refuses, never lands a second.
//
// Mutation: name a keyed publish by its composed input (Writer.operation)
// while two runs compose differently (a label per run).
func TestALapsedRunsLateWriteIsTheRetrysOneVersion(t *testing.T) {
	t.Parallel()
	for name, force := range map[string]bool{"based on the head": false, "forced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, options{})
			created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
			c := h.person("ada", h.opKey("publish"))
			up := h.upload(c, created.Artifact, map[string]string{"notes.txt": "first notes"})
			req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Force: force,
				Mode: manifest.ModePatch, Upload: up, Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
			fleet := h.deps
			fleet.Reads = loneNode{Reads: h.deps.Reads}
			retry, err := artifactupload.New(fleet)
			if err != nil {
				t.Fatal(err)
			}
			leases := newRenewals(h, h.clock.Now().Add(caseTTL), unanswered)
			var retried artifactsdomain.Published
			deps := fleet
			deps.Leases, deps.FinalizeTTL = leases, caseTTL
			deps.Writes = hookedWrites{Writes: h.deps.Writes, before: func() {
				// THE CLAIM LAPSES past the fence, unconfirmed, and the retry
				// takes the upload and publishes before the late write lands.
				h.clock.advance(caseTTL)
				<-leases.settled
				var answer error
				if retried, _, answer = retry.Publish(context.Background(), c, req); answer != nil || retried.Number != 2 {
					t.Errorf("the retry answered version %d, %v; want version 2", retried.Number, answer)
				}
			}}
			lapsed, err := artifactupload.New(deps)
			if err != nil {
				t.Fatal(err)
			}
			late, _, err := lapsed.Publish(t.Context(), c, req)
			if err != nil || late.VersionID != retried.VersionID || !late.Result.Collapsed {
				t.Errorf("the late write answered version %d (%s, collapsed %t), %v; want the retry's, version %d (%s)",
					late.Number, late.VersionID, late.Result.Collapsed, err, retried.Number, retried.VersionID)
			}
			if _, err := h.domain.reader.Version(t.Context(), created.Artifact, 3); err == nil {
				t.Error("the lapsed run's late write made version 3 beside the retry's")
			}
		})
	}
}

// RETRIES OF A REFUSED KEYED PUBLISH RUN ONE AT A TIME (#2208): the refusal
// closes the run's own record with no outcome, and a retry finding it closed
// once took up no claim, so two retries composed at once. Every keyed run now
// holds its record's lease, whatever the record says.
func TestRetriesOfARefusedKeyedPublishRunOneAtATime(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	c := h.person("ada", h.opKey("publish"))
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
	// THE HEAD MOVES while the run composes, so the domain refuses it after
	// the run has stored its file.
	h.during(func() {
		if _, _, err := h.svc.Publish(context.Background(), h.person("ada", h.opKey("other")),
			artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
				Files: []artifactupload.FileSpec{{Path: "other.txt", Inline: []byte("other")}}}); err != nil {
			t.Errorf("moving the head: %v", err)
		}
	})
	var moved *artifactsdomain.VersionMoved
	if _, _, err := h.svc.Publish(t.Context(), c, req); !errors.As(err, &moved) {
		t.Fatalf("the first attempt answered %v, want the moved head", err)
	}
	// RETRIED ON THE HEAD IT WAS REFUSED FOR, under the same key, twice at once.
	req.Base = 2
	release := h.paused(func() error {
		_, _, err := h.svc.Publish(context.Background(), c, req)
		return err
	})
	if _, _, err := h.svc.Publish(t.Context(), c, req); !errors.Is(err, artifactupload.ErrStillRunning) {
		t.Errorf("a retry beside another retry of the refused publish answered %v, want it told to wait", err)
	}
	if err := release(); err != nil {
		t.Fatalf("the retry that ran answered %v", err)
	}
}

// AN UPLOAD'S WINDOW IS THE STORE'S TO CLOSE: a node ahead of the intent's
// clock takes a transfer and a finalize inside it, which it refused as expired
// when it judged the intent's stamp on its own clock, and a node behind
// refuses one once the store has closed it.
func TestAnUploadsWindowIsTheStoresToClose(t *testing.T) {
	t.Parallel()
	files := map[string]string{"index.html": page}
	t.Run("a node ahead takes a transfer and a finalize inside it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		c := h.person("ada", h.opKey("create"))
		intent, err := h.svc.Intend(t.Context(), c, artifacts.ID{}, declare(files))
		if err != nil {
			t.Fatal(err)
		}
		ahead := h.nodeAt(skew)
		if err := ahead.Transfer(t.Context(), c, intent.Upload, "index.html", strings.NewReader(page),
			int64(len(page))); err != nil {
			t.Fatalf("a transfer inside the window answered %v", err)
		}
		if _, _, err := ahead.Create(t.Context(), c, artifactupload.CreateRequest{Kind: artifacts.KindHTML,
			Title: "A page", Owner: "ada", OwnerKind: c.Authority.Actor.Kind, Upload: intent.Upload,
			Files: specs(files), Entry: "index.html"}); err != nil {
			t.Fatalf("a finalize inside the window answered %v", err)
		}
	})
	t.Run("a node behind refuses a transfer and a finalize once the store closed it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		c := h.person("ada", h.opKey("create"))
		intent, err := h.svc.Intend(t.Context(), c, artifacts.ID{}, declare(files))
		if err != nil {
			t.Fatal(err)
		}
		h.clock.advance(objstore.PresignTerm(int64(len(page))))
		behind := h.nodeAt(-skew)
		if err := behind.Transfer(t.Context(), c, intent.Upload, "index.html", strings.NewReader(page),
			int64(len(page))); !errors.Is(err, artifactupload.ErrUploadExpired) {
			t.Fatalf("a transfer after the store closed the window answered %v", err)
		}
		if _, _, err := behind.Create(t.Context(), c, artifactupload.CreateRequest{Kind: artifacts.KindHTML,
			Title: "A page", Owner: "ada", OwnerKind: c.Authority.Actor.Kind, Upload: intent.Upload,
			Files: specs(files), Entry: "index.html"}); !errors.Is(err, artifactupload.ErrUploadExpired) {
			t.Fatalf("a finalize after the store closed the window answered %v", err)
		}
	})
	t.Run("a node behind refuses an asset's add once the store closed it", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, options{})
		created := h.create(h.person("ada", h.opKey("create")), files)
		c := h.person("ada", h.opKey("asset"))
		intent, err := h.svc.Intend(t.Context(), c, created.Artifact, artifacts.UploadRequest{
			Entries: declare(map[string]string{"notes.txt": "notes"}).Entries, Asset: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.svc.Transfer(t.Context(), c, intent.Upload, "notes.txt", strings.NewReader("notes"), -1); err != nil {
			t.Fatal(err)
		}
		h.clock.advance(objstore.PresignTerm(int64(len("notes"))))
		if _, err := h.nodeAt(-skew).AddAsset(t.Context(), h.person("ada", h.opKey("add")), created.Artifact,
			intent.Upload, "notes.txt"); !errors.Is(err, artifactupload.ErrUploadExpired) {
			t.Fatalf("an asset's add after the store closed the window answered %v", err)
		}
	})
}

// A NODE AHEAD RELEASES NO LIVE UPLOAD EARLY: the ledger's early release reads
// a hold whose window has passed by the intent's clock, and, while the store
// holds the window open, leaves its upload as it is rather than deleting its
// record and the bytes it streamed.
func TestANodeAheadReleasesNoLiveUploadEarly(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	c := h.person("ada", h.opKey("create"))
	files := map[string]string{"index.html": page}
	up := h.upload(c, artifacts.ID{}, files)
	// ANY LEDGER CHANGE reads the holds it may release early: another intent.
	if _, err := h.nodeAt(skew).Intend(t.Context(), h.person("bob", h.opKey("other")), artifacts.ID{},
		declare(map[string]string{"index.html": page})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.Create(t.Context(), c, artifactupload.CreateRequest{Kind: artifacts.KindHTML,
		Title: "A page", Owner: "ada", OwnerKind: c.Authority.Actor.Kind, Upload: up, Files: specs(files),
		Entry: "index.html"}); err != nil {
		t.Fatalf("the live upload's finalize answered %v after a node ahead changed the ledger", err)
	}
}

// unreadWindows is the store's leases with every read of a lease unanswered.
type unreadWindows struct{ artifactupload.Leases }

func (unreadWindows) Get(context.Context, string) (*coord.Lease, error) {
	return nil, fmt.Errorf("%w: the read was never answered", coord.ErrUnavailable)
}

// A WINDOW THE STORE DOES NOT ANSWER FOR IS UNKNOWN, never closed: the
// transfer is refused as the store's silence, to be tried again, not as an
// expired upload to be begun again.
func TestAnUnreadWindowIsNoExpiredUpload(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	c := h.person("ada", h.opKey("create"))
	intent, err := h.svc.Intend(t.Context(), c, artifacts.ID{}, declare(map[string]string{"index.html": page}))
	if err != nil {
		t.Fatal(err)
	}
	deps := h.deps
	deps.Leases = unreadWindows{h.leases}
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	err = node.Transfer(t.Context(), c, intent.Upload, "index.html", strings.NewReader(page), int64(len(page)))
	if !errors.Is(err, coord.ErrUnavailable) || errors.Is(err, artifactupload.ErrUploadExpired) {
		t.Fatalf("a transfer whose window went unread answered %v, want the store's silence", err)
	}
}

// unansweredRecord is the reservations with the first write of an upload's
// record unanswered: the intent that wrote it learns nothing was written.
type unansweredRecord struct {
	artifactupload.Reservations
	once sync.Once
}

func (u *unansweredRecord) SwapUploadRecord(ctx context.Context, upload string, value []byte, revision uint64) (
	uint64, error) {
	first := false
	u.once.Do(func() { first = true })
	if first {
		return 0, fmt.Errorf("%w: the write was never answered", coord.ErrUnavailable)
	}
	return u.Reservations.SwapUploadRecord(ctx, upload, value, revision)
}

// AN INTENT RETRIED NEVER EXTENDS ITS WINDOW: the first asking opened it and
// wrote no record, and the retry, minutes later and with the same request
// under the same key, finds the window open and keeps its end, the first
// asking's start and its term, where a claim of the same lease by the same
// owner would have renewed it from the retry's.
//
// Mutation: own the window by the upload alone in openWindow, and the retry
// renews it.
func TestARetriedIntentNeverExtendsItsWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	c := h.person("ada", h.opKey("create"))
	req := declare(map[string]string{"index.html": page})
	opened := h.clock.Now()
	first := h.node(h.objects, &unansweredRecord{Reservations: h.fleet})
	if _, err := first.Intend(t.Context(), c, artifacts.ID{}, req); err == nil {
		t.Fatal("premise: the intent whose record went unwritten answered as if written")
	}
	h.clock.advance(5 * time.Minute)
	intent, err := h.svc.Intend(t.Context(), c, artifacts.ID{}, req)
	if err != nil {
		t.Fatal(err)
	}
	if want := opened.Add(objstore.PresignTerm(int64(len(page)))); !intent.ExpiresAt.Equal(want) {
		t.Fatalf("the retried intent's window ends %v, want %v: the first asking's start and its term",
			intent.ExpiresAt, want)
	}
}

// countedClaims is the store's leases counting every claim of one resource.
type countedClaims struct {
	artifactupload.Leases
	resource string
	claims   atomic.Int64
}

func (c *countedClaims) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (
	*coord.Lease, coord.Refusal, error) {
	if resource == c.resource {
		c.claims.Add(1)
	}
	return c.Leases.TryAcquire(ctx, resource, opts)
}

// AN UPLOAD IS THE CALLER'S OWN BEFORE ITS LEASE IS TAKEN: another principal
// naming its id is told there is no such upload and never claims its finalize
// lease, which would refuse the owner's publish while it lived. A publish of
// the owner's under another key, beside one holding the upload, is told the
// upload is another publish's, not that its own is still running, and another
// request under the holder's own key is told a key names one publish.
//
// Mutation: take the finalize lease in newRun before ownRecord, or drop
// busyOn's case for a reused key.
func TestAnUploadIsTheCallersOwnBeforeItsLeaseIsTaken(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	c := h.person("ada", h.opKey("publish"))
	up := h.upload(c, created.Artifact, map[string]string{"notes.txt": "first notes"})
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Upload: up, Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
	counted := &countedClaims{Leases: h.leases, resource: coord.UploadFinalizeResource(up)}
	deps := h.deps
	deps.Leases = counted
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := node.Publish(t.Context(), h.person("bob", h.opKey("publish")), req); !errors.Is(err,
		artifactupload.ErrUploadNotFound) {
		t.Fatalf("another principal's publish of ada's upload answered %v, want no such upload", err)
	}
	if n := counted.claims.Load(); n != 0 {
		t.Fatalf("another principal's publish claimed the upload's finalize lease %d times", n)
	}
	release := h.paused(func() error {
		_, _, err := h.svc.Publish(context.Background(), c, req)
		return err
	})
	_, _, err = node.Publish(t.Context(), h.person("ada", h.opKey("another")), req)
	if !errors.Is(err, artifactupload.ErrUploadConsumed) || !strings.Contains(err.Error(), "another publish") {
		t.Errorf("a publish under another key beside the one holding the upload answered %v", err)
	}
	reused := req
	reused.Label = "another"
	if _, _, err = node.Publish(t.Context(), c, reused); !errors.Is(err, artifactupload.ErrKeyReused) {
		t.Errorf("another request under the key beside the one holding the upload answered %v, want the "+
			"key reused", err)
	}
	if err := release(); err != nil {
		t.Fatalf("the owner's publish answered %v", err)
	}
}

// A RETRY'S REFUSAL NEVER GIVES BACK AN UPLOAD ITS FIRST ATTEMPT MAY LAND ON:
// the first attempt passes its fence and its claim lapses; the retry takes the
// upload up and is refused, and the first attempt's version then lands naming
// the upload's file. The retry undoes only what it staged and keeps the claim,
// the first attempt's close writes nothing past it, and no other publish can
// claim the upload whose file a version names.
//
// Mutation: let a run that took its claim up give the upload back on a
// refusal, or drop the claim check from run.close.
func TestARetrysRefusalNeverGivesBackAnUploadItsFirstAttemptMayLandOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	c := h.person("ada", h.opKey("publish"))
	up := h.upload(c, created.Artifact, map[string]string{"notes.txt": "first notes"})
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Upload: up, Files: []artifactupload.FileSpec{{Path: "notes.txt", Upload: true}}}
	retryDeps := h.deps
	retryDeps.Writes = hookedWrites{Writes: h.deps.Writes, refuse: true}
	retry, err := artifactupload.New(retryDeps)
	if err != nil {
		t.Fatal(err)
	}
	leases := newRenewals(h, h.clock.Now().Add(caseTTL), unanswered)
	var refusal error
	var afterRefusal string
	deps := h.deps
	deps.Leases, deps.FinalizeTTL = leases, caseTTL
	deps.Writes = hookedWrites{Writes: h.deps.Writes, before: func() {
		// THE CLAIM LAPSES past the fence; the retry takes the upload and is
		// refused before this run's write lands.
		h.clock.advance(caseTTL)
		<-leases.settled
		_, _, refusal = retry.Publish(context.WithoutCancel(t.Context()), c, req)
		var err error
		if afterRefusal, _, err = artifactupload.UploadState(t.Context(), h.svc, up); err != nil {
			t.Error(err)
		}
	}}
	first, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := first.Publish(t.Context(), c, req); err != nil || got.Number != 2 {
		t.Fatalf("the first attempt answered version %d, %v; want its version landed", got.Number, err)
	}
	var moved *artifactsdomain.VersionMoved
	if !errors.As(refusal, &moved) {
		t.Fatalf("premise: the retry answered %v, want its refusal", refusal)
	}
	if state, _, err := artifactupload.UploadState(t.Context(), h.svc, up); err != nil ||
		afterRefusal != "finalizing" || state != "finalizing" {
		t.Errorf("the upload is %q after the retry's refusal and %q after the first attempt landed, %v; "+
			"want it claimed throughout", afterRefusal, state, err)
	}
	other := req
	other.Base = 2
	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("other")), other); !errors.Is(err,
		artifactupload.ErrUploadConsumed) {
		t.Errorf("another publish of the upload a version names answered %v, want it refused as used", err)
	}
	if got := h.file(h.version(created.Artifact, 2), "notes.txt"); got != "first notes" {
		t.Errorf("the landed version's notes read %q", got)
	}
	if gone := h.gone(); len(gone) > 0 {
		t.Errorf("rows name %v, which the store no longer holds", gone)
	}
}
