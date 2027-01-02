package engine

import (
	"fmt"
	"math"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodememory"
)

// JoinMemoryShort is that a machine has less memory than this company's agents need of a node on it, in bytes. IT HEARS SO AS IT ASKS, before
// anybody is asked to let it in: it would have the company's keys by then, and refuse the company at every start ([ErrBoxMemoryShort]).
type JoinMemoryShort struct{ Has, Needs int64 }

func (e *JoinMemoryShort) Error() string {
	return fmt.Sprintf("engine: this company's agents need %s of memory on a server that joins, and this one has %s", e.Least(), e.Had())
}

// Had is what the machine has, for whoever reads it. ROUNDED DOWN, and [JoinMemoryShort.Least] up, so that the one never looks like enough for the
// other.
func (e *JoinMemoryShort) Had() string { return inGiB(e.Has, math.Floor) }

// Least is what it needs, for whoever reads it.
func (e *JoinMemoryShort) Least() string { return inGiB(e.Needs, math.Ceil) }

// holdsCompany refuses the machine is where a node with settings on it would refuse the company that this node runs, by the floors that every node
// holds itself to as it starts. One that couldn't tell its memory finds out there.
func (e *Engine) holdsCompany(settings nodejoin.Settings, is nodejoin.Machine) error {
	c := e.Company()
	if is.Memory == 0 || c == nil || c.Config == nil {
		return nil
	}
	b, err := config.ParseBootstrap([]byte(settings.File), config.EnvOnly())
	if err != nil {
		return err
	}
	n := nodeshape.Node(b.Profile(""), b, e.backends.filesIn(b.Store.Objects), max(is.Cores, 1))
	n.PageCacheSized, n.Parent, n.Runs = pageCacheSized(), true, c.Config.HostRuns()
	fits := func(bytes int64) bool { return e.floorsOn(b, n, nodememory.Memory{Bytes: bytes}, false) == nil }
	if has := int64(min(is.Memory, math.MaxInt64)); !fits(has) { //nolint:gosec // held to the most that it converts to
		return &JoinMemoryShort{Has: has, Needs: nodebudget.LeastMemory(fits)}
	}
	return nil
}
