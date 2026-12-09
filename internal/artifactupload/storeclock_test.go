package artifactupload_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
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
			if _, _, err := other.Publish(t.Context(), c, req); !errors.Is(err, artifactupload.ErrUploadConsumed) {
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

// silentRenewals is the store's leases with every renewal unanswered: each
// asked once the clock passed after is told on asked, and none ever returns
// but its caller's own bound.
type silentRenewals struct {
	h     *harness
	after time.Time
	asked chan struct{}
	once  sync.Once
}

func (s *silentRenewals) TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (
	*coord.Lease, coord.Refusal, error) {
	return s.h.leases.TryAcquire(ctx, resource, opts)
}

func (s *silentRenewals) Renew(ctx context.Context, _, _ string, _ int64, _ time.Duration) (bool, error) {
	if !s.h.clock.Now().Before(s.after) { //fixedwait:stated the harness's clock, which only the case moves
		s.once.Do(func() { close(s.asked) })
	}
	<-ctx.Done()
	return false, fmt.Errorf("%w: the renewal was never answered", coord.ErrUnavailable)
}

func (s *silentRenewals) Release(ctx context.Context, resource, owner string, epoch int64) (bool, error) {
	return s.h.leases.Release(ctx, resource, owner, epoch)
}

func (s *silentRenewals) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	return s.h.leases.Get(ctx, resource)
}

func (s *silentRenewals) Now(ctx context.Context, class coord.Class) (time.Time, error) {
	return s.h.leases.Now(ctx, class)
}

// A RUN WHOSE RENEWALS GO UNANSWERED PAST ITS WINDOW WRITES NO VERSION: it
// cannot tell its claim from one lapsed and taken by a retry, so it ends as an
// outcome nobody established, and the retry, once the store lets the claim
// go, publishes the one version.
func TestARunWhoseRenewalsGoUnansweredWritesNoVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	created := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page})
	const ttl = 40 * time.Millisecond
	silent := &silentRenewals{h: h, after: h.clock.Now().Add(ttl), asked: make(chan struct{})}
	deps := h.deps
	deps.Leases, deps.FinalizeTTL = silent, ttl
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	c := h.person("ada", h.opKey("publish"))
	req := artifactupload.PublishRequest{Artifact: created.Artifact, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
	// PAST THE TTL, and a renewal asked since and not answered: nothing the
	// run holds says it still has its claim.
	h.during(func() {
		h.clock.advance(ttl)
		<-silent.asked
	})
	if _, _, err := node.Publish(t.Context(), c, req); err == nil || errors.Is(err, artifactupload.ErrUploadConsumed) {
		t.Fatalf("a run whose claim went unconfirmed answered %v, want an outcome nobody established", err)
	}
	if _, err := h.domain.reader.Version(t.Context(), created.Artifact, 2); err == nil {
		t.Fatal("the run whose claim went unconfirmed wrote version 2")
	}
	// A RETRY ON A NODE BEHIND runs once the store has let the claim go,
	// however far its own clock stands from the run's.
	got, _, err := h.nodeAt(-skew).Publish(t.Context(), c, req)
	if err != nil || got.Number != 2 {
		t.Fatalf("the retry answered version %d, %v; want version 2, the only one", got.Number, err)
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
	if _, _, err := h.svc.Publish(t.Context(), c, req); !errors.Is(err, artifactupload.ErrUploadConsumed) {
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
