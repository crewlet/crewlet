package artifactupload_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/statelog"
)

// landedRig is a node whose first publish lands and loses its answer, beside
// an artifact at version 1 and a keyed publish of notes based on it, naming an
// uploaded file too where the rig was asked for one.
type landedRig struct {
	h    *harness
	lost *firstAnswerLost
	node *artifactupload.Service
	k    artifactsdomain.Call
	req  artifactupload.PublishRequest
	// uploader is the call the upload was intended under, where there is one.
	uploader artifactsdomain.Call
}

func newLandedRig(t *testing.T, reads func(artifactupload.Reads) artifactupload.Reads, upload bool) *landedRig {
	t.Helper()
	h := newHarness(t, options{})
	lost := &firstAnswerLost{Writes: h.deps.Writes}
	deps := h.deps
	deps.Writes = lost
	if reads != nil {
		deps.Reads = reads(deps.Reads)
	}
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	g := &landedRig{h: h, lost: lost, node: node, k: h.person("ada", h.opKey("lost")),
		req: artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
			Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("landed notes")}}}}
	if upload {
		g.uploader = h.person("ada", h.opKey("upload"))
		g.req.Upload = h.upload(g.uploader, id, map[string]string{"a.txt": "uploaded"})
		g.req.Files = append(g.req.Files, artifactupload.FileSpec{Path: "a.txt", Upload: true})
	}
	return g
}

// state is the rig's upload's state, by its record.
func (g *landedRig) state() string {
	g.h.t.Helper()
	state, _, err := artifactupload.UploadState(g.h.t.Context(), g.h.svc, g.req.Upload)
	if err != nil {
		g.h.t.Fatal(err)
	}
	return state
}

// moveHead lands another writer's version on the rig's artifact.
func (g *landedRig) moveHead() {
	g.h.t.Helper()
	if _, _, err := g.h.svc.Publish(g.h.t.Context(), g.h.person("ada", g.h.opKey("other")),
		artifactupload.PublishRequest{Artifact: g.req.Artifact, Base: g.head(), Mode: manifest.ModePatch,
			Files: []artifactupload.FileSpec{{Path: "other.txt", Inline: []byte("the head moves")}}}); err != nil {
		g.h.t.Fatalf("move the head: %v", err)
	}
}

// landedAs is what the domain answered the first attempt, which it lost.
func (g *landedRig) landedAs() statelog.Result {
	g.lost.mu.Lock()
	defer g.lost.mu.Unlock()
	if len(g.lost.answers) == 0 {
		g.h.t.Fatal("premise: the domain answered nothing")
	}
	return g.lost.answers[0]
}

// head is the artifact's head version.
func (g *landedRig) head() int {
	head, _, err := g.h.deps.Reads.Artifact(g.h.t.Context(), g.req.Artifact,
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		g.h.t.Fatal(err)
	}
	return head.HeadNumber
}

// A RETRY WHOSE FIRST ATTEMPT LANDED IS ANSWERED WITH IT: a keyed publish lands
// and loses its answer before its run closes its record, so its retry meets a
// head its own version moved past its base. It asks, at the log's end, for the
// very operation the domain wrote under, and is answered with that version,
// writing nothing, its files counted from the version's manifest as the first
// attempt's answer counted them; its record is closed with the answer, so the
// next retry is answered the same from it without asking again.
//
// Mutation: refuse the moved head without asking, ask for an operation the
// domain did not write under (PublishOpID diverged), ask below the log's end,
// answer no counts, or answer without closing the record.
func TestARetryWhoseFirstAttemptLandedIsAnsweredWithIt(t *testing.T) {
	t.Parallel()
	g := newLandedRig(t, nil, false)
	ctx := t.Context()
	if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
		t.Fatal("premise: the first attempt's answer was not lost")
	}
	first := g.landedAs()
	op := first.OpID
	got, report, err := g.node.Publish(ctx, g.k, g.req)
	if err != nil || got.Number != 2 || got.Result.OpID != op || !got.Result.Collapsed ||
		got.Result.Position != first.Position {
		t.Fatalf("the retry answered version %d under %q at %s (collapsed %t), %v; want version 2 under %q "+
			"at %s", got.Number, got.Result.OpID, got.Result.Position, got.Result.Collapsed, err, op,
			first.Position)
	}
	if asks := g.h.asks(); len(asks) != 1 || asks[0].opID != op || asks[0].level != statelog.ReadLinearizable {
		t.Fatalf("the retry asked %+v, want one linearizable read of %q", asks, op)
	}
	g.lost.mu.Lock()
	wrote := len(g.lost.answers)
	g.lost.mu.Unlock()
	if wrote != 1 || g.head() != 2 {
		t.Fatalf("the domain was asked %d writes and the head is %d, want the first alone and 2", wrote, g.head())
	}
	// THE PATCH CARRIES every file of version 1 and stores the notes, as the
	// first attempt's lost answer counted them.
	want := artifactupload.FileCounts{Stored: 1, Carried: len(g.h.version(g.req.Artifact, 1).Manifest.Files)}
	if report.Files == nil || *report.Files != want {
		t.Errorf("the retry counted its files %+v, want %+v as the landed manifest has them", report.Files, want)
	}
	again, againReport, err := g.node.Publish(ctx, g.k, g.req)
	if err != nil || !reflect.DeepEqual(again, got) || !reflect.DeepEqual(againReport, report) ||
		len(g.h.asks()) != 1 {
		t.Errorf("the next retry answered %+v (%+v), %v after %d reads; want %+v (%+v) from the record", again,
			againReport, err, len(g.h.asks()), got, report)
	}
	if notes := g.h.file(g.h.version(g.req.Artifact, 2), "notes.txt"); notes != "landed notes" {
		t.Errorf("the landed version's notes read %q", notes)
	}
	if gone := g.h.gone(); len(gone) > 0 {
		t.Errorf("rows name %v, which the store no longer holds", gone)
	}
}

// ANOTHER REQUEST UNDER THE KEY IS STILL REFUSED AS MOVED: its operation is
// not the one that moved the head, so the read finds nothing and the head
// moved past its base is the conflict it is.
//
// Mutation: ask for the key's first operation, or take any landed operation
// under the key for this one.
func TestAnotherRequestUnderTheKeyIsStillRefusedAsMoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	k := h.person("ada", h.opKey("publish"))
	publish := func(notes string) (artifactsdomain.Published, error) {
		got, _, err := h.svc.Publish(ctx, k, artifactupload.PublishRequest{Artifact: id, Base: 1,
			Mode: manifest.ModePatch, Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte(notes)}}})
		return got, err
	}
	first, err := publish("first notes")
	if err != nil || first.Number != 2 {
		t.Fatalf("the first request answered version %d, %v", first.Number, err)
	}
	_, err = publish("second notes")
	var moved *artifactsdomain.VersionMoved
	if !errors.As(err, &moved) {
		t.Fatalf("another request under the key, based on the moved head, answered %v, want it moved", err)
	}
	if asks := h.asks(); len(asks) != 1 || asks[0].opID == first.Result.OpID {
		t.Errorf("the second request asked %+v, want one read of its own operation, not %q", asks,
			first.Result.OpID)
	}
}

// retiredReads answers a landed operation as the domain answers one whose
// version retention has retired: its number and version id, nothing else.
type retiredReads struct {
	artifactupload.Reads
	mu    sync.Mutex
	asked int
}

func (r *retiredReads) Landed(ctx context.Context, id artifacts.ID, opID string, fresh statelog.Freshness) (
	artifactsdomain.Landed, error) {
	r.mu.Lock()
	r.asked++
	r.mu.Unlock()
	got, err := r.Reads.Landed(ctx, id, opID, fresh)
	if err != nil || !got.Found {
		return got, err
	}
	summary := artifactsdomain.VersionSummary{Artifact: id, Number: got.Version.Number,
		VersionID: got.Version.VersionID}
	return artifactsdomain.Landed{Found: true, Version: artifactsdomain.Version{VersionSummary: summary},
		Position: got.Position}, nil
}

// A RETRY WHOSE LANDED VERSION WAS RETIRED IS ANSWERED FROM ITS HISTORY: the
// landed read answers such a version with its number and version id and no
// manifest, the retry is answered exactly that, with no file counts it has no
// manifest for, and its record is closed with that answer, so the next retry
// gets the same one from it.
//
// Mutation: refuse a landed version without its files, count an empty
// manifest, or close the record with another answer than the one given.
func TestARetryWhoseLandedVersionWasRetiredIsAnsweredFromItsHistory(t *testing.T) {
	t.Parallel()
	var retired *retiredReads
	g := newLandedRig(t, func(r artifactupload.Reads) artifactupload.Reads {
		retired = &retiredReads{Reads: r}
		return retired
	}, false)
	ctx := t.Context()
	if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
		t.Fatal("premise: the first attempt's answer was not lost")
	}
	got, report, err := g.node.Publish(ctx, g.k, g.req)
	if err != nil || got.Number != 2 || got.VersionID != g.h.version(g.req.Artifact, 2).VersionID {
		t.Fatalf("the retry answered version %d (%s), %v; want version 2 by its id", got.Number, got.VersionID, err)
	}
	if report.Files != nil {
		t.Errorf("the retry counted %+v files of a version whose manifest is gone, want no counts", report.Files)
	}
	again, againReport, err := g.node.Publish(ctx, g.k, g.req)
	retired.mu.Lock()
	asked := retired.asked
	retired.mu.Unlock()
	if err != nil || !reflect.DeepEqual(again, got) || !reflect.DeepEqual(againReport, report) || asked != 1 {
		t.Errorf("the next retry answered %+v, %v after %d reads; want %+v from the record", again, err,
			asked, got)
	}
}

// gatedWrites holds the first publish inside the domain call until released.
type gatedWrites struct {
	artifactupload.Writes
	once             sync.Once
	entered, release chan struct{}
}

func (w *gatedWrites) Publish(ctx context.Context, c artifactsdomain.Call,
	in artifactsdomain.PublishInput) (artifactsdomain.Published, error) {
	first := false
	w.once.Do(func() { first = true })
	if first {
		close(w.entered)
		<-w.release
	}
	return w.Writes.Publish(ctx, c, in)
}

// A RETRY READ NOT LANDED WHILE ITS FIRST ATTEMPT IS IN FLIGHT STAYS REFUSED:
// the first attempt is held on its way to the domain, another writer moves the
// head, its claim lapses, and its retry reads at the log's end that nothing
// landed and is refused as moved. The first attempt, decided after that read
// where the head is past its base, lands nothing (its claim taken, it answers
// its lapse), so the 412 stays true, for a retry after both too. One decided
// before the read and appended after it is the applier's head_moved
// (artifactsdomain's TestAnOperationTheLogRefusedIsAnsweredAsItsRefusal).
//
// Mutation: re-aim a retry the read finds not landed at the moved head, and
// the operation lands after its 412; or let stageFor hand back a stage a
// refusal closed as it stands, and the retry after both answers a lapse.
func TestARetryReadNotLandedWhileItsFirstAttemptIsInFlightStaysRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	gate := &gatedWrites{Writes: h.deps.Writes, entered: make(chan struct{}), release: make(chan struct{})}
	leases := newRenewals(h, h.clock.Now().Add(caseTTL), unanswered)
	deps := h.deps
	deps.Writes, deps.Leases, deps.FinalizeTTL = gate, leases, caseTTL
	node, err := artifactupload.New(deps)
	if err != nil {
		t.Fatal(err)
	}
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	k := h.person("ada", h.opKey("in flight"))
	req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("notes")}}}
	firstErr := make(chan error, 1)
	go func() {
		_, _, err := node.Publish(context.WithoutCancel(ctx), k, req)
		firstErr <- err
	}()
	<-gate.entered
	if _, _, err := h.svc.Publish(ctx, h.person("ada", h.opKey("other")), artifactupload.PublishRequest{
		Artifact: id, Base: 1, Mode: manifest.ModePatch,
		Files: []artifactupload.FileSpec{{Path: "other.txt", Inline: []byte("the head moves")}}}); err != nil {
		close(gate.release)
		<-firstErr
		t.Fatalf("move the head: %v", err)
	}
	h.clock.advance(caseTTL)
	<-leases.settled
	var moved *artifactsdomain.VersionMoved
	_, _, retryErr := h.svc.Publish(ctx, k, req)
	close(gate.release)
	firstAttempt := <-firstErr
	if !errors.As(retryErr, &moved) || len(h.asks()) != 1 {
		t.Fatalf("the retry beside its first attempt in flight answered %v after %d reads, want it moved "+
			"after one", retryErr, len(h.asks()))
	}
	if !errors.Is(firstAttempt, artifactupload.ErrFinalizeLapsed) {
		t.Fatalf("the first attempt, decided after the retry's read, answered %v, want its claim lapsed",
			firstAttempt)
	}
	if _, _, err := h.svc.Publish(ctx, k, req); !errors.As(err, &moved) {
		t.Errorf("a retry after both answered %v, want it still moved", err)
	}
	head, _, err := h.deps.Reads.Artifact(ctx, id, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || head.HeadNumber != 2 {
		t.Errorf("the head is %d, %v; want the other writer's version 2 alone", head.HeadNumber, err)
	}
	if gone := h.gone(); len(gone) > 0 {
		t.Errorf("rows name %v, which the store no longer holds", gone)
	}
}

// unservedReads fails every landed read while unserved is set, as a fleet of
// data nodes none of which serves the read does, and counts the reads asked.
type unservedReads struct {
	artifactupload.Reads
	unserved atomic.Bool
	asked    atomic.Int32
}

var errLandedUnserved = errors.New("no data node serves artifacts.landed")

func (r *unservedReads) Landed(ctx context.Context, id artifacts.ID, opID string, fresh statelog.Freshness) (
	artifactsdomain.Landed, error) {
	r.asked.Add(1)
	if r.unserved.Load() {
		return artifactsdomain.Landed{}, errLandedUnserved
	}
	return r.Reads.Landed(ctx, id, opID, fresh)
}

// unservedRig is a landedRig whose landed reads nobody serves until told.
func unservedRig(t *testing.T, upload bool) (*landedRig, *unservedReads) {
	t.Helper()
	var reads *unservedReads
	g := newLandedRig(t, func(r artifactupload.Reads) artifactupload.Reads {
		reads = &unservedReads{Reads: r}
		reads.unserved.Store(true)
		return reads
	}, upload)
	return g, reads
}

// A RETRY WHOSE LANDED READ NOBODY SERVES IS UNANSWERED, NEVER MOVED: the read
// failing says nothing about what landed, so the retry (its reservation, or
// its upload's claim, re-taken) answers the failure (503 at the API), keeps
// its operation's record, its upload still claimed, for the next attempt, and
// that attempt, once a node serves the read, is answered with what landed.
//
// Mutation: answer a failed landed read as not landed, or take a re-taken
// claim for a first attempt, and the retry is refused 412 for a version its
// own operation made.
func TestARetryWhoseLandedReadNobodyServesIsUnansweredNeverMoved(t *testing.T) {
	t.Parallel()
	for _, upload := range []bool{false, true} {
		t.Run(fmt.Sprintf("upload=%v", upload), func(t *testing.T) {
			t.Parallel()
			g, reads := unservedRig(t, upload)
			ctx := t.Context()
			if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
				t.Fatal("premise: the first attempt's answer was not lost")
			}
			if _, _, err := g.node.Publish(ctx, g.k, g.req); !errors.Is(err, errLandedUnserved) {
				t.Fatalf("the retry beside no node serving the read answered %v, want that failure", err)
			}
			if upload {
				if state := g.state(); state != "finalizing" {
					t.Errorf("the upload is %q after the unanswered retry, want it still claimed", state)
				}
			}
			reads.unserved.Store(false)
			got, _, err := g.node.Publish(ctx, g.k, g.req)
			if err != nil || got.Number != 2 || got.Result.OpID != g.landedAs().OpID {
				t.Errorf("the retry once a node serves the read answered version %d, %v; want the landed "+
					"version 2", got.Number, err)
			}
		})
	}
}

// A FRESH CLAIM WHOSE LANDED READ NOBODY SERVES GIVES ITS UPLOAD BACK: a keyed
// publish behind the head asks what its operation landed, and the read
// fails; the run took its upload open and wrote nothing on it, so it answers
// the failure (503 at the API) and the upload is open again, for a rebase
// under a new key to claim and publish.
//
// Mutation: keep a freshly claimed upload finalizing on a failed read, and
// the rebase is refused it as claimed by another publish.
func TestAFreshClaimWhoseLandedReadNobodyServesGivesItsUploadBack(t *testing.T) {
	t.Parallel()
	g, reads := unservedRig(t, true)
	g.moveHead()
	if _, _, err := g.node.Publish(t.Context(), g.k, g.req); !errors.Is(err, errLandedUnserved) {
		t.Fatalf("the publish behind the head answered %v, want the read's failure", err)
	}
	if asked := reads.asked.Load(); asked != 1 {
		t.Errorf("the publish asked %d landed reads, want one", asked)
	}
	if state := g.state(); state != "open" {
		t.Errorf("the upload is %q after the failed read, want it given back open", state)
	}
	rebase := g.req
	rebase.Base = g.head()
	got, _, err := g.h.svc.Publish(t.Context(), g.h.person("ada", g.h.opKey("rebase")), rebase)
	if err != nil || got.Number != 3 {
		t.Errorf("the rebase under a new key answered version %d, %v; want version 3", got.Number, err)
	}
}

// A FRESH CLAIM IS NO FIRST ATTEMPT: an upload is claimed open again after its
// operation landed, its record aged out and made again under the same id
// (a refusal reopens one only where no attempt can land on it any more: the
// package doc's "Who writes a claimed record"), and a retry that claims it
// open asks what landed and is answered with that version, never a 412 for
// its own version.
//
// Mutation: skip the landed read for a run that claimed its upload open.
func TestAFreshClaimIsNoFirstAttempt(t *testing.T) {
	t.Parallel()
	t.Run("made again after aging out", func(t *testing.T) {
		t.Parallel()
		// A PAGE, which is stored linted, so the artifact never holds its
		// author's bytes and an intent over it plans its upload again.
		g := newLandedRig(t, nil, false)
		ctx := t.Context()
		files := map[string]string{"about.html": page}
		g.uploader = g.h.person("ada", g.h.opKey("upload"))
		g.req.Upload = g.h.upload(g.uploader, g.req.Artifact, files)
		g.req.Files = append(g.req.Files, artifactupload.FileSpec{Path: "about.html", Upload: true})
		if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
			t.Fatal("premise: the first attempt's answer was not lost")
		}
		_, rev, err := g.h.fleet.UploadRecord(ctx, g.req.Upload)
		if err != nil {
			t.Fatal(err)
		}
		if deleted, err := g.h.fleet.DeleteUploadRecord(ctx, g.req.Upload, rev); err != nil || !deleted {
			t.Fatalf("premise: age the upload's record out: %t, %v", deleted, err)
		}
		if again := g.h.upload(g.uploader, g.req.Artifact, files); again !=
			g.req.Upload {
			t.Fatalf("premise: the upload made again is %s, want the same id %s", again, g.req.Upload)
		}
		got, _, err := g.node.Publish(ctx, g.k, g.req)
		if err != nil || got.Number != 2 || got.Result.OpID != g.landedAs().OpID {
			t.Errorf("the retry claiming the upload made again answered version %d, %v; want the landed "+
				"version 2", got.Number, err)
		}
	})
}

// refusedReads answers every landed read with the refusal the log recorded for
// the operation: its carried object gone.
type refusedReads struct{ artifactupload.Reads }

func (refusedReads) Landed(context.Context, artifacts.ID, string, statelog.Freshness) (
	artifactsdomain.Landed, error) {
	return artifactsdomain.Landed{}, &artifactsdomain.CarriedObjectGone{Paths: []string{"a.txt"}}
}

// A RETRY OF AN OPERATION THE LOG REFUSED IS ANSWERED THAT REFUSAL: its first
// attempt went unanswered and the head has moved since, and the landed read
// answers the refusal the log recorded, so the retry is answered it, as the
// first attempt would have been, and gives its upload back as a refusal does.
//
// Mutation: answer a refused operation as not landed (412), or keep the claim
// as for a read nobody served.
func TestARetryOfAnOperationTheLogRefusedIsAnsweredThatRefusal(t *testing.T) {
	t.Parallel()
	g := newLandedRig(t, func(r artifactupload.Reads) artifactupload.Reads { return refusedReads{r} }, true)
	if _, _, err := g.node.Publish(t.Context(), g.k, g.req); err == nil {
		t.Fatal("premise: the first attempt's answer was not lost")
	}
	var gone *artifactsdomain.CarriedObjectGone
	if _, _, err := g.node.Publish(t.Context(), g.k, g.req); !errors.As(err, &gone) {
		t.Fatalf("the retry answered %v, want the refusal the log recorded", err)
	}
	if state := g.state(); state != "open" {
		t.Errorf("the upload is %q after the refusal, want it given back open", state)
	}
}

// A 412 THE LANDED READ CONFIRMED GIVES THE UPLOAD BACK, to a retry that took
// it up too: another writer's version moved the head past the operation's
// base and the read found nothing of the operation landed, so no attempt of
// it can land on the upload any more, and a rebase under a new key claims it.
//
// Mutation: keep the claim of a retry that took it up on a 412 the read
// confirmed, as on a refusal an earlier attempt may still escape, and the
// rebase is refused the upload as used.
func TestA412TheLandedReadConfirmedGivesTheUploadBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{loseRequest: true})
	id := h.create(h.person("ada", h.opKey("create")), map[string]string{"index.html": page}).Artifact
	up := h.upload(h.person("ada", h.opKey("upload")), id, map[string]string{"a.txt": "uploaded"})
	req := artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch, Upload: up,
		Files: []artifactupload.FileSpec{{Path: "a.txt", Upload: true}}}
	k := h.person("ada", h.opKey("lost"))
	if _, _, err := h.svc.Publish(t.Context(), k, req); err == nil {
		t.Fatal("premise: the first attempt's request was not lost")
	}
	if _, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("other")),
		artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
			Files: []artifactupload.FileSpec{{Path: "other.txt", Inline: []byte("the head moves")}}}); err != nil {
		t.Fatalf("move the head: %v", err)
	}
	var moved *artifactsdomain.VersionMoved
	if _, _, err := h.svc.Publish(t.Context(), k, req); !errors.As(err, &moved) || len(h.asks()) != 1 {
		t.Fatalf("the retry answered %v after %d landed reads, want it moved after one", err, len(h.asks()))
	}
	if state, _, err := artifactupload.UploadState(t.Context(), h.svc, up); err != nil || state != "open" {
		t.Errorf("the upload is %q, %v after the confirmed 412, want it given back open", state, err)
	}
	req.Base = 2
	if got, _, err := h.svc.Publish(t.Context(), h.person("ada", h.opKey("rebase")), req); err != nil ||
		got.Number != 3 {
		t.Errorf("the rebase under a new key answered version %d, %v; want version 3", got.Number, err)
	}
}
