package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
)

// EVERY DAMAGED REPOSITORY COPY OF THE FLEET, REPAIRED AT ONE ASKING. Any node
// asks ([Engine.RepairCode]) and every live Gitlet node begins repairing the
// copies it knows are damaged (host.Server.RepairDamaged), answering at once
// with which they are and why each stands damaged. What the repairs come to is
// the alarm's to say: code_copy_damaged stands for as long as a copy does.
//
// NO REPOSITORY IS NAMED in the request: a node repairs what its own cache
// knows, so whoever asks need not say which copy of which node.
//
// SIGNED, unlike the status answerer (codestatus.go), since a node carries it
// out. Registered with the host and withdrawn before it stops
// ([Engine.buildGitletHost], [native.stopGitletHost]).

// codeRepairChannel names the signed channel a repair crosses.
const codeRepairChannel = "code.repair"

// codeRepairClockAllowance is how far the channel lets an asker's clock and a
// Gitlet node's stand apart: twice [objstore.AssumedClockSkew], the most two
// machines differ before `clock_skew` is raised. A copy of a request taken
// inside it after a restart begins the repairs of copies that are damaged
// anyway ([codeRepairAsk.Binding]).
const codeRepairClockAllowance = 2 * objstore.AssumedClockSkew

// codeRepairVersion is the request and reply version this build speaks: a node
// takes, and an asker reads, no other.
const codeRepairVersion = 1

// codeRepairBudget is how long a repair waits for the Gitlet nodes' answers,
// the status question's ([codeStatusBudget]) for its reason: an answer is what
// a node knows in memory, and no repair is waited for.
const codeRepairBudget = eventfan.FleetReadBudget

// codeCopiesNamed is how many copies one node's reply, and the whole answer,
// names, the rest counted: a repair begins on every one of them whatever is
// named, and 50 are more than a person reads, for some 8 KiB.
const codeCopiesNamed = 50

// CodeCopy is one damaged copy a Gitlet node is repairing.
type CodeCopy struct {
	// Repository is the repository's name.
	Repository string `json:"repository"`
	// Node is the Gitlet node whose copy it is.
	Node string `json:"node"`
	// Why is what had stopped its repair until now.
	Why cache.Unrepaired `json:"why"`
}

// CodeRepairs is what one asking set about.
type CodeRepairs struct {
	// Copies is how many copies are being repaired, and Named the first
	// [codeCopiesNamed] of them, by repository and node.
	Copies int
	Named  []CodeCopy
	// Coverage is every live Gitlet node, and whether it answered: one that did
	// not may hold damaged copies nobody set about.
	Coverage eventfan.Coverage
}

// codeRepairAsk asks Gitlet nodes to repair what they know is damaged.
type codeRepairAsk struct {
	Version  int       `json:"v"`
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	// Nodes are the Gitlet nodes asked. One it does not name takes nothing.
	Nodes []string `json:"nodes"`
}

// Binding is the ask's id and deadline (internal/signedask). It names no boot:
// a copy of it taken again by a node that restarted has that node repair what
// it knows is damaged then, which is what the first one asked for.
func (a codeRepairAsk) Binding() (string, time.Time) { return a.ID, a.Deadline }

// codeRepairReply is one node's answer.
type codeRepairReply struct {
	Version int    `json:"v"`
	Request string `json:"request"`
	Node    string `json:"node"`
	// Copies is how many copies the node is repairing, and Named the first of
	// them.
	Copies int        `json:"copies"`
	Named  []CodeCopy `json:"named,omitempty"`
}

func (r codeRepairReply) Answers() string { return r.Request }

// codeRepairWireT is the channel's envelopes.
type codeRepairWireT = signedask.Channel[codeRepairAsk, codeRepairReply]

// newCodeRepairWire builds this node's envelopes over the fleet keyring every
// state-log record is signed under.
func newCodeRepairWire(ring recordseal.Keyring) (*codeRepairWireT, error) {
	wire, err := signedask.New[codeRepairAsk, codeRepairReply](codeRepairChannel, ring, codeRepairClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the code repair channel's envelopes: %w", err)
	}
	return wire, nil
}

// damagedRepairer is Gitlet's host as a repair asks it (host.Server).
type damagedRepairer interface {
	RepairDamaged() ([]cache.DamagedCopy, error)
}

// serveCodeRepair makes this node, node, an answerer of topics.CodeRepair over
// h, and answers what withdraws it. A node with no broker answers nobody, and
// is handed a withdrawal that does nothing.
func (e *Engine) serveCodeRepair(ctx context.Context, node string, h damagedRepairer) (queue.Unsubscribe, error) {
	if e.backends == nil || e.backends.Queue == nil {
		return func(context.Context) error { return nil }, nil
	}
	taken := e.codeRepairWire.Guard(idsHeld(e.metrics))
	stop, err := e.backends.Queue.Serve(ctx, topics.CodeRepair, 1, answerCodeRepair(e.codeRepairWire, taken, node, h))
	if err != nil {
		taken.Close()
		return nil, err
	}
	return func(ctx context.Context) error {
		defer taken.Close()
		return stop(ctx)
	}, nil
}

// errCodeRepairNotTaken is an ask this node does not carry out: another's, one
// it cannot read, or one it took already. Answered with nothing.
var errCodeRepairNotTaken = errors.New("engine: a code repair not to be taken")

// answerCodeRepair is node's answerer of one ask: it begins the repairs and
// answers what it is repairing.
func answerCodeRepair(wire *codeRepairWireT, taken *signedask.Guard, node string, h damagedRepairer) queue.AnswerFunc {
	return func(ctx context.Context, raw []byte) ([]byte, error) {
		admitted := wire.AdmitTo(raw, taken, time.Now(), func(ask codeRepairAsk) bool {
			return ask.Version == codeRepairVersion && slices.Contains(ask.Nodes, node)
		})
		switch admitted.Disposition {
		case signedask.Admitted:
		case signedask.Tampered:
			log.ErrorContext(ctx, "code_repair_refused", "disposition", string(admitted.Disposition),
				"detail", admitted.Why+"; nothing was repaired")
			return nil, fmt.Errorf("%w: the fleet did not sign it", errCodeRepairNotTaken)
		default:
			return nil, fmt.Errorf("%w: %s", errCodeRepairNotTaken, admitted.Why)
		}
		damaged, err := h.RepairDamaged()
		if err != nil {
			return nil, fmt.Errorf("engine: repair this node's damaged copies: %w", err)
		}
		copies, named := namedCopies(node, damaged)
		return wire.SealReply(codeRepairReply{Version: codeRepairVersion, Request: admitted.Request.ID, Node: node,
			Copies: copies, Named: named})
	}
}

// namedCopies is how many copies of node's are damaged, and the first
// [codeCopiesNamed] of them.
func namedCopies(node string, damaged []cache.DamagedCopy) (int, []CodeCopy) {
	var named []CodeCopy
	for _, d := range damaged[:min(len(damaged), codeCopiesNamed)] {
		named = append(named, CodeCopy{Repository: d.Name, Node: node, Why: d.Why})
	}
	return len(damaged), named
}

// RepairCode has every live Gitlet node repair the copies it knows are damaged,
// and answers which those are once every node has answered or
// [codeRepairBudget] ended. A node with no broker is its whole fleet and asks
// its own host.
func (e *Engine) RepairCode(ctx context.Context) (CodeRepairs, error) {
	if e.backends == nil || e.backends.Queue == nil {
		return e.repairOwnCode()
	}
	nodes, err := e.gitRoster(ctx)
	if err != nil {
		return CodeRepairs{}, err
	}
	if len(nodes) == 0 {
		return codeRepairs(nil, nil), nil
	}
	ctx, cancel := context.WithTimeout(ctx, codeRepairBudget)
	defer cancel()
	ask := codeRepairAsk{Version: codeRepairVersion, ID: signedask.NewID(), Deadline: time.Now().Add(codeRepairBudget),
		Nodes: nodes}
	sealed, err := e.codeRepairWire.SealRequest(ask)
	if err != nil {
		return CodeRepairs{}, fmt.Errorf("engine: seal a code repair: %w", err)
	}
	replies := map[string]codeRepairReply{}
	err = e.backends.Queue.AskEach(ctx, topics.CodeRepair, sealed, func(body []byte) bool {
		reply, why, openErr := e.codeRepairWire.OpenReply(body, ask.ID)
		switch {
		case openErr != nil || why != "":
			log.WarnContext(ctx, "code_repair_reply_refused",
				"detail", "a reply to a code repair that did not verify was not read")
		case reply.Version == codeRepairVersion && slices.Contains(nodes, reply.Node):
			if _, told := replies[reply.Node]; !told {
				replies[reply.Node] = reply
			}
		}
		return len(replies) < len(nodes)
	})
	if err != nil && !errors.Is(err, queue.ErrNobodyServes) { // Which each node's coverage says.
		return CodeRepairs{}, fmt.Errorf("engine: ask the Gitlet nodes to repair their damaged copies: %w", err)
	}
	return codeRepairs(nodes, replies), nil
}

// repairOwnCode is [Engine.RepairCode] on a node with no broker.
func (e *Engine) repairOwnCode() (CodeRepairs, error) {
	h, ok := e.GitletHost()
	if !ok {
		return codeRepairs(nil, nil), nil
	}
	node := e.selfNode()
	damaged, err := h.RepairDamaged()
	if err != nil {
		return CodeRepairs{}, fmt.Errorf("engine: repair this node's damaged copies: %w", err)
	}
	copies, named := namedCopies(node, damaged)
	return codeRepairs([]string{node}, map[string]codeRepairReply{node: {Node: node, Copies: copies, Named: named}}), nil
}

// codeRepairs is what replies say of the nodes asked, complete only where each
// of them answered and there was one to ask.
func codeRepairs(asked []string, replies map[string]codeRepairReply) CodeRepairs {
	out := CodeRepairs{Named: []CodeCopy{}, Coverage: eventfan.Coverage{
		Nodes: make([]eventfan.NodeCoverage, 0, len(asked)), Complete: len(asked) > 0}}
	for _, node := range slices.Sorted(slices.Values(asked)) {
		reply, answered := replies[node]
		cover := eventfan.NodeCoverage{ID: node, Answered: answered}
		if !answered {
			cover.Error = fmt.Sprintf("did not answer inside %s", codeRepairBudget)
			out.Coverage.Complete = false
		}
		out.Coverage.Nodes = append(out.Coverage.Nodes, cover)
		out.Copies += reply.Copies
		out.Named = append(out.Named, reply.Named...)
	}
	slices.SortFunc(out.Named, func(a, b CodeCopy) int {
		return cmp.Or(cmp.Compare(a.Repository, b.Repository), cmp.Compare(a.Node, b.Node))
	})
	out.Named = out.Named[:min(len(out.Named), codeCopiesNamed)]
	return out
}
