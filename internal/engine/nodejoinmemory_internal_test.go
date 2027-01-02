package engine

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/nodejoin"
)

// A SERVER THAT IS TOO SMALL FOR THE COMPANY'S AGENTS HEARS SO AS IT ASKS, with how much it takes, and nobody is asked to let it in: it would
// have the company's keys by then, and refuse the company at every start. That is where a node on it would refuse, and nowhere else. The code is
// still good, for a larger one.
//
// Mutations, each red: judge no memory; judge a machine that couldn't tell its own; leave the company's runs out; take one that is a mebibyte
// short; give the join to the machine all the same.
func TestAServerTooSmallForTheAgentsHearsSoAsItAsks(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	f.epoch.current.Store(companyFor(t, `
name: Acme
providers:
  sandbox: {local: {state_dir: /tmp/acme}, default_run_in: direct}
  llm:
    zulu: {model: sonnet}
roles:
  - {name: Founder, handle: founder, kind: human}
  - {name: CEO, llm: zulu}
`))
	small := f.joins(t, "small")
	small.memory = 1 << 30
	_, err := small.hears(t)
	short, is := errors.AsType[*JoinMemoryShort](err)
	if !is || short.Has != 1<<30 || short.Needs <= short.Has {
		t.Fatalf("a server with 1 GiB hears %v", err)
	}
	if join, _ := small.shown(t); join.Step != nodejoin.Open || join.Machine != nil {
		t.Errorf("whoever lets servers in sees %+v of it, want a code that nobody asked with", join)
	}

	least := int(short.Needs >> 20)
	node := func(mib int) error {
		e := sizedNode(mib, nil, "seats")
		e.cores, e.hasParent = 8, true
		e.companyWork.Store(&companyWork{runs: f.Company().Config.HostRuns()})
		m, _ := e.readMemory()
		return e.floorsOn(e.boot, e.budgetNode(e.boot), m, false)
	}
	if over, under := node(least), node(least-1); over != nil || !errors.Is(under, ErrBoxMemoryShort) {
		t.Errorf("it is told that it takes %d MiB, where a node with that says %v, and one with a mebibyte less %v", least, over, under)
	}

	larger := f.with(t, small.code, "larger")
	larger.memory = uint64(short.Needs - 1<<20)
	if _, err := larger.hears(t); !errors.As(err, &short) {
		t.Errorf("with a mebibyte less than it takes it hears %v", err)
	}
	larger.memory = uint64(short.Needs)
	larger.asks(t, nodejoin.Asked)

	silent := f.joins(t, "silent")
	silent.memory = 0
	silent.asks(t, nodejoin.Asked)
}
