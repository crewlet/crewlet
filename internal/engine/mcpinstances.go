package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/tools"
)

// EACH MCP INSTANCE'S HEALTH, read where it lives. A node knows its own
// children (the shared servers' and each held seat's) and no peer's: its status
// record carries each server's bounded counts ([coord.MCPServerStatus]), and a
// server's page asks the nodes holding its instances for the rest when opened,
// as a turn's detail is read (ADR-0021), so nothing a seat count multiplies is
// stored or rides the status record. The row and the page read the same
// [mcpReading], so a row failing on a node is one whose instances there failed,
// for the same reason. Peers are asked over the broker's ephemeral request and
// reply ([topics.ObserveMCPInstances]) within [mcpInstanceReadBudget]; one that
// does not answer is named so, never read as holding nothing. Not a signed
// channel: it reads a node's memory and instructs nothing; a reply names its
// request's id, so a stray reply is never read as this one's.

// EVERY INSTANT IS DATED ON THE ASKING NODE'S CLOCK: a peer answers each as
// the span before it built its answer, on its own clock, and the asker dates
// that span back from when it heard the reply ([mcpInstanceWire.dated]), its
// own instances alike. A peer's clock ahead would otherwise make its old
// failure the server's latest. The reply's latency makes an instant read up
// to that much LATER than it was, never earlier, within the read's budget.

// mcpInstanceReadBudget is the fleet's history read budget
// ([eventfan.FleetReadBudget]): the same kind of read, a person's screen waiting
// on every node's memory, which names a node not answered by then rather than
// wait on it.
const mcpInstanceReadBudget = eventfan.FleetReadBudget

// mcpInstancesWire is the reply shape this build speaks, and
// mcpInstancesAsk the request's. Evolution is a new version, since a field a
// peer did not send would read as a zero. Every version's request opens with
// {v, id, nodes}, so a node named in a request it cannot read refuses it,
// stamped with its own reply version, and an asker reads a refusal before the
// version: a peer on another build is named so, never waited out. The request
// is unchanged since its first version, so an older node still answers it, in
// a reply this build refuses by name.
const (
	mcpInstancesWire = 2
	mcpInstancesAsk  = 1
)

// mcpInstancesRequest asks the nodes named for their instances of one server.
type mcpInstancesRequest struct {
	Version int      `json:"v"`
	ID      string   `json:"id"`
	Server  string   `json:"server"`
	Nodes   []string `json:"nodes"`
}

// mcpInstancesReply is one node's answer: its instances of the server, at most
// [coord.MaxMCPInstances] of them, and how many it holds.
type mcpInstancesReply struct {
	Version   int               `json:"v"`
	ID        string            `json:"id"`
	Node      string            `json:"node"`
	Instances []mcpInstanceWire `json:"instances"`
	Count     int               `json:"count"`
	// Refused is why the node answered nothing: a request in a version it
	// cannot read. Read before the version, which is the refuser's own.
	Refused string `json:"refused,omitempty"`
}

// mcpInstanceWire is one instance as a node answers it: [coord.MCPInstance]
// with each instant the span before the answer was built, on the answering
// node's clock. An absent span is no instant, never "just now".
type mcpInstanceWire struct {
	Server        string                 `json:"server"`
	Seat          uuid.UUID              `json:"seat"`
	Node          string                 `json:"node"`
	State         coord.MCPInstanceState `json:"state"`
	SinceFor      *time.Duration         `json:"since_for,omitempty"`
	Restarts      int                    `json:"restarts"`
	Tools         int                    `json:"tools"`
	Failure       *mcpFailureWire        `json:"failure,omitempty"`
	Wait          string                 `json:"wait,omitempty"`
	LastFailure   *mcpFailureWire        `json:"last_failure,omitempty"`
	LastAnswerAgo *time.Duration         `json:"last_answer_ago,omitempty"`
}

// mcpFailureWire is [coord.MCPInstanceFailure] as a node answers it, its
// instant a span as [mcpInstanceWire]'s are.
type mcpFailureWire struct {
	Class string         `json:"class"`
	Said  string         `json:"said"`
	Ago   *time.Duration `json:"ago,omitempty"`
}

// spanBefore is how long before built t was, none for the zero instant;
// never negative, so an instant past the build (a clock stepped back) is
// "just now".
func spanBefore(built, t time.Time) *time.Duration {
	if t.IsZero() {
		return nil
	}
	ago := max(built.Sub(t), 0)
	return &ago
}

// datedAgo is the instant ago before heard, the zero instant for none, and
// never after heard, whatever a peer sent.
func datedAgo(heard time.Time, ago *time.Duration) time.Time {
	if ago == nil {
		return time.Time{}
	}
	return heard.Add(-max(*ago, 0))
}

// dated is w on this node's clock, its spans counted back from heard: when
// this node heard the answer, or built it for its own instances.
func (w mcpInstanceWire) dated(heard time.Time) coord.MCPInstance {
	failure := func(f *mcpFailureWire) *coord.MCPInstanceFailure {
		if f == nil {
			return nil
		}
		return &coord.MCPInstanceFailure{Class: f.Class, Said: f.Said, At: datedAgo(heard, f.Ago)}
	}
	return coord.MCPInstance{Server: w.Server, Seat: w.Seat, Node: w.Node, State: w.State,
		Since: datedAgo(heard, w.SinceFor), Restarts: w.Restarts, Tools: w.Tools,
		Failure: failure(w.Failure), Wait: w.Wait, LastFailure: failure(w.LastFailure),
		LastAnswer: datedAgo(heard, w.LastAnswerAgo)}
}

// mcpReading is one instance as this node holds it at the moment it is read:
// its start's outcome, judged against what its bridge says now.
type mcpReading struct {
	server   string
	seat     uuid.UUID
	state    coord.MCPInstanceState
	since    time.Time
	restarts int
	tools    int
	// unlisted are the entry's tool_annotations keys this instance's
	// listing names no tool for.
	unlisted []string
	// refused and shadowed are what its tools lost to their names, read only
	// where a bridge still supervises it.
	refused  []mcp.RefusedTool
	shadowed []mcp.ShadowedTool
	// failure is why a failed instance is not serving, and class its class;
	// wait is what a waiting one waits for.
	failure error
	class   mcp.FailureClass
	wait    *credentialMissing
	// last is the latest failure, kept after the instance came back, and
	// answered when it last answered.
	last     *mcp.Failure
	answered time.Time
}

// mcpReadings is every instance this node holds, sorted by server then seat,
// each AS IT IS: an instance its bridge still supervises is read off the
// bridge's own record, so a child that died since its start reads failed,
// with what took it down, until it is back.
//
// A seat's child held back for a credential a provisioning pass has not sealed
// yet is WAITING, and JUDGED AGAIN AT EVERY READ against what the integration
// minting it last recorded ([credentialMissing.judged]): see [Engine.mcpStatus].
func (e *Engine) mcpReadings(ctx context.Context) []mcpReading {
	// The surface each instance is filed into: the epoch's registry for a
	// shared server, the seat's own for a seat's child.
	epoch := e.epochTools()
	e.recallMCPDown(ctx)
	e.mcpDown.began()
	e.mcpMu.Lock()
	all := make([]filedOutcome, 0, len(e.mcpShared))
	for _, o := range e.mcpShared {
		all = append(all, filedOutcome{mcpOutcome: o, surface: epoch})
	}
	for handle, outcomes := range e.mcpSeats {
		for _, o := range outcomes {
			all = append(all, filedOutcome{mcpOutcome: o, surface: e.seatTools[handle]})
		}
	}
	e.mcpMu.Unlock()
	slices.SortFunc(all, func(a, b filedOutcome) int {
		return cmp.Or(cmp.Compare(a.server, b.server), cmp.Compare(a.seat.String(), b.seat.String()))
	})
	var withheld []*credentialMissing
	for _, o := range all {
		var missing *credentialMissing
		if errors.As(o.err, &missing) {
			withheld = append(withheld, missing)
		}
	}
	states := e.mintingStates(ctx, withheld)
	out := make([]mcpReading, 0, len(all))
	for _, o := range all {
		r := mcpReading{server: o.server, seat: o.seat, state: coord.MCPInstanceRunning,
			since: o.since, tools: o.tools, unlisted: o.unlisted}
		failure := o.err
		if health, ok := mcpHealth(o.mcpOutcome); ok {
			// THE LISTING NOW: a restart can come back listing a different
			// set, so the unlisted keys and the tools lost to their names are
			// read off the same record (a down server keeps its last listing's).
			r.tools, r.unlisted, failure = health.Tools, o.bridge.UnlistedOverrides(o.instance), nil
			r.refused, r.shadowed = unfiled(o.mcpOutcome, o.surface)
			r.restarts, r.since, r.last, r.answered = health.Restarts, health.Since, health.LastFailure, health.LastAnswer
			if !health.Serving {
				failure, r.class = errors.New(health.Down), health.Class
			}
		} else if failure != nil {
			// A START NO BRIDGE KEPT is its outcome's whole record: a
			// seat's child whose first start failed, or a configuration
			// that did not resolve into a spec.
			r.class = mcp.ClassOf(failure)
			r.last = &mcp.Failure{Class: r.class, Said: failure.Error(), At: o.since}
		}
		var missing *credentialMissing
		if errors.As(failure, &missing) {
			missing = missing.judged(states)
			if missing.waiting() {
				r.state, r.wait, r.last = coord.MCPInstanceWaiting, missing, nil
				out = append(out, r.dated(&e.mcpDown))
				continue
			}
			failure = missing
		}
		if failure != nil {
			r.state, r.failure = coord.MCPInstanceFailed, failure
		}
		out = append(out, r.dated(&e.mcpDown))
	}
	return out
}

// dated is r with its outage dated by what this node kept across a restart
// ([mcpDown.date]): a waiting one's wait, a failed one's outage.
func (r mcpReading) dated(d *mcpDown) mcpReading {
	r.since = d.date(mcpInstanceKey{server: r.server, seat: r.seat}, r.state == coord.MCPInstanceRunning,
		r.since, r.answered)
	return r
}

// epochTools is the current epoch's registry, nil before one is published.
func (e *Engine) epochTools() *tools.Registry {
	if c := e.Company(); c != nil {
		return c.Tools
	}
	return nil
}

// instance is the reading as a peer is answered it, its instants as spans
// before built: every sentence bounded to [coord.MaxMCPErrorBytes] and passed
// through the redaction pass first, since a failure carries what a server or
// its process said, which can hold a credential it never meant to print.
func (r mcpReading) instance(node string, built time.Time) mcpInstanceWire {
	out := mcpInstanceWire{
		Server: r.server, Seat: r.seat, Node: node, State: r.state, SinceFor: spanBefore(built, r.since),
		Restarts: r.restarts, Tools: r.tools, LastAnswerAgo: spanBefore(built, r.answered),
	}
	if r.failure != nil {
		out.Failure = &mcpFailureWire{Class: string(r.class), Said: boundedSaid(r.failure.Error()),
			Ago: spanBefore(built, r.since)}
	}
	if r.wait != nil {
		out.Wait = boundedSaid(r.wait.Error())
	}
	if r.last != nil {
		out.LastFailure = &mcpFailureWire{Class: string(r.last.Class),
			Said: boundedSaid(r.last.Said), Ago: spanBefore(built, r.last.At)}
	}
	return out
}

// boundedSaid is a sentence about a server as a reader on another node is
// handed it: redacted, then cut to [coord.MaxMCPErrorBytes].
func boundedSaid(s string) string { return textcut.Within(redact.Secrets(s), coord.MaxMCPErrorBytes) }

// localMCPInstances is this node's instances of server, the first
// [coord.MaxMCPInstances] by seat id, their instants as spans before built,
// and how many it holds.
func (e *Engine) localMCPInstances(ctx context.Context, server string, built time.Time) ([]mcpInstanceWire, int) {
	node := e.selfNode()
	out := []mcpInstanceWire{}
	count := 0
	for _, r := range e.mcpReadings(ctx) {
		if r.server != server {
			continue
		}
		count++
		if len(out) < coord.MaxMCPInstances {
			out = append(out, r.instance(node, built))
		}
	}
	return out, count
}

// mcpPeerAnswer is what one peer answered: its instances, dated on this
// node's clock, and how many it holds; or why its reply was not read.
type mcpPeerAnswer struct {
	instances []coord.MCPInstance
	count     int
	refused   string
}

// MCPInstances reads every instance of server the nodes named hold: this
// node's own directly, every other node's over the broker within
// [mcpInstanceReadBudget]. Each node asked is named in the answer, with
// whether it answered; a node that did not is never read as one holding
// nothing. An error is a request this node could not make at all.
func (e *Engine) MCPInstances(ctx context.Context, server string, nodes []string) (coord.MCPInstanceRead, error) {
	self := e.selfNode()
	nodes = slices.Compact(slices.Sorted(slices.Values(nodes)))
	out := coord.MCPInstanceRead{Instances: []coord.MCPInstance{}, Nodes: make([]coord.MCPInstanceNode, 0, len(nodes))}
	var peers []string
	for _, node := range nodes {
		if node != self {
			peers = append(peers, node)
		}
	}
	replies := map[string]mcpPeerAnswer{}
	reason := ""
	if len(peers) > 0 {
		var err error
		replies, reason, err = e.askMCPInstances(ctx, server, peers)
		if err != nil {
			return coord.MCPInstanceRead{}, err
		}
	}
	for _, node := range nodes {
		if node == self {
			// This node's own instances, dated by its own clock and never
			// stored or judged elsewhere (fleettime's package doc):
			//fleettime:local
			built := e.now()
			instances, count := e.localMCPInstances(ctx, server, built)
			for _, in := range instances {
				out.Instances = append(out.Instances, in.dated(built))
			}
			out.Nodes = append(out.Nodes, coord.MCPInstanceNode{Node: node, Answered: true, Count: count})
			continue
		}
		reply, answered := replies[node]
		switch {
		case !answered:
			out.Nodes = append(out.Nodes, coord.MCPInstanceNode{Node: node, Reason: reason})
			continue
		case reply.refused != "":
			out.Nodes = append(out.Nodes, coord.MCPInstanceNode{Node: node, Reason: reply.refused})
			continue
		}
		out.Instances = append(out.Instances, reply.instances...)
		out.Nodes = append(out.Nodes, coord.MCPInstanceNode{Node: node, Answered: true,
			Count: max(reply.count, len(reply.instances))})
	}
	return out, nil
}

// askMCPInstances asks peers for their instances of server, and answers each
// one that replied in time, by node, with the reason the rest are named for.
func (e *Engine) askMCPInstances(ctx context.Context, server string, peers []string,
) (map[string]mcpPeerAnswer, string, error) {
	if e.backends == nil || e.backends.Queue == nil {
		return nil, "this node has no broker to ask its peers over", nil
	}
	id := signedask.NewID()
	raw, err := json.Marshal(mcpInstancesRequest{Version: mcpInstancesAsk, ID: id, Server: server, Nodes: peers})
	if err != nil {
		return nil, "", fmt.Errorf("engine: encode an MCP instance read: %w", err)
	}
	askCtx, cancel := context.WithTimeout(ctx, mcpInstanceReadBudget)
	defer cancel()
	asked := make(map[string]bool, len(peers))
	for _, p := range peers {
		asked[p] = true
	}
	out := make(map[string]mcpPeerAnswer, len(peers))
	err = e.backends.Queue.AskEach(askCtx, topics.ObserveMCPInstances, raw, func(body []byte) bool {
		// The asking node's receipt, which dates every peer's spans on this
		// node's clock and is never stored (fleettime's package doc):
		//fleettime:local
		heard := e.now()
		var head struct {
			Version int    `json:"v"`
			ID      string `json:"id"`
			Node    string `json:"node"`
			Refused string `json:"refused"`
		}
		if json.Unmarshal(body, &head) != nil || head.ID != id || !asked[head.Node] {
			return true
		}
		if _, dup := out[head.Node]; dup {
			return len(out) < len(peers)
		}
		switch {
		case head.Refused != "":
			out[head.Node] = mcpPeerAnswer{refused: head.Refused}
		case head.Version < mcpInstancesWire:
			out[head.Node] = mcpPeerAnswer{refused: "runs an older build, whose answer this one cannot read"}
		case head.Version > mcpInstancesWire:
			out[head.Node] = mcpPeerAnswer{refused: "runs a newer build, whose answer this one cannot read"}
		default:
			var reply mcpInstancesReply
			if decodeErr := json.Unmarshal(body, &reply); decodeErr != nil {
				out[head.Node] = mcpPeerAnswer{refused: "its answer could not be read: " + decodeErr.Error()}
				break
			}
			// ITS OWN INSTANCES ONLY: a reply naming instances of another
			// server, or another node's, is not this read's answer.
			answer := mcpPeerAnswer{instances: []coord.MCPInstance{}, count: reply.Count}
			for _, in := range reply.Instances {
				if in.Server == server && in.Node == head.Node && in.State.Valid() {
					answer.instances = append(answer.instances, in.dated(heard))
				}
			}
			out[head.Node] = answer
		}
		return len(out) < len(peers)
	})
	if err != nil && !errors.Is(err, queue.ErrNobodyServes) {
		if errors.Is(err, queue.ErrUnavailable) {
			return map[string]mcpPeerAnswer{}, "this node could not reach the broker to ask", nil
		}
		return nil, "", fmt.Errorf("engine: ask the nodes for their MCP instances: %w", err)
	}
	return out, "did not answer within " + mcpInstanceReadBudget.String(), nil
}

// startMCPInstances makes this node an answerer for reads of its MCP
// instances, until stopMCPInstances.
//
// EVERY NODE WITH AN ENGINE SERVES, data or not: a node holding seats runs
// their children wherever it is, and only it can say how they are.
func (e *Engine) startMCPInstances(ctx context.Context) {
	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	stop, err := e.backends.Queue.Serve(ctx, topics.ObserveMCPInstances, queue.ConcurrentAnswers, e.answerMCPInstances)
	if err != nil {
		log.WarnContext(ctx, "mcp_instance_answerer_not_registered", "error", err,
			"detail", "a server's page reads this node's instances as not answering until "+
				"the node restarts; everything else works")
		return
	}
	e.stopMCPInstanceServe = stop
}

// stopMCPInstances withdraws this node as an answerer, before its servers
// stop, so a read arriving during the teardown is declined rather than
// answered from bridges being stopped.
func (e *Engine) stopMCPInstances(ctx context.Context) {
	if e.stopMCPInstanceServe == nil {
		return
	}
	if err := e.stopMCPInstanceServe(context.WithoutCancel(ctx)); err != nil {
		log.WarnContext(ctx, "mcp_instance_answerer_not_withdrawn", "error", err)
	}
	e.stopMCPInstanceServe = nil
}

// errMCPInstancesNotAsked is a read addressed to other nodes: this one answers
// nothing for it.
var errMCPInstancesNotAsked = errors.New("engine: the MCP instance read names other nodes")

// answerMCPInstances answers one read of this node's instances, refuses one
// that names this node in a version it cannot read, and answers nothing for
// one that does not name it.
func (e *Engine) answerMCPInstances(ctx context.Context, raw []byte) ([]byte, error) {
	var head struct {
		Version int      `json:"v"`
		ID      string   `json:"id"`
		Nodes   []string `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("engine: an MCP instance read this build cannot read: %w", err)
	}
	self := e.selfNode()
	if !slices.Contains(head.Nodes, self) {
		return nil, errMCPInstancesNotAsked
	}
	if head.Version != mcpInstancesAsk {
		// A REPLY, NOT AN ERROR: an error sends nothing, and the asker
		// would wait out its budget for a node that will never answer.
		return json.Marshal(mcpInstancesReply{Version: mcpInstancesWire, ID: head.ID, Node: self,
			Refused: fmt.Sprintf("this node reads MCP instance requests in v%d and was asked in v%d; "+
				"it is running a different build", mcpInstancesAsk, head.Version)})
	}
	var req mcpInstancesRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Server == "" {
		return nil, errMCPInstancesNotAsked
	}
	// e.now() is the instant the answered spans are measured from, on this
	// answering node; the asker dates them on its own receipt (fleettime's
	// package doc):
	//fleettime:local
	instances, count := e.localMCPInstances(ctx, req.Server, e.now())
	return json.Marshal(mcpInstancesReply{Version: mcpInstancesWire, ID: req.ID, Node: self,
		Instances: instances, Count: count})
}
