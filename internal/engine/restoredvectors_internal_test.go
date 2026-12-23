package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/providers/embeddings"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/statelog"
)

// embedsIn has e embed in the fixtures' space ([putVector]), its own duty stopped first:
// that one ticks as the node starts, and would withdraw vectors that have no page.
func embedsIn(e *Engine, model string, dim int) {
	e.stopEmbedding()
	was := e.Company()
	cfg := *was.Config
	cfg.Providers.Embeddings = &config.EmbeddingProvider{Model: model, Dimensions: dim}
	company := *was
	company.Config = &cfg
	e.epoch.current.Store(&company)
	var provider embeddings.Embedder = embeddings.NewFake(dim)
	e.embeddings.Store(&provider)
}

// quietPages is the pages with nothing to embed or withdraw: the fixtures' vectors have
// no page behind them.
type quietPages struct{}

func (quietPages) Source() search.Source { return search.SourcePage }
func (quietPages) Stale(context.Context, string, int, int, search.Held) ([]search.Document, []string, error) {
	return nil, nil, nil
}
func (quietPages) Coverage(context.Context, string, int) (int, int, error) { return 0, 0, nil }

// THE VECTORS A RESTORED LOG LOST REACH THE NODES THAT NEVER HAD THEM, from the node that
// computes them and still holds them: over the log as the broker brought it back, whose
// sequences the fleet has used again, and with the node started again in between, so
// where it followed the log from is read off its rows. What was written since stands.
//
// Mutations: the comparison left out of the tick; the position left out of the
// checkpoint, and the log's own older record of a page decides nothing.
func TestTheVectorsARestoredLogLostReachTheOtherNodes(t *testing.T) {
	t.Parallel()
	vectors := search.Domain{}.Name()
	d := stageRestoredOwnLogs(t, true, true, false)

	a, back := bootNode(t, &d.a, d.cfg)
	running := a.core.Load().log.Domain(vectors)
	waitUntil(t, 10*time.Second, "node A to find its vectors on another history", func() bool {
		a.core.Load().log.publishPositions(t.Context())
		return running.runner.StreamIdentity() != nil
	})
	reanchorWhatItIsAheadOn(t, a)
	d.holdsSince(t, a)
	a.Stop(context.Background())
	back.Close(context.Background())

	a, back = bootNode(t, &d.a, d.cfg)
	embedsIn(a, "suite-embed", 8)
	s := a.core.Load().log
	at, _, err := statelog.CheckpointOf(t.Context(), s.estate(), s.Domain(vectors).spec.Name)
	if err != nil || at.FollowedFrom != d.since[vectors] || at.At.Seq < at.FollowedFrom {
		t.Fatalf("node A's rows stand at %s and followed the log from %d (%v), want past %d, the first record since",
			at.At, at.FollowedFrom, err, d.since[vectors])
	}
	duty := a.newEmbedDuty(s)
	duty.claim, duty.corpora = nil, []search.Corpus{quietPages{}}
	published := 0
	waitUntil(t, 20*time.Second, "node A to find nothing left that the log lost", func() bool {
		report := duty.tick(t.Context())
		published += report.published
		done, err := a.backends.Store.VectorsCompared(t.Context())
		return err == nil && done.Generation == at.At.Generation
	})
	// THE SIX PAGES OF THE TAIL; "both-sides" was written again since.
	if published != 6 {
		t.Errorf("node A published %d records, want the 6 vectors only it held", published)
	}
	a.Stop(context.Background())
	back.Close(context.Background())

	b, _ := bootNode(t, &d.b, d.cfg)
	d.holdsSince(t, b)
	if n := countRows(t, b, `SELECT COUNT(*) FROM kb_vectors WHERE text_sha = 'tail'`); n != 6 {
		t.Errorf("node B holds %d vectors of the tail, want 6", n)
	}
}

// A RECORD IS JUDGED BY ITS BODY, its signature opened: the frame around it says nothing of
// a vector or a withdrawal. One this fleet did not sign is no record of its rows: an
// applier stops at it. One under a key this node dropped says so, for the duty to judge.
//
// Mutations: the raw log read in place of the verified one; a record nobody signed an
// error; one under a dropped key taken for one nobody signed.
func TestARecordIsComparedByItsBody(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopEmbedding()
	running := e.core.Load().log.Domain(search.Domain{}.Name())
	r := restoredVectors{log: running, db: e.backends.Store, fleet: e.backends.Fleet}

	seq := putVector(t, e, "signed", "text", 1)
	body, there, err := r.Payload(t.Context(), seq)
	if err != nil || !there {
		t.Fatalf("the vector's record at %d is there: %v (%v)", seq, there, err)
	}
	if env, err := search.DecodeEnvelope(body); err != nil || env.Op != search.OpEmbed || env.Subject.ID != "signed" {
		t.Errorf("the record reads %+v (%v), want the vector of \"signed\"", env, err)
	}

	zero := uint64(0)
	forged := search.Subject{Source: search.SourcePage, ID: "forged"}
	at, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+forged.String(), "op-forged", &zero, body)
	if err != nil {
		t.Fatalf("append a record nobody signed: %v", err)
	}
	if body, there, err := r.Payload(t.Context(), at); err != nil || there {
		t.Errorf("a record nobody signed is there: %v, %q (%v), want none and no error", there, body, err)
	}

	signer, err := recordseal.NewSigner(running.domain.Name(), recordseal.OneKey("dropped", "material this node lacks"))
	if err != nil {
		t.Fatal(err)
	}
	dropped := search.Subject{Source: search.SourcePage, ID: "dropped"}
	at, _, err = running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+dropped.String(), "op-dropped", &zero, signer.Seal(body))
	if err != nil {
		t.Fatalf("append a record under a dropped key: %v", err)
	}
	if _, _, err := r.Payload(t.Context(), at); !errors.Is(err, statelog.ErrRecordUnverified) {
		t.Errorf("a record under a dropped key answers %v, want it named", err)
	}
}

// WHAT THE TRIM REMOVED IS ASKED OF THE STREAM THE LOG IS NOW, and an answer nobody could
// give is an error: taken as "nothing", a vector the trim removed is sent as a lost one.
func TestWhatTheTrimRemovedOfTheVectorsIsNotGuessed(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	back := e.backends
	s := e.core.Load().log
	running := s.Domain(search.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r := restoredVectors{log: running, db: back.Store}
	if _, err := r.Removed(t.Context()); err == nil {
		t.Error("with no coordination store to ask, the trim is said to have removed nothing")
	}
	r.fleet = back.Fleet
	quietRetention(t, e)
	name := running.domain.Name()
	row := coord.TrimFloor{Domain: name, Floor: 1, Removed: 1, RemovedFrom: stats.CreatedAt.UTC(), At: time.Now().UTC()}
	if err := back.Fleet.PutFloor(t.Context(), row); err != nil {
		t.Fatalf("publish the floor: %v", err)
	}
	if got, err := r.Removed(t.Context()); err != nil || got != 1 {
		t.Errorf("the trim removed below %d (%v), want 1", got, err)
	}
	row.RemovedFrom = stats.CreatedAt.Add(-time.Hour).UTC()
	if err := back.Fleet.PutFloor(t.Context(), row); err != nil {
		t.Fatalf("publish the floor of the stream before: %v", err)
	}
	if got, err := r.Removed(t.Context()); err != nil || got != 0 {
		t.Errorf("of a stream made since, the trim removed below %d (%v), want nothing", got, err)
	}
}
