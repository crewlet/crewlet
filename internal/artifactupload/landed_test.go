package artifactupload_test

import (
	"context"
	"errors"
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
// an artifact at version 1 and a keyed publish of notes based on it.
type landedRig struct {
	h    *harness
	lost *firstAnswerLost
	node *artifactupload.Service
	k    artifactsdomain.Call
	req  artifactupload.PublishRequest
}

func newLandedRig(t *testing.T, reads func(artifactupload.Reads) artifactupload.Reads) *landedRig {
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
	return &landedRig{h: h, lost: lost, node: node, k: h.person("ada", h.opKey("lost")),
		req: artifactupload.PublishRequest{Artifact: id, Base: 1, Mode: manifest.ModePatch,
			Files: []artifactupload.FileSpec{{Path: "notes.txt", Inline: []byte("landed notes")}}}}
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
// writing nothing; its record is closed with the answer, so the next retry is
// answered the same from it without asking again.
//
// Mutation: refuse the moved head without asking, ask for an operation the
// domain did not write under (PublishOpID diverged), ask below the log's end,
// or answer without closing the record.
func TestARetryWhoseFirstAttemptLandedIsAnsweredWithIt(t *testing.T) {
	t.Parallel()
	g := newLandedRig(t, nil)
	ctx := t.Context()
	if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
		t.Fatal("premise: the first attempt's answer was not lost")
	}
	first := g.landedAs()
	op := first.OpID
	got, _, err := g.node.Publish(ctx, g.k, g.req)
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
	again, _, err := g.node.Publish(ctx, g.k, g.req)
	if err != nil || !reflect.DeepEqual(again, got) || len(g.h.asks()) != 1 {
		t.Errorf("the next retry answered %+v, %v after %d reads; want %+v from the record", again, err,
			len(g.h.asks()), got)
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
// manifest, the retry is answered exactly that, and its record is closed with
// that answer, so the next retry gets the same one from it.
//
// Mutation: refuse a landed version without its files, or close the record
// with another answer than the one given.
func TestARetryWhoseLandedVersionWasRetiredIsAnsweredFromItsHistory(t *testing.T) {
	t.Parallel()
	var retired *retiredReads
	g := newLandedRig(t, func(r artifactupload.Reads) artifactupload.Reads {
		retired = &retiredReads{Reads: r}
		return retired
	})
	ctx := t.Context()
	if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
		t.Fatal("premise: the first attempt's answer was not lost")
	}
	got, _, err := g.node.Publish(ctx, g.k, g.req)
	if err != nil || got.Number != 2 || got.VersionID != g.h.version(g.req.Artifact, 2).VersionID {
		t.Fatalf("the retry answered version %d (%s), %v; want version 2 by its id", got.Number, got.VersionID, err)
	}
	again, _, err := g.node.Publish(ctx, g.k, g.req)
	retired.mu.Lock()
	asked := retired.asked
	retired.mu.Unlock()
	if err != nil || !reflect.DeepEqual(again, got) || asked != 1 {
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
// head, and once the first's claim lapses its retry reads, at the log's end,
// that nothing landed, and is refused as moved. The first attempt, decided
// after that read at the log's end where the head is past its base, is
// refused as moved too, so the retry's 412 was the truth and stays it.
//
// Mutation: re-aim a retry the read finds not landed at the moved head, and
// the operation lands a version after its 412.
func TestARetryReadNotLandedWhileItsFirstAttemptIsInFlightStaysRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t, options{})
	ctx := t.Context()
	gate := &gatedWrites{Writes: h.deps.Writes, entered: make(chan struct{}), release: make(chan struct{})}
	deps := h.deps
	deps.Writes = gate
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
	h.clock.advance(artifactupload.ClaimLease)
	var moved *artifactsdomain.VersionMoved
	_, _, retryErr := node.Publish(ctx, k, req)
	close(gate.release)
	firstAttempt := <-firstErr
	if !errors.As(retryErr, &moved) || len(h.asks()) != 1 {
		t.Fatalf("the retry beside its first attempt in flight answered %v after %d reads, want it moved "+
			"after one", retryErr, len(h.asks()))
	}
	if !errors.As(firstAttempt, &moved) {
		t.Fatalf("the first attempt, decided after the retry's read, answered %v, want it moved", firstAttempt)
	}
	if _, _, err := node.Publish(ctx, k, req); !errors.As(err, &moved) {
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
// data nodes none of which serves the read does.
type unservedReads struct {
	artifactupload.Reads
	unserved atomic.Bool
}

var errLandedUnserved = errors.New("no data node serves artifacts.landed")

func (r *unservedReads) Landed(ctx context.Context, id artifacts.ID, opID string, fresh statelog.Freshness) (
	artifactsdomain.Landed, error) {
	if r.unserved.Load() {
		return artifactsdomain.Landed{}, errLandedUnserved
	}
	return r.Reads.Landed(ctx, id, opID, fresh)
}

// A RETRY WHOSE LANDED READ NOBODY SERVES IS UNANSWERED, NEVER MOVED: the read
// failing says nothing about what landed, so the retry answers the failure
// (503 at the API), keeps its operation's record for the next attempt, and
// that attempt, once a node serves the read, is answered with what landed.
//
// Mutation: answer a failed landed read as not landed, and the retry is
// refused 412 for a version its own operation made.
func TestARetryWhoseLandedReadNobodyServesIsUnansweredNeverMoved(t *testing.T) {
	t.Parallel()
	var reads *unservedReads
	g := newLandedRig(t, func(r artifactupload.Reads) artifactupload.Reads {
		reads = &unservedReads{Reads: r}
		reads.unserved.Store(true)
		return reads
	})
	ctx := t.Context()
	if _, _, err := g.node.Publish(ctx, g.k, g.req); err == nil {
		t.Fatal("premise: the first attempt's answer was not lost")
	}
	if _, _, err := g.node.Publish(ctx, g.k, g.req); !errors.Is(err, errLandedUnserved) {
		t.Fatalf("the retry beside no node serving the read answered %v, want that failure", err)
	}
	reads.unserved.Store(false)
	got, _, err := g.node.Publish(ctx, g.k, g.req)
	if err != nil || got.Number != 2 || got.Result.OpID != g.landedAs().OpID {
		t.Errorf("the retry once a node serves the read answered version %d, %v; want the landed version 2",
			got.Number, err)
	}
}
