package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/codesearch"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// EACH SIGNED CHANNEL'S GUARDS COUNT INTO THAT CHANNEL'S GAUGE: every guard a
// channel binds moves one reading, so two guards on one channel read their
// sum and another channel's guards read apart.
//
// Mutation: idsHeld drops the channel attribute: both channels share one
// series, red.
func TestEachSignedChannelsGuardsCountIntoItsOwnGauge(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	meter := idsHeld(rec)
	first, second := meter("estate"), meter("estate")
	first(3)
	second(4)
	second(-2)
	meter("code.search")(1)
	got := map[string]float64{}
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld {
			got[s.Attrs["channel"]] = s.Value
		}
	}
	if got["estate"] != 5 || got["code.search"] != 1 || len(got) != 2 {
		t.Errorf("ids_held reads %v, want estate 5 and code.search 1", got)
	}
}

// A WITHDRAWN CODE-SEARCH ANSWERER'S IDS LEAVE THE GAUGE: a failed start is
// torn down and retried, each start serving an answerer of its own, so the
// gauge counts only the ids of the one serving now, never every start's.
//
// Mutation: the withdrawal does not close the answerer: code.search reads 2,
// red.
func TestAWithdrawnCodeSearchAnswerersIDsLeaveTheGauge(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := newCodeSearchWire(recordseal.OneKey("k1", "the code search gauge's fleet key material"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{codeSearchWire: wire, metrics: rec, answerBudget: queue.NewAnswerBudget(nil)}
	ask := func() {
		t.Helper()
		sealed, err := wire.SealRequest(codesearch.Request{Version: codesearch.Protocol, ID: signedask.NewID(),
			Deadline: time.Now().Add(time.Minute), BudgetMS: signedask.WaitMS(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.askCodeSearch(t.Context(), sealed, func([]byte) bool { return true }); err != nil {
			t.Fatal(err)
		}
	}
	failed, err := e.serveCodeSearch(t.Context(), "git-a", noCodeReads{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	ask()
	if n := idsHeldOf(rec, codesearch.Channel); n != 1 {
		t.Fatalf("after one search the first answerer holds %v ids, want 1", n)
	}
	if err := failed(t.Context()); err != nil {
		t.Fatal(err)
	}
	retried, err := e.serveCodeSearch(t.Context(), "git-a", noCodeReads{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = retried(context.Background()) })
	ask()
	if n := idsHeldOf(rec, codesearch.Channel); n != 1 {
		t.Errorf("after the retried answerer's one search the gauge reads %v ids, want 1", n)
	}
}

// noCodeReads is a node's git reads that a search assigning it nothing never
// reaches.
type noCodeReads struct{}

func (noCodeReads) Read(context.Context, gitlet.GitQuery) (gitlet.GitAnswer, error) {
	return gitlet.GitAnswer{}, errors.New("no repository is assigned here")
}

// idsHeldOf is channel's ids_held reading in rec.
func idsHeldOf(rec *metrics.Recorder, channel string) float64 {
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld && s.Attrs["channel"] == channel {
			return s.Value
		}
	}
	return 0
}
