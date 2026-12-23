package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// storeCounted is a harness whose run's model requests are counted off its own
// session store, asked through the box, live ([Runner.Count]) and at its
// collection alike ([Runner.Collect]): a store the box's files cannot be read
// off a byte at a time.
type storeCounted interface {
	// storeRequests is what the store holds of the run; ok is false while the
	// run has not recorded where it began in the store.
	storeRequests(ctx context.Context, box sandbox.Sandbox, paths Paths) (held storeTally, ok bool, err error)
}

// storeTally is what a store holds of a run ([storeCounted]).
type storeTally struct {
	// requests is the requests known to be the run's.
	requests int
	// unplaced is how many of the store's logs could not be told to be the run's
	// or another's, whose requests are not among them, and names the first few.
	unplaced int
	names    []string
}

// named is the logs in names and how many more there are.
func (t storeTally) named() string {
	names := strings.Join(t.names, ", ")
	if n := t.unplaced - len(t.names); n > 0 {
		names += fmt.Sprintf(" and %d more", n)
	}
	return names
}

// errStoreAnswer is a store the box answered for with no count: a file that is
// not the store its harness writes, which a retry would read again.
var errStoreAnswer = errors.New("executor: the run's session store does not read as its harness writes it")

// uncountedStore is an [errStoreAnswer] whose store says why, for the failure of
// a capped run ([uncountedCapWhat]).
type uncountedStore struct{ what string }

func (e *uncountedStore) Error() string {
	return "executor: the record of the run's requests " + e.what
}

func (e *uncountedStore) Unwrap() error { return errStoreAnswer }

// storeCountWait bounds one count asked of the box, which answers
// [errStoreAnswer] past it: 32 s, as [sandbox.FailureReadWait] bounds the
// collection's other read of a file whose length is the box's to choose. One
// past it is likely waiting on what was put in a record's place once it was
// judged, and would hold the collection for the box's own two minutes
// ([sandbox.ControlTimeout]) a count.
const storeCountWait = sandbox.FailureReadWait

// boundedInBox is cmd, a question asked of the box, ending IN THE BOX at wait
// with every process it started: an exec's timeout stops only the engine's wait
// ([sandbox.Sandbox.Exec]), and a count stuck on a pipe put in a record's place
// would pile up a process a tick until the box ends. A watcher KILLs the
// shell's process group at wait; a cmd ending first TERMs it, and its trap
// KILLs its sleep (`$!`): a TERM landing before the sleep's exec is caught by
// the handler it inherits, and lost. Neither waits on the other: busybox ash's
// wait can miss a child's end there. `-$$` is the shell's own group in every
// cell: a direct exec is detached into one, a container's or a pod's leads its
// session (runc; local_box.go's containerBox.StartBackground), and where a
// runtime leads none the kill finds no such group, since a live shell's pid
// names one only it leads. Its stdio is /dev/null, so no exec waits on it.
func boundedInBox(cmd string, wait time.Duration) string {
	return fmt.Sprintf("( trap 'kill -s KILL $! 2> /dev/null; exit 0' TERM; sleep %d & wait $!; "+
		"kill -s KILL -- -$$ ) > /dev/null 2>&1 < /dev/null & crw=$!\n( %s\n)\ncrx=$?; kill $crw 2> /dev/null; "+
		"exit $crx\n",
		int(wait.Seconds()), cmd)
}

// unreadStore is why a store's count could not be read where the box answered
// ([refusedRecord], [errStoreAnswer]), "" for a box that did not or no error.
func unreadStore(err error) sandbox.WithheldReason {
	if errors.Is(err, errStoreAnswer) {
		return sandbox.WithheldRefused
	}
	return refusedRecord(err)
}

// storeCount is one live count of a job off its harness's store
// ([storeCounted]): each read asks the store again, and the count never goes
// down.
type storeCount struct {
	harness  storeCounted
	inFlight int
	most     sandbox.RequestCount
}

// Read implements [boxCount].
func (c *storeCount) Read(ctx context.Context, box sandbox.Sandbox) (sandbox.RequestCount, error) {
	box = homeFiles(box)
	held, ok, err := c.harness.storeRequests(ctx, box, PathsFor(box))
	if err != nil || !ok {
		return c.most, err
	}
	c.most = sandbox.RequestCount{Requests: max(c.most.Requests, held.requests), InFlight: c.inFlight}
	return c.most, nil
}

// storeRequests implements [storeCounted]: the model responses Hermes's store
// holds for the run's session tree past where the run began
// ([Paths.HermesRunStart], hermes_carry.py's requests): its assistant rows, a
// delegated subagent's child session's among them (0.23.3's code), but the
// notes Hermes writes as one, each response once by its message_uid, which an
// in-place compaction's copies keep (a copy of an earlier launch's counts
// not). Measured on 0.23.3: as many as the main loop's calls, a capped run's
// summary included, each within 0.35 s; a request an end cuts off leaves no
// row. ONE EXEC A READ: a capped run costs its box one a
// tick. NOT COUNTED, only at the cap's own stop: the first of a summary asked
// twice for an empty answer, and both of a summary that fails (Hermes's code).
// Nor an auxiliary call (a compression's summary, a title), which is spend.
func (Hermes) storeRequests(ctx context.Context, box sandbox.Sandbox, paths Paths) (storeTally, bool, error) {
	raw, err := box.ReadFile(ctx, paths.HermesRunStart())
	if err != nil {
		return storeTally{}, false, fmt.Errorf("executor: reading where the run began in its Hermes session: %w", err)
	}
	session, from, ok := strings.Cut(strings.TrimSpace(string(raw)), " ")
	after := lineCount(from)
	if len(bytes.TrimSpace(raw)) == 0 {
		return storeTally{}, false, nil
	}
	if !ok || after < 0 || !sandbox.ValidSessionID(session) {
		return storeTally{}, false, fmt.Errorf("executor: where the run began in its Hermes session reads %q: %w",
			firstLine(string(raw), transcriptDetailLimit), errStoreAnswer)
	}
	q := shellword.Quote
	res, err := box.Exec(ctx, boundedInBox(hermesCarryAsk(paths, fmt.Sprintf("requests %s %s %d",
		q(paths.HermesStateDB()), q(session), after)), storeCountWait),
		sandbox.ExecOptions{TimeoutSec: storeCountWait.Seconds()})
	if err != nil {
		return storeTally{}, false, fmt.Errorf("executor: counting the run's requests in its Hermes session: %w", err)
	}
	count, said := strings.CutPrefix(hermesCarryAnswer(res), "crewlet-carry ok ")
	n, err := strconv.Atoi(count)
	if !said || err != nil || n < 0 {
		return storeTally{}, false, fmt.Errorf("executor: counting the run's requests in its Hermes session answered %q: %s: %w",
			firstLine(res.Stdout, transcriptDetailLimit), firstLine(res.Stderr, transcriptDetailLimit), errStoreAnswer)
	}
	return storeTally{requests: n}, true, nil
}
