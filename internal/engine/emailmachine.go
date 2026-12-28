package engine

import (
	"context"
	"fmt"
	"math"
	"sort"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodememory"
)

// WHAT A MAIL SERVER NEEDS OF THE MACHINE IT RUNS ON.
//
// WHAT EMAIL MAY TAKE OF THE MEMORY is a line of the node's (internal/nodebudget, "Its agents' email"):
// the processes that open emails run beside the engine, and so do the programs of the models that
// check them. A server without room for it takes no email, since the next heavy one would end an
// agent's run there, or the engine.

// emailLine is what this node keeps of its memory for the email of c's agents, 0 where it is none
// of c's mail servers.
func (e *Engine) emailLine(c *config.Company) int64 {
	if !e.mailServer() || !c.EmailOn() {
		return 0
	}
	return nodebudget.EmailLine(c)
}

// emailFits is whether a node of bytes holds n, its line for email among it, beside what it can't
// do without: the floors that it starts by, and the engine's own share, which nothing holds a
// node to that has neither Gitlet nor boxes.
func (e *Engine) emailFits(boot *config.Bootstrap, n nodebudget.Node, bytes int64, gitlet bool) bool {
	return e.floorsOn(boot, n, nodememory.Memory{Bytes: bytes}, gitlet) == nil && (gitlet || n.Holds(bytes))
}

// testEmailMemory is the test `memory`: whether this node has room for what email may take.
//
// OF THE MEMORY IT HAS NOW AND THE SETTINGS IT RUNS NOW, and not of the line that it kept at its
// start: a container is given more in place, and a model gets more slots with a revision. The
// programs of modules and Ask Crewlet's box give way to email, as they do at a start.
func (e *Engine) testEmailMemory(context.Context) coord.MailTest {
	read := e.gitMemory
	if read == nil {
		read = nodememory.Read
	}
	has, err := read()
	if err != nil {
		return coord.MailTest{Answer: coord.MailCantTell, Said: fmt.Sprintf("How much memory this server has can't be read: %v.", err)}
	}
	c := e.Company().Config
	n, gitlet := e.budgetNode(e.boot), e.hostsGit(builtFrom(c))
	n.Runs, n.Programs, n.Assistant, n.Email = c.HostRuns(), false, false, e.emailLine(c)
	fits := func(bytes int64) bool { return e.emailFits(e.boot, n, bytes, gitlet) }
	atOnce, _ := nodebudget.EmailChecks(c)
	if !fits(has.Bytes) {
		levers := fmt.Sprintf("Give it more, lower `max_concurrent` of the models that check email (they check up to %d at once), "+
			"or have another server take the email", atOnce)
		return refuses("Email may take up to %s of memory here, and beside what else this server does it needs at least %s in all. "+
			"It has %s. %s.", inGiB(n.Email, math.Ceil), inGiB(leastMemory(has.Bytes, fits), math.Ceil),
			inGiB(has.Bytes, math.Floor), levers)
	}
	said := fmt.Sprintf("This server has room for the %s of memory that email may take.", inGiB(n.Email, math.Ceil))
	if held := e.companyWork.Load(); held == nil || held.email < n.Email {
		said += " It keeps that much free from its next start on."
	}
	return coord.MailTest{Answer: coord.MailYes, Said: said}
}

// leastMemory is the least of a node's memory that fits, to the MiB, where has does not. Nothing
// larger than mostMemory is asked about: what does not fit there wants something else than memory.
func leastMemory(has int64, fits func(bytes int64) bool) int64 {
	const mostMemory = 1 << 42 // 4 TiB
	below, enough := has>>20, max(1, has>>20)
	for !fits(enough<<20) && enough<<20 < mostMemory {
		below, enough = enough, 2*enough
	}
	return (below + int64(sort.Search(int(enough-below), func(more int) bool { return fits((below + int64(more)) << 20) }))) << 20
}

// inGiB is a size in GiB to the tenth. What is needed is rounded up and what there is down, so
// that nobody who goes by the two finds a tenth missing.
func inGiB(bytes int64, round func(float64) float64) string {
	return fmt.Sprintf("%.1f GiB", round(float64(bytes)/(1<<30)*10)/10)
}
