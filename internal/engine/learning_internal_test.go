package engine

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// learningCompany builds an epoch whose learning block is the given YAML.
func learningCompany(t *testing.T, block string) *Company {
	t.Helper()
	return companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    gateway:
      model: sonnet
learning:
`+block+`
roles:
  - name: Engineer
    handle: eng
    llm: gateway
`)
}

// engineOver is an engine with a real local store, which every learning
// worker and the retention pass are gated on.
func engineOver(t *testing.T) *Engine {
	t.Helper()
	return &Engine{backends: &Backends{Store: refinementStore(t)}}
}

func refinementStore(t *testing.T) *store.DB {
	t.Helper()
	db := storetest.OpenNode(t, t.TempDir()+"/index.db", store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// EACH REVISION HANDS THE LOOP ITS OWN RETENTION PASS, with the bounds it
// writes: the loop runs whatever the last apply handed it, so the handover
// itself is what is asserted. A company with no model gets it too, since the
// pass calls none.
func TestEachRevisionHandsTheLoopItsOwnRetentionPass(t *testing.T) {
	t.Parallel()
	e := engineOver(t)
	if got := e.retentionPass(nil); got != nil {
		t.Errorf("a node with no company was handed a pass: %+v", got)
	}

	noModels := companyFor(t, `
name: Acme
learning:
  episode_lifecycle:
    max_raw_episodes_per_agent: 40
    non_terminal_max_age_days: 3
    tool_free_max_age_days: 30
roles:
  - name: Engineer
    handle: eng
`)
	got := e.retentionPass(noModels)
	if got == nil {
		t.Fatal("a company with no model was handed no retention pass, though it calls none")
	}
	want := learning.Options{MaxEpisodes: 40, NonTerminalMaxAge: 3 * 24 * time.Hour,
		ToolFreeMaxAge: 30 * 24 * time.Hour}
	if got.Options() != want {
		t.Errorf("pass options = %+v, want the revision's own bounds %+v", got.Options(), want)
	}

	if got := e.retentionPass(learningCompany(t, "  enabled: false\n")); got != nil {
		t.Errorf("a company that turned learning off was handed a pass: %+v", got)
	}
}

// THE WRITE SIDE IS THE EPISODIST ALONE, and needs no model: the reflection
// wake writes a turn's episode on the seat's holder, and nothing else runs on
// it.
func TestTheReflectionWorkersAreTheEpisodistAlone(t *testing.T) {
	t.Parallel()
	e := engineOver(t)
	noModels := companyFor(t, "name: Acme\nroles:\n  - name: Engineer\n    handle: eng\n")
	workers := e.buildReflectionWorkers(noModels)
	if len(workers) != 1 || workers[0].Name() != learning.EpisodistSource {
		t.Fatalf("workers = %v, want the episodist alone", workers)
	}
	if got := e.buildReflectionWorkers(learningCompany(t, "  enabled: false\n")); len(got) != 0 {
		t.Errorf("a company that turned learning off was handed workers: %v", got)
	}
}
