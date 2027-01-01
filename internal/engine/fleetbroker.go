package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/words"
)

// THE FLEET'S BROKER MEMBERSHIP, as an operator reads and changes it (package
// doc, "Broker membership"). Two records can disagree: every node advertises
// its broker kind on its presence lease ([placement.BrokerKind]), and the
// metadata group counts its own voters, so a member gone for good goes on
// counting in every election and create until it is removed. A non-member asks
// a live member on `crewlet.fleet.broker.<member>`, which also carries a
// removal, since only a member reaches the system account nats-server answers
// one on. Every request and reply is signed ([fleetBrokerChannel]), and each
// request names its member as it runs now ([brokerRequest.Member]). Voters are
// held against nodes by raft peer id ([raftpeer.IDOf]): a voter's name is
// only what the answering member happened to hear. An EXTERNAL cluster's
// membership is its operator's, and both gestures say so.

// fleetBrokerSubjectPrefix prefixes every member's broker-membership subject.
const fleetBrokerSubjectPrefix = "crewlet.fleet.broker"

// fleetBrokerChannel is the broker-membership channel, and so the stem of the
// two key domains its envelopes are signed under — its own, so no estate
// envelope, steer note or state-log record verifies as one. Signed because the
// broker's admission vouches for a connection, never a message: unsigned,
// anything it admitted could remove a voter past the checks the operator's
// route runs on the asking node (package doc, "Broker membership").
const fleetBrokerChannel = "fleet.broker"

// fleetBrokerClockAllowance is how far the channel lets an asking node's clock
// and a member's stand apart: twice [objstore.AssumedClockSkew], the most two
// machines differ before `clock_skew` is raised. A member admits a request
// until its deadline plus this by its own clock, and only one naming it as it
// runs now ([brokerRequest.Member]). A copy inside the window is refused by
// the guard at the process that took it; after a restart it names the
// member's earlier boot, so it is not addressed.
const fleetBrokerClockAllowance = 2 * objstore.AssumedClockSkew

// brokerWire is the broker-membership channel's envelopes: one per node, both
// halves, since a member both asks and answers.
type brokerWire = signedask.Channel[brokerRequest, brokerReply]

// newBrokerWire builds this node's broker-membership envelopes over the fleet
// keyring every state-log record is signed under. The keyring is required on
// every node, so this fails only on a bootstrap [config.Bootstrap.Validate]
// would already have refused.
func newBrokerWire(ring recordseal.Source) (*brokerWire, error) {
	wire, err := signedask.New[brokerRequest, brokerReply](fleetBrokerChannel, ring, fleetBrokerClockAllowance)
	if err != nil {
		return nil, fmt.Errorf("engine: the fleet broker's envelopes: %w", err)
	}
	return wire, nil
}

// errNoBrokerWire is a broker-membership gesture on a node built without its
// envelopes: it can neither ask a member nor answer one.
var errNoBrokerWire = errors.New("engine: no envelopes for the fleet broker's " +
	"membership — every request and reply on its subjects is signed under the fleet's " +
	"keys")

// fleetBrokerSubject is the one subject a member answers the fleet's broker
// questions on. The node id is escaped as a subject token: an id may carry a
// dot, which would split it in two.
func fleetBrokerSubject(node string) string {
	return fleetBrokerSubjectPrefix + "." + coord.DocumentKey(node)
}

// brokerReadWait bounds a read of the metadata group, every member asked at
// once and the first to report it answering. FIVE SECONDS: the command line's
// call and the dashboard's socket query give a node ten seconds for the whole
// answer ([BrokerReadWait] is held under both), and the other half is the
// presence read's and the answer's way back. A live member answers from its
// own memory in one round trip, a leaf link included, so one silent for five
// seconds is gone rather than slow.
const brokerReadWait = 5 * time.Second

// BrokerReadWait is [brokerReadWait], for the gates that hold the callers'
// waits above it.
func BrokerReadWait() time.Duration { return brokerReadWait }

// BrokerRemoveWait bounds a whole removal: whether the voter's node runs, read
// within [brokerReadWait], or else what the broker's leader knows of that
// ([jetstream.Server.Heard]), one clustered metadata change's commit budget
// ([jsprovision.Budget]) and a fleet round trip back, bounded as a read is. ONE DEADLINE FOR THE GESTURE, never one per
// member asked: one that cannot carry it says so at once and the next is asked
// in what is left, and one that does not answer ends the gesture
// ([ErrRemovalOutcomeUnknown]). The surfaces waiting on it wait longer still.
func BrokerRemoveWait() time.Duration {
	return jsprovision.Budget(true) + 2*brokerReadWait + jsprovision.ReAsk
}

// brokerMembership is what the engine asks of its own embedded broker. A
// leaf's and a solo member's MetaGroup answer [jetstream.ErrNoMetaGroup], and
// they name no client listener.
type brokerMembership interface {
	MetaGroup() (jetstream.MetaGroup, error)
	// Heard is the group as its leader sees it, which alone knows within seconds who runs ([jetstream.Server.Heard]).
	Heard(ctx context.Context) (jetstream.MetaGroup, error)
	// Stores is what each member of the group says of its own store now
	// ([jetstream.Server.Stores]).
	Stores(ctx context.Context) ([]shortcopy.Member, error)
	RemovePeer(ctx context.Context, peer string, again func(context.Context) error) error
	// ClientListener is the member's loopback client listener, where an
	// operator's nats tool reaches its broker with the operator key
	// ([jetstream.Server.ClientListener]), and "" where it opens none.
	ClientListener() string
}

// BrokerFindingKind is one way the two records of the broker's membership
// disagree.
type BrokerFindingKind string

const (
	// BrokerDeadMember is a voter of the metadata group that no live node
	// advertises as a member: its process is gone, or it came back as
	// something else. It is counted in every election until it is removed.
	BrokerDeadMember BrokerFindingKind = "dead_member"

	// BrokerNotInGroup is a live node advertising a member that the
	// metadata group does not list: still joining, which the group lets one
	// that it took out do only five minutes later, or taken out while it ran, in
	// which case it stores and answers nothing until it is restarted.
	BrokerNotInGroup BrokerFindingKind = "not_in_group"

	// BrokerUnknownKind is a live node whose presence advertises no kind
	// this build knows — a kind a newer build added, or a profile nobody
	// derived a kind for. It is counted as a member wherever that is the
	// safe reading.
	BrokerUnknownKind BrokerFindingKind = "unknown_kind"
)

// brokerFindingKinds is every kind, in the order a surface lists them.
var brokerFindingKinds = []BrokerFindingKind{BrokerDeadMember, BrokerNotInGroup, BrokerUnknownKind}

// BrokerFindingKinds is every kind — a fresh slice per call, so the
// dashboard's copy can be held against it.
func BrokerFindingKinds() []BrokerFindingKind { return slices.Clone(brokerFindingKinds) }

// Valid reports whether a kind off the wire is one this build knows.
func (k BrokerFindingKind) Valid() bool { return slices.Contains(brokerFindingKinds, k) }

// BrokerFinding is one disagreement, about one node.
type BrokerFinding struct {
	Kind BrokerFindingKind `json:"kind"`
	// Node is the node id, and empty for a voter no live node is and whose
	// name the member that answered has never heard.
	Node string `json:"node"`
	// Peer is the voter's raft peer id, on a finding about a voter: the
	// name a removal of one nobody can name goes by.
	Peer   string `json:"peer,omitempty"`
	Detail string `json:"detail"`
}

// BrokerNode is one live node's broker, as its presence advertises it.
type BrokerNode struct {
	Node string `json:"node"`
	// Peer is the raft peer id the metadata group counts this node by when
	// it is a voter ([raftpeer.IDOf] of its node id), which a client
	// matches voters to nodes by. Carried rather than derived by each
	// client: the derivation is nats-server's, and a browser has no
	// synchronous hash to repeat it with.
	Peer string `json:"peer"`
	// Kind is the advertised kind as an operator reads it — "unknown" for
	// a presence that does not say.
	Kind  string   `json:"kind"`
	Roles []string `json:"roles"`
}

// BrokerView is the fleet's broker membership as one node answers it.
type BrokerView struct {
	// Node is the node that answered, and Kind its own broker's kind.
	Node string `json:"node"`
	Kind string `json:"kind"`

	// Client is the ANSWERING node's own loopback client listener,
	// host:port, where an operator on its host reaches its broker with the
	// nats tool and the key `crewlet fleet broker credential` writes
	// (ADR-0094); absent where it opens none (a solo member, a leaf-only
	// member, a leaf, an external cluster's client). Never the fleet's: a
	// client listener is reachable from its own host alone.
	Client string `json:"client,omitempty"`

	// External is a fleet whose broker is an external cluster: its
	// membership is that cluster's operator's, and nothing below lists it.
	External bool `json:"external"`

	// Nodes is every live node and the kind it advertises, by id.
	Nodes []BrokerNode `json:"nodes"`

	// Away is every node that takes no work now ([FleetNodes.Away]): it advertises
	// nothing, and as a voter it is one that still runs or comes back, unless it was
	// stopped.
	Away []AwayNode `json:"away"`

	// Group is the metadata group as the member GroupFrom reports it, and
	// absent when no member could be asked or none answered — GroupError
	// then says why. An unread group is never an empty one.
	Group      *jetstream.MetaGroup `json:"group,omitempty"`
	GroupFrom  string               `json:"group_from,omitempty"`
	GroupError string               `json:"group_error,omitempty"`

	// Solo is a fleet whose one broker member is this node, running
	// unclustered: it has no metadata group by design, so there is none to
	// read and nothing has failed. Group and GroupError are then absent.
	Solo bool `json:"solo,omitempty"`

	// Findings are the disagreements between the two records, and between
	// the presence rows and this build. Empty when there are none.
	Findings []BrokerFinding `json:"findings"`
}

// BrokerRemoval is an operator's removal of a voter from the metadata group,
// named by EXACTLY ONE of Node and Peer.
type BrokerRemoval struct {
	// Node is the member to remove, by node id — the server name, whose
	// peer id the group counts it by ([raftpeer.IDOf]).
	Node string
	// Peer is the voter to remove, by the raft peer id the listing shows —
	// for a voter whose name no member has heard, which has no node id to
	// give.
	Peer string
	// Force removes it although its node holds a live presence lease as a
	// member.
	Force bool
	// By is who asked, as [iam.ActorFor] writes the operator's principal —
	// the author, the kind and the credential — for the carrying member's
	// log. It travels inside the signed request, so the member names the
	// credential the asking node resolved and nothing a sender chose.
	By iam.Actor
}

// target is the voter a removal names, by peer id, and its node id where the
// removal gave one.
func (r BrokerRemoval) target() (peer, node string, err error) {
	switch {
	case r.Node != "" && r.Peer != "":
		return "", "", errors.New("engine: name the voter to remove by its node id " +
			"or by its peer id, not both")
	case r.Node != "":
		if !config.ValidNodeID(r.Node) {
			return "", "", fmt.Errorf("engine: %q is not a node id", r.Node)
		}
		return raftpeer.IDOf(r.Node), r.Node, nil
	case r.Peer != "":
		if !raftpeer.Valid(r.Peer) {
			return "", "", fmt.Errorf("engine: %q is not a raft peer id", r.Peer)
		}
		return r.Peer, "", nil
	}
	return "", "", errors.New("engine: name the voter to remove, by its node id or " +
		"by the peer id the listing shows")
}

// BrokerRemoved is a removal the metadata group committed.
type BrokerRemoved struct {
	// Node is the removed voter's node id, empty where the removal named
	// only its peer id and no live node is it.
	Node string `json:"node"`
	// Peer is the removed voter's raft peer id.
	Peer string `json:"peer"`
	// By is the member whose system account carried it.
	By string `json:"by"`
	// Group is the metadata group as that member reads it after the
	// commit, absent if it could not be read.
	Group *jetstream.MetaGroup `json:"group,omitempty"`
	// Unread is that whether the voter's node runs couldn't be read, in a sentence or two, "" where it was: forced, the removal went on.
	Unread string `json:"unread,omitempty"`
}

// ErrExternalBroker is a gesture on a fleet whose broker is an external
// cluster, whose membership this fleet does not run.
var ErrExternalBroker = errors.New("engine: this fleet's broker is an external " +
	"NATS cluster (stream.type: nats), whose membership belongs to whoever runs " +
	"it — change it with that cluster's own tools")

// ErrNoBrokerMember is a gesture with no live member to carry it: every member
// is gone, every one that answered could not carry it, or the one named is the
// only one.
var ErrNoBrokerMember = errors.New("engine: no live member of the fleet's broker " +
	"could carry it")

// ErrRemovalOutcomeUnknown is a removal whose carrying member may have proposed
// it and gave no answer that settles it: it did not answer within the
// gesture's wait, it answered with nothing this node can believe, or it
// proposed and then lost its own view of the group ([jetstream.
// ErrRemovalUnconfirmed]). The group commits a proposal whoever is listening,
// so whether the voter is gone is unknown, and the metadata group is what says.
var ErrRemovalOutcomeUnknown = errors.New("engine: the member carrying the " +
	"removal may have proposed it and gave no answer that settles it, so whether " +
	"the metadata group committed it is unknown")

// BrokerMemberLive is a removal refused because the named voter's node holds a
// live presence lease AS A MEMBER (or does not say what its broker is): it is
// running, and a running member taken out of the group stores and answers nothing
// until its next start. A node that is alive as a leaf or a client under the
// voter's name is not refused — its broker runs no JetStream and never rejoins.
type BrokerMemberLive struct {
	Node string
	Kind placement.BrokerKind

	// Away is what the node is doing where it holds no presence for being away
	// ([coord.NodesAway]): its broker still runs, or comes back.
	Away *coord.NodeAway
}

func (e *BrokerMemberLive) Error() string {
	is := fmt.Sprintf("holds a live presence lease and its broker is %s, so it is still a running member", e.Kind)
	if e.Away != nil {
		is = awayAs(*e.Away) + ", so its broker still runs or comes back"
	}
	return "engine: " + e.Node + " " + is + ": stop it first, or remove it with force: a running " +
		"member taken out of the metadata group stores and answers nothing until its next start"
}

// PresenceUnread is a removal refused because whether the voter's node runs couldn't be read: Err is why, and Hears is what the broker's own
// servers know of it, in a sentence. Force goes past it, as the word of somebody who knows better.
type PresenceUnread struct {
	Voter, Hears string
	Err          error
}

func (e *PresenceUnread) Error() string {
	return "engine: whether " + e.Voter + " still runs couldn't be read: " + e.Err.Error()
}

func (e *PresenceUnread) Unwrap() error { return e.Err }

// Says is it for a person, without the store's own words.
func (e *PresenceUnread) Says() string {
	return "Whether " + e.Voter + " still runs couldn't be read from the fleet's store. " + e.Hears
}

// VoterNeeded is a removal refused because those that would be left could decide nothing: Why, in a clause. NO FORCE GOES PAST IT, which is
// a word about the voter's own node, and this is about the others: nothing of ours could take the next one out after that.
type VoterNeeded struct{ Why string }

func (e *VoterNeeded) Error() string { return "engine: " + e.Why }

// FleetBroker is the fleet's broker membership, for the operator surfaces.
type FleetBroker struct{ e *Engine }

// FleetBroker is this engine's broker-membership surface. Every node has one:
// any node answers the read, asking a member where it is not one.
func (e *Engine) FleetBroker() *FleetBroker { return &FleetBroker{e: e} }

// brokerRequest is one question to a member, as it crosses the wire — signed
// whole, so every field is one the fleet wrote. A removal names the voter by
// Peer; Node is the operator's name for it, for the log, and empty where the
// removal gave none.
type brokerRequest struct {
	// ID and Deadline bind the request ([signedask.Request]): minted per
	// ask, so one gesture asked of two members is two requests.
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`

	// Member is the member asked, as it runs now: its incarnation, as its
	// presence lease names it (incarnation.New). A member admits only a
	// request naming itself as it runs now ([Engine.answerBroker]). REQUIRED:
	// one naming no member runs nowhere, as an older unreleased build gets no
	// compatibility.
	Member string `json:"member"`

	Op   string `json:"op"`
	Peer string `json:"peer,omitempty"`
	Node string `json:"node,omitempty"`

	// By, ByKind and OperatorID are who asked, as [BrokerRemoval.By] — the
	// author, the kind and the credential — and empty on a read.
	By         string        `json:"by,omitempty"`
	ByKind     iam.ActorKind `json:"by_kind,omitempty"`
	OperatorID string        `json:"operator_id,omitempty"`

	// From is the asking node, for the member's log.
	From string `json:"from,omitempty"`
}

// Binding is the request's id and deadline ([signedask.Request]).
func (r brokerRequest) Binding() (string, time.Time) { return r.ID, r.Deadline }

const (
	brokerOpGroup  = "group"
	brokerOpHeard  = "heard" // the group as its leader sees it
	brokerOpStores = "stores"
	brokerOpRemove = "remove"
)

// brokerReply is a member's answer — signed whole, like the request. Code
// names a refusal a caller branches on.
type brokerReply struct {
	Node string `json:"node"`
	// Request is the id of the request this answers ([signedask.Reply]),
	// empty only where the request could not be read at all.
	Request string               `json:"request,omitempty"`
	Group   *jetstream.MetaGroup `json:"group,omitempty"`
	// Stores is what each member that the answering one could ask says of its
	// own store, beside the group they are counted in.
	Stores []shortcopy.Member `json:"stores,omitempty"`
	Code   string             `json:"code,omitempty"`
	Detail string             `json:"detail,omitempty"`
	// Boot is, on a [brokerCodeRestarted] reply and only there, the boot that
	// answered (incarnation.New): the one its asker asks again
	// ([FleetBroker.ask]).
	Boot string `json:"boot,omitempty"`
}

// Answers is the id of the request this reply answers ([signedask.Reply]).
func (r brokerReply) Answers() string { return r.Request }

const (
	brokerCodeNoGroup   = "no_meta_group"
	brokerCodeGroupDown = "meta_group_down"
	brokerCodeNotPeer   = "not_a_peer"
	brokerCodeChanging  = "membership_changing"
	brokerCodeNoLeader  = "no_leader"
	brokerCodeSelf      = "removing_self"
	brokerCodeFailed    = "failed"
	brokerCodeUnknownOp = "unknown_op"

	// brokerCodeUnauthenticated is a request the member did not run because
	// it could not verify it — signed under a key it does not hold, or not
	// by the fleet at all. Nothing ran, so the asker asks the next member.
	brokerCodeUnauthenticated = "unauthenticated"
	// brokerCodeStale is a request the member did not run because it was
	// not one to take now: past its deadline, unbound, or already taken.
	brokerCodeStale = "stale"
	// brokerCodeNotAddressed is a request naming another member
	// ([brokerRequest.Member]): nothing taken and nothing ran, so the asker
	// asks the next member.
	brokerCodeNotAddressed = "not_addressed"
	// brokerCodeRestarted is a request naming this member under another boot:
	// it restarted since the asker read its presence. Nothing taken and nothing
	// ran, and NO FAULT: the reply names the boot that answered
	// ([brokerReply.Boot]), which the asker asks once more. It never reaches a
	// gesture: one answering that follow is not believed ([FleetBroker.ask]).
	brokerCodeRestarted = "restarted"
	// brokerCodeNeeded is a [VoterNeeded], its Why in the detail.
	brokerCodeNeeded = "voter_needed"
	// brokerCodeUnconfirmed is a removal the member proposed and couldn't
	// then confirm ([jetstream.ErrRemovalUnconfirmed]): it may have landed,
	// so the gesture ends rather than another member proposing it again.
	brokerCodeUnconfirmed = "removal_unconfirmed"
)

// A CODE AN ASKER DOES NOT KNOW ENDS ITS GESTURE as a refusal naming the
// member's detail ([brokerReply.errorOf]'s default), never "could not carry":
// a newer member's code may follow a proposal, and a second proposal is the
// one unsafe answer. So an older asker meeting meta_group_down or
// removal_unconfirmed stops where it once moved on, which fails safe.

// errUnverifiedRequest is a member's answer that it ran nothing because it
// could not verify what it was sent ([brokerCodeUnauthenticated]), was not to
// take it now ([brokerCodeStale]) or was not its to take
// ([brokerCodeNotAddressed]): nothing ran, so another member may carry it.
var errUnverifiedRequest = errors.New("engine: the member ran nothing it was sent")

// errorOf turns a member's refusal back into the sentinel it answered from,
// so a caller's errors.Is holds across the wire.
func (r brokerReply) errorOf() error {
	switch r.Code {
	case "":
		return nil
	case brokerCodeUnauthenticated, brokerCodeStale, brokerCodeNotAddressed:
		return fmt.Errorf("%w (%s)", errUnverifiedRequest, r.Detail)
	case brokerCodeNoGroup:
		return fmt.Errorf("%w (%s)", jetstream.ErrNoMetaGroup, r.Detail)
	case brokerCodeGroupDown:
		return fmt.Errorf("%w (%s)", jetstream.ErrMetaGroupDown, r.Detail)
	case brokerCodeUnconfirmed:
		return fmt.Errorf("%w: %w (%s)", ErrRemovalOutcomeUnknown, jetstream.ErrRemovalUnconfirmed, r.Detail)
	case brokerCodeNotPeer:
		return fmt.Errorf("%w (%s)", jetstream.ErrNotAMetaPeer, r.Detail)
	case brokerCodeChanging:
		return fmt.Errorf("%w (%s)", jetstream.ErrMembershipChanging, r.Detail)
	case brokerCodeNoLeader:
		return fmt.Errorf("%w (%s)", jetstream.ErrNoMetaLeader, r.Detail)
	case brokerCodeNeeded:
		return &VoterNeeded{Why: r.Detail}
	case brokerCodeSelf:
		return fmt.Errorf("%w (%s)", jetstream.ErrRemovingSelf, r.Detail)
	}
	return fmt.Errorf("engine: %s refused: %s", r.Node, r.Detail)
}

// replyFor answers one member-side error with the code the asker branches on.
func replyFor(node string, err error) brokerReply {
	if needed, is := errors.AsType[*VoterNeeded](err); is && !errors.Is(err, jetstream.ErrRemovalUnconfirmed) {
		return brokerReply{Node: node, Code: brokerCodeNeeded, Detail: needed.Why}
	}
	out := brokerReply{Node: node, Detail: err.Error()}
	switch {
	case errors.Is(err, jetstream.ErrRemovalUnconfirmed):
		// FIRST: it wraps the view's own error, which alone would read as
		// nothing proposed, and the removal would be proposed again.
		out.Code = brokerCodeUnconfirmed
	case errors.Is(err, jetstream.ErrNoMetaGroup):
		out.Code = brokerCodeNoGroup
	case errors.Is(err, jetstream.ErrMetaGroupDown):
		out.Code = brokerCodeGroupDown
	case errors.Is(err, jetstream.ErrNotAMetaPeer):
		out.Code = brokerCodeNotPeer
	case errors.Is(err, jetstream.ErrMembershipChanging):
		out.Code = brokerCodeChanging
	case errors.Is(err, jetstream.ErrNoMetaLeader):
		out.Code = brokerCodeNoLeader
	case errors.Is(err, jetstream.ErrRemovingSelf):
		out.Code = brokerCodeSelf
	default:
		out.Code = brokerCodeFailed
	}
	return out
}

// serveFleetBroker makes this member answer the fleet's broker questions on its
// own subject. Only a MEMBER serves (a leaf and a client hold no metadata
// group), and every member does, so a non-member always has somebody to ask.
// A member without its envelopes is refused rather than serving unsigned: the
// subject carries an instruction.
func (e *Engine) serveFleetBroker(ctx context.Context) error {
	if e.profile.Broker != placement.BrokerMember || e.backends == nil ||
		e.backends.Queue == nil || e.backends.broker == nil {
		return nil
	}
	if e.brokerWire == nil {
		return errNoBrokerWire
	}
	// THE IDS THIS MEMBER HAS TAKEN, in memory: a removal replayed after a
	// restart names this member's earlier boot ([brokerRequest.Member]), so
	// it is not addressed and removes nothing.
	taken := e.brokerWire.Guard(idsHeld(e.metrics))
	stop, err := e.backends.Queue.Serve(ctx, fleetBrokerSubject(e.id), queue.ConcurrentAnswers,
		func(ctx context.Context, raw []byte) ([]byte, error) {
			return e.brokerWire.SealReply(e.answerBroker(ctx, raw, taken, time.Now()))
		})
	if err != nil {
		return fmt.Errorf("engine: serve the fleet's broker membership: %w", err)
	}
	e.stopFleetBroker = stop
	return nil
}

// stopServingFleetBroker withdraws this member's subject. Nil-safe.
func (e *Engine) stopServingFleetBroker(ctx context.Context) {
	if e.stopFleetBroker == nil {
		return
	}
	if err := e.stopFleetBroker(context.WithoutCancel(ctx)); err != nil {
		log.WarnContext(ctx, "fleet_broker_not_withdrawn", "error", err.Error())
	}
	e.stopFleetBroker = nil
}

// answerBroker runs one request and ALWAYS answers: a silent member is
// indistinguishable from one that is down, and the asker would wait out its
// budget before asking the next. It runs only what it admits
// ([signedask.Channel.AdmitTo]) against now, the ids taken and this member as
// it runs now ([brokerRequest.Member]); every other request is answered with
// what it is and runs nothing.
func (e *Engine) answerBroker(ctx context.Context, raw []byte, taken *signedask.Guard,
	now time.Time) brokerReply {

	admitted := e.brokerWire.AdmitTo(raw, taken, now, func(req brokerRequest) bool {
		return req.Member == e.incarnation
	})
	switch admitted.Disposition {
	case signedask.NotAddressed:
		return e.brokerNotAddressed(ctx, admitted)
	case signedask.Tampered:
		// NOT THE FLEET'S: nothing in it is believed, not even its id. At
		// ERROR: whoever sent it reached the broker and is not the fleet.
		log.ErrorContext(ctx, "fleet_broker_request_refused", "node", e.id,
			"disposition", string(admitted.Disposition), "detail", admitted.Why+"; nothing in it ran")
		return brokerReply{Node: e.id, Code: brokerCodeUnauthenticated,
			Detail: fmt.Sprintf("%s refused a request that is not signed by this fleet", e.id)}
	case signedask.KeyUnknown:
		// A FACT ABOUT THIS MEMBER, cured by adding the key: "did not run",
		// bound to the asker's id, so it asks the next member.
		log.WarnContext(ctx, "fleet_broker_request_refused", "node", e.id,
			"disposition", string(admitted.Disposition), "claimed_from", admitted.Request.From,
			"detail", admitted.Why+"; nothing in it ran")
		return brokerReply{Node: e.id, Request: admitted.ID, Code: brokerCodeUnauthenticated,
			Detail: fmt.Sprintf("%s does not hold the key the request is signed under "+
				"(it holds %s)", e.id, words.And(e.brokerWire.HeldKeys()))}
	case signedask.Undecodable:
		return brokerReply{Node: e.id, Code: brokerCodeFailed,
			Detail: fmt.Sprintf("%s could not decode a request the fleet signed: %s", e.id, admitted.Why)}
	case signedask.Stale:
		log.WarnContext(ctx, "fleet_broker_request_refused", "node", e.id,
			"disposition", string(admitted.Disposition), "op", admitted.Request.Op,
			"from", admitted.Request.From, "detail", admitted.Why)
		return brokerReply{Node: e.id, Request: admitted.ID, Code: brokerCodeStale,
			Detail: fmt.Sprintf("%s: %s", e.id, admitted.Why)}
	}
	req := admitted.Request
	out := e.runBroker(ctx, req)
	out.Request = req.ID
	return out
}

// brokerNotAddressed answers a request the fleet signed for some member other
// than this one as it runs now, which took no id and ran nothing: one naming no
// member, or no member's boot ([incarnation.Split]), is refused as
// stale; one naming this member under another boot says it restarted, which
// its asker tells apart from a fault; one naming another member says so.
func (e *Engine) brokerNotAddressed(ctx context.Context, admitted signedask.Admission[brokerRequest]) brokerReply {
	req := admitted.Request
	out := brokerReply{Node: e.id, Request: admitted.ID}
	to, _, ok := incarnation.Split(req.Member)
	switch {
	case req.Member == "":
		out.Code, out.Detail = brokerCodeStale, fmt.Sprintf("%s: the request names no member "+
			"to carry it (an older build's asker: finish the upgrade)", e.id)
	case !ok:
		out.Code, out.Detail = brokerCodeStale, fmt.Sprintf("%s: the request names %q, which "+
			"is no member's boot", e.id, req.Member)
	case to == e.id:
		out.Code, out.Boot = brokerCodeRestarted, e.incarnation
		out.Detail = fmt.Sprintf("%s restarted since the asker read its presence: the request "+
			"names a boot it no longer runs", e.id)
		log.InfoContext(ctx, "fleet_broker_request_refused", "node", e.id, "op", req.Op,
			"from", req.From, "detail", out.Detail)
		return out
	default:
		out.Code, out.Detail = brokerCodeNotAddressed, fmt.Sprintf("%s is not %s, the member "+
			"the request names", e.id, to)
	}
	log.WarnContext(ctx, "fleet_broker_request_refused", "node", e.id, "op", req.Op,
		"from", req.From, "detail", out.Detail)
	return out
}

// runBroker runs one admitted request.
func (e *Engine) runBroker(ctx context.Context, req brokerRequest) brokerReply {
	switch req.Op {
	case brokerOpGroup:
		group, err := e.backends.broker.MetaGroup()
		if err != nil {
			return replyFor(e.id, err)
		}
		return brokerReply{Node: e.id, Group: &group}
	case brokerOpHeard:
		group, err := e.backends.broker.Heard(ctx)
		if err != nil {
			return replyFor(e.id, err)
		}
		return brokerReply{Node: e.id, Group: &group}
	case brokerOpStores:
		return e.storesHere(ctx)
	case brokerOpRemove:
		return e.removeHere(ctx, req.Peer, req.Node,
			iam.Actor{Name: req.By, Kind: req.ByKind, OperatorID: req.OperatorID}, req.From)
	}
	// A NEWER PEER'S QUESTION, which this build cannot answer: said so,
	// so the asker moves on rather than waiting.
	return brokerReply{Node: e.id, Code: brokerCodeUnknownOp,
		Detail: fmt.Sprintf("%s does not know the operation %q", e.id, req.Op)}
}

// removeHere removes a voter through THIS member's system account; node and
// by (who asked) are for the log alone. ON ITS OWN BUDGET, detached from the
// request: once proposed, the group commits the change whoever is listening,
// so an asker that gave up changes nothing but who hears the answer.
func (e *Engine) removeHere(ctx context.Context, peer, node string, by iam.Actor, from string) brokerReply {
	removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), jsprovision.Budget(true))
	defer cancel()
	err := e.spares(removeCtx, peer)
	if err == nil {
		err = e.backends.broker.RemovePeer(removeCtx, peer, func(ctx context.Context) error { return e.spares(ctx, peer) })
	}
	if err != nil {
		log.WarnContext(ctx, "fleet_broker_remove_refused", "peer", peer, "node", node,
			"by", by.Name, "by_kind", string(by.Kind), "operator_id", by.OperatorID,
			"asked_by", from, "error", err.Error())
		return replyFor(e.id, err)
	}
	log.WarnContext(ctx, "fleet_broker_member_removed", "peer", peer, "node", node,
		"by", by.Name, "by_kind", string(by.Kind), "operator_id", by.OperatorID,
		"asked_by", from, "detail", "the metadata group no longer counts "+
			"this voter in its elections or its creates; a member that restarts "+
			"under its name joins it again as a new voter")
	out := brokerReply{Node: e.id}
	if group, err := e.backends.broker.MetaGroup(); err == nil {
		out.Group = &group
	}
	return out
}

// hears is what the broker knows of whether the voter of this peer id runs, in a sentence, for whoever can't read its presence.
func (e *Engine) hears(ctx context.Context, peer string) string {
	const out = "taken out, it stores and answers nothing until its next start."
	var group jetstream.MetaGroup
	if broker := e.backends.broker; broker != nil {
		group, _ = broker.Heard(ctx) // Unread, it counts nobody.
	}
	i := slices.IndexFunc(group.Peers, func(p jetstream.MetaPeer) bool { return p.Peer == peer })
	if i < 0 {
		return "If it does and is " + out
	}
	p := group.Peers[i]
	switch {
	case p.Self:
		return "It leads the broker's servers now: " + out
	case p.Active == nil:
		return "The broker's server that leads the others hasn't heard it since it took the lead."
	case p.Runs():
		return "The broker last heard it " + statelog.SpokenSpan(*p.Active) + " ago: " + out
	}
	return "The broker last heard it " + statelog.SpokenSpan(*p.Active) + " ago."
}

// heardUntil is the broker's group as its leader sees it, which ask asks for, once it is enough to go by. ASKED AGAIN WHERE IT ISN'T, for as
// long as a voter that runs could go unheard ([jetstream.HeardWithin]): a leader that has just taken the lead has heard nobody yet, and
// one that is still being elected answers nobody. After that it is what the last ask had for an answer: whoever led before may be gone.
func heardUntil(ctx context.Context, ask func(context.Context) (jetstream.MetaGroup, error), enough func(jetstream.MetaGroup) bool) (
	group jetstream.MetaGroup, err error) {

	ctx, cancel := context.WithTimeout(ctx, jetstream.HeardWithin)
	defer cancel()
	said := false
	for {
		now, unread := ask(ctx)
		switch {
		case errors.Is(unread, jetstream.ErrNoMetaGroup):
			return jetstream.MetaGroup{}, unread
		case unread == nil:
			if group, err, said = now, nil, true; enough(group) || group.Settled() {
				return group, nil
			}
		case !said || ctx.Err() == nil: // One that the end of the wait cut short says nothing.
			group, err, said = jetstream.MetaGroup{}, unread, true
		}
		select {
		case <-ctx.Done():
			return group, err
		case <-time.After(jsprovision.ReAsk):
		}
	}
}

// heard is that from whichever member gets the leader's word first, this one before the others. Where the broker is one node's alone, or
// somebody else's, there is nobody in it.
func (f *FleetBroker) heard(ctx context.Context, enough func(jetstream.MetaGroup) bool) (jetstream.MetaGroup, error) {
	if f.e.profile.Broker == placement.BrokerClient {
		return jetstream.MetaGroup{}, nil
	}
	live, _, _, err := f.presentAndAway(ctx)
	if err != nil {
		return jetstream.MetaGroup{}, err
	}
	group, err := heardUntil(ctx, func(ctx context.Context) (out jetstream.MetaGroup, err error) {
		why, solo := f.reports(ctx, live, brokerOpHeard, func(reply brokerReply) bool {
			out = *reply.Group
			return true
		})
		switch {
		case solo:
			return out, jetstream.ErrNoMetaGroup
		case len(out.Peers) > 0: // Whatever the others couldn't say.
			return out, nil
		case slices.ContainsFunc(why, func(err error) bool { return errors.Is(err, jetstream.ErrNoMetaLeader) }):
			return out, fmt.Errorf("%w: %s", jetstream.ErrNoMetaLeader, joinReasons(why))
		}
		return out, fmt.Errorf("none of the broker's servers said which of them run: %s", // That nobody leads is for one of them to say.
			cmp.Or(joinReasons(why), "none of them runs that could be asked"))
	}, enough)
	if errors.Is(err, jetstream.ErrNoMetaGroup) {
		return jetstream.MetaGroup{}, nil
	}
	return group, err
}

// spares is nil where the broker's servers can do without the voter of this peer id, and a [*VoterNeeded] where they can't. ONLY ONE THAT RUNS
// IS NEEDED: without one that is gone as many run as before, and no more are needed. What this member can't tell of itself, or of one that isn't
// counted, [jetstream.Server.RemovePeer] says.
func (e *Engine) spares(ctx context.Context, peer string) error {
	here, err := e.backends.broker.MetaGroup()
	if err != nil {
		return err
	}
	if !here.Counts(peer) || peer == raftpeer.IDOf(e.id) {
		return nil
	}
	which := func(group jetstream.MetaGroup) int {
		return slices.IndexFunc(group.Peers, func(p jetstream.MetaPeer) bool { return p.Peer == peer })
	}
	group, err := heardUntil(ctx, e.backends.broker.Heard, func(group jetstream.MetaGroup) bool {
		i := which(group)
		return i < 0 || group.Peers[i].Offline || group.Peers[i].Runs() && group.LeftBy(peer).Decides()
	})
	if err != nil {
		return err
	}
	i := which(group)
	if i < 0 || !group.Peers[i].Runs() {
		return nil
	}
	name := (&brokerMembers{}).name
	if why := cantDecide(name(group.Peers[i]), group.LeftBy(peer), name); why != "" {
		return &VoterNeeded{Why: why}
	}
	return nil
}

// presentNode is one live node as its presence lease names it: what it is, and
// the owner it runs as (incarnation.New), which a request to it names.
type presentNode struct {
	profile placement.NodeProfile
	owner   string
}

// askedMember is a member a gesture asks, as its presence names it running.
type askedMember struct{ node, owner string }

// askOrder is who a gesture asks, in order: this node first when it is a
// member it can reach in process, then every other node advertising a member,
// by id, each as its presence names it running, leaving out the node whose
// peer id is skip, which is never asked to carry its own removal
// ([jetstream.ErrRemovingSelf]).
func (f *FleetBroker) askOrder(live map[string]presentNode, skip string) (local bool, remote []askedMember) {
	local = f.e.profile.Broker == placement.BrokerMember && f.e.backends != nil &&
		f.e.backends.broker != nil && raftpeer.IDOf(f.e.id) != skip
	for id, n := range live {
		if id == f.e.id || raftpeer.IDOf(id) == skip || n.profile.Broker != placement.BrokerMember {
			continue
		}
		remote = append(remote, askedMember{node: id, owner: n.owner})
	}
	slices.SortFunc(remote, func(a, b askedMember) int { return strings.Compare(a.node, b.node) })
	return local, remote
}

// asked is how one member's ask ended.
type asked int

const (
	// askNotSent is a request that never left this node, or that its broker
	// had nobody to hand to: nobody can have acted on it.
	askNotSent asked = iota
	// askSilent is a request sent that nobody answered before the wait ran
	// out: the member may have acted on it.
	askSilent
	// askAnswered is a member's answer, readable or not.
	askAnswered
)

// ask puts one request to one member, addressed to it as its presence named it
// running ([brokerRequest.Member]), and reads its answer, within ctx: signed,
// bound to an id of its own and to ctx's deadline, and believed only where the
// reply is the fleet's answer to it.
//
// A REPLY THAT IS NOT BELIEVED is reported as answered with an error: the
// member heard the request and may have acted on it, so a removal reports its
// outcome unknown. A MEMBER THAT RESTARTED since its presence was read ran
// nothing and is no fault: it is asked ONCE more, at once, under the boot its
// signed reply names ([followMember]), since after a crash its presence names
// the old boot until that lease lapses. A `restarted` answering that follow
// ([FleetBroker.twinBoots]) or a follow not sent ([unsentAsk]) is not believed.
func (f *FleetBroker) ask(ctx context.Context, member askedMember, req brokerRequest) (brokerReply, asked, error) {
	wire := f.e.brokerWire
	if wire == nil {
		return brokerReply{}, askNotSent, errNoBrokerWire
	}
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return brokerReply{}, askNotSent, errors.New("engine: a question to a member is " +
			"asked within a deadline, which is how long the member remembers it")
	}
	for followed := false; ; followed = true {
		if followed && !time.Now().Before(deadline) {
			// NO TIME LEFT TO FOLLOW: said so, rather than read off whatever the
			// queue makes of a dead context.
			return unsentAsk(member, followed, fmt.Errorf("engine: no time left to ask %s: %w",
				member.node, cmp.Or(context.Cause(ctx), context.DeadlineExceeded)))
		}
		req.Member, req.ID, req.Deadline = member.owner, signedask.NewID(), deadline
		body, err := wire.SealRequest(req)
		if err != nil {
			return unsentAsk(member, followed, err)
		}
		replies, err := f.e.backends.Queue.Ask(ctx, fleetBrokerSubject(member.node), body, 1)
		if errors.Is(err, queue.ErrNobodyServes) {
			err = errors.New("nobody there takes requests now") // A person reads it.
		}
		if err != nil {
			return unsentAsk(member, followed, fmt.Errorf("engine: ask %s: %w", member.node, err))
		}
		if len(replies) == 0 {
			return brokerReply{}, askSilent, nil
		}
		reply, why, err := wire.OpenReply(replies[0], req.ID)
		switch {
		case err != nil:
			return brokerReply{}, askAnswered, fmt.Errorf("engine: %s answered with "+
				"something unreadable: %w", member.node, err)
		case why != "":
			return brokerReply{}, askAnswered, fmt.Errorf("engine: %s answered, and %s", member.node, why)
		case reply.Code != brokerCodeRestarted:
			return reply, askAnswered, nil
		case reply.Node != member.node:
			return brokerReply{}, askAnswered, fmt.Errorf("engine: %s said it restarted, for a "+
				"request asked of %s", reply.Node, member.node)
		case followed:
			return brokerReply{}, askAnswered, fmt.Errorf("engine: %s",
				f.twinBoots(ctx, member.node, reply.Boot, member.owner))
		}
		if member.owner, why = followMember(member, reply); why != "" {
			return brokerReply{}, askAnswered, fmt.Errorf("engine: %s answered, and %s", member.node, why)
		}
	}
}

// unsentAsk is how an ask ends whose request could not be sent: not sent,
// unless it is the follow of a `restarted` reply. The boot first asked may
// still be alive and have acted ([FleetBroker.twinBoots]), so that reply is an
// answer not believed.
func unsentAsk(member askedMember, followed bool, err error) (brokerReply, asked, error) {
	if !followed {
		return brokerReply{}, askNotSent, err
	}
	return brokerReply{}, askAnswered, fmt.Errorf("engine: %s said it restarted as %s, which "+
		"could not then be asked, so whether the request ran is unknown: %w",
		member.node, member.owner, err)
}

// twinBoots is why a reply is not believed when an ask's follow, asked of the
// member's boot followed, is answered `restarted` naming named: only a process
// other than followed answers so, while followed, or the boot first asked, may
// have acted. It warns once per pair of boots and counts every time
// ([twinsLog]); a named boot not of member's shape is logged as malformed.
func (f *FleetBroker) twinBoots(ctx context.Context, member, named, followed string) string {
	f.e.metrics.Add(metrics.BrokerDuplicateBoots, 1, metrics.Attrs{"member": member})
	if of, _, ok := incarnation.Split(named); !ok || of != member {
		named = malformedBoot
	}
	pair := strings.Join(slices.Sorted(slices.Values([]string{named, followed})), " ")
	if f.e.brokerTwins.fresh(member, pair) {
		log.WarnContext(ctx, "fleet_broker_duplicate_boots", "member", member, "boots", pair,
			"hint", "two live processes answer as this node id; stop one of them")
	}
	return fmt.Sprintf("two processes answer as %s (%s and %s), so whether the "+
		"request ran is unknown", member, named, followed)
}

// malformedBoot stands in a log line and a pair for a named boot that is no
// boot of the member, as the estate's does.
const malformedBoot = "(malformed boot)"

// twinsLog is, per member, the last pair of boots logged answering as it at
// once. One entry per member asked, so the fleet's own size; the last pair is
// enough, since two processes answer as the same pair until one of them stops,
// and a later pair is a new fact to log.
type twinsLog struct {
	mu   sync.Mutex
	last map[string]string
}

// fresh records pair as member's last and reports whether it differs from the
// one before.
func (t *twinsLog) fresh(member, pair string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]string{}
	}
	before := t.last[member]
	t.last[member] = pair
	return before != pair
}

// followMember is the boot a [brokerCodeRestarted] reply from member names,
// asked once more, or why it is not believed: another boot of member's node
// ([incarnation.Split]) than the one asked. One naming none, a malformed
// boot, another node's or the same boot is malformed, as an unbelieved reply is.
func followMember(member askedMember, reply brokerReply) (string, string) {
	if of, _, ok := incarnation.Split(reply.Boot); !ok || of != member.node || reply.Boot == member.owner {
		return "", fmt.Sprintf("it said it restarted, naming the boot %q, which is not "+
			"another boot of %s", reply.Boot, member.node)
	}
	return reply.Boot, ""
}

// List is the fleet's broker membership: what every live node advertises, the
// metadata group as a member reports it, and where the two disagree.
func (f *FleetBroker) List(ctx context.Context) (BrokerView, error) {
	view := BrokerView{Node: f.e.id, Kind: f.e.profile.Broker.String(), Findings: []BrokerFinding{}}
	if broker := f.e.backends.broker; broker != nil {
		view.Client = broker.ClientListener()
	}
	live, away, awayPeers, err := f.presentAndAway(ctx)
	if err != nil {
		return BrokerView{}, err
	}
	view.Away = awayNodes(away, f.e.FleetTime())
	for _, id := range sortedLiveIDs(live) {
		profile := live[id].profile
		view.Nodes = append(view.Nodes, BrokerNode{
			Node: id, Peer: raftpeer.IDOf(id), Kind: profile.Broker.String(),
			Roles: profile.Roles.Names(),
		})
	}
	if f.e.profile.Broker == placement.BrokerClient {
		view.External = true
		return view, nil
	}
	view.Group, view.GroupFrom, view.GroupError, view.Solo = f.readGroup(ctx, live)
	view.Findings = brokerFindings(live, awayPeers, view.Group)
	return view, nil
}

// presentAndAway is every live node by id, the nodes away as last read, and each that
// stands among them, or is stopped, by its peer id. A voter in neither the first nor the
// last is a member that is gone.
func (f *FleetBroker) presentAndAway(ctx context.Context) (map[string]presentNode, coord.NodesAway,
	map[string]coord.NodeAway, error) {

	all, err := f.e.whereAll(ctx)
	if err != nil {
		return nil, coord.NodesAway{}, nil, err
	}
	peers := map[string]coord.NodeAway{}
	for node, at := range all.nodes {
		if at.away != nil {
			peers[raftpeer.IDOf(node)] = *at.away
		}
	}
	for node, n := range all.stopped {
		peers[raftpeer.IDOf(node)] = n
	}
	return f.e.presentNodes(all), all.away, peers, nil
}

// presentNodes is every live node by id, and THIS ONE AS IT IS, whether or not its
// presence has landed and whatever an earlier incarnation's row says, as
// [placement.Compute].
func (e *Engine) presentNodes(all fleetWhere) map[string]presentNode {
	live := map[string]presentNode{}
	for node, at := range all.nodes {
		if at.held == nil {
			continue
		}
		if profile, ok := placement.FromLease(*at.held); ok {
			live[node] = presentNode{profile: profile, owner: at.held.Owner}
		}
	}
	live[e.id] = presentNode{profile: e.profile, owner: e.incarnation}
	return live
}

// readGroup reads the metadata group from the first member to report it. When
// none does, the others' reasons or silence are what the listing says. The last
// value is Solo.
func (f *FleetBroker) readGroup(ctx context.Context, live map[string]presentNode) (
	*jetstream.MetaGroup, string, string, bool) {

	var first *brokerReply
	why, solo := f.reports(ctx, live, brokerOpGroup, func(reply brokerReply) bool {
		first = &reply
		return true
	})
	switch {
	case solo:
		return nil, "", "", true
	case first != nil:
		return first.Group, first.Node, "", false
	case len(why) == 0:
		return nil, "", "no live node advertises a member of the fleet's broker, so " +
			"there is nobody to read the metadata group from", false
	default:
		return nil, "", "no member reported the metadata group: " + joinReasons(why), false
	}
}

// reports hands told the answers to op, a read, until it reports that it has
// enough: this member's in process, and else that of each other member of live
// as it comes. EVERY OTHER MEMBER AT ONCE, within one [brokerReadWait]: asked in
// turn, a member that died with its presence lease still live would spend the
// whole wait. why is the reason or the silence of each that gave none, empty
// where there was nobody to ask. solo is a lone member configured unclustered
// ([jetstream.ErrNoMetaGroup]), which is a state; a clustered member whose group
// is down never is.
func (f *FleetBroker) reports(ctx context.Context, live map[string]presentNode, op string,
	told func(brokerReply) (enough bool)) (why []error, solo bool) {

	local, remote := f.askOrder(live, "")
	if local {
		here := f.e.runBroker(ctx, brokerRequest{Op: op})
		switch {
		case here.Group == nil && len(remote) == 0 && here.Code == brokerCodeNoGroup:
			return nil, true
		case here.Group == nil:
			why = append(why, &noAnswerOf{why: f.e.id + ": " + here.Detail, err: here.errorOf()})
		case told(here):
			return why, false
		}
	}
	if len(remote) == 0 {
		return why, false
	}
	readCtx, cancel := context.WithTimeout(ctx, brokerReadWait)
	defer cancel()
	type answer struct {
		member askedMember
		reply  brokerReply
		how    asked
		err    error
	}
	answers := make(chan answer, len(remote))
	for _, member := range remote {
		go func() {
			reply, how, err := f.ask(readCtx, member, brokerRequest{Op: op, From: f.e.id})
			answers <- answer{member: member, reply: reply, how: how, err: err}
		}()
	}
	for range remote {
		a := <-answers
		switch {
		case a.err != nil:
			why = append(why, a.err)
		case a.how == askSilent:
			why = append(why, errors.New(a.member.node+" did not answer"))
		case a.reply.Group == nil:
			why = append(why, fmt.Errorf("%s: %w", a.member.node, a.reply.errorOf()))
		case told(a.reply):
			// THE REST ARE ABANDONED: the deferred cancel ends their asks,
			// and the buffered channel keeps any from blocking.
			return why, false
		}
	}
	slices.SortFunc(why, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return why, false
}

// noAnswerOf is err, which kept this member from an answer, in its own words alone.
type noAnswerOf struct {
	why string
	err error
}

func (u *noAnswerOf) Error() string { return u.why }
func (u *noAnswerOf) Unwrap() error { return u.err }

// brokerFindings holds what the nodes advertise against what the metadata
// group counts; an unread group yields only the presence rows' own findings.
// BY PEER ID, both ways: a voter is the node whose id hashes to it, whatever
// name (or none) the answering member has for it, so a voter nobody can name
// is still recognised as the live node it is, and a live member counted under
// an unknown name is not reported uncounted.
func brokerFindings(live map[string]presentNode, away map[string]coord.NodeAway,
	group *jetstream.MetaGroup) []BrokerFinding {

	out := []BrokerFinding{}
	nodeOf := map[string]string{}
	for id := range live {
		nodeOf[raftpeer.IDOf(id)] = id
	}
	if group != nil {
		for _, peer := range group.Peers {
			id, running := nodeOf[peer.Peer]
			at, isAway := away[peer.Peer]
			profile := live[id].profile
			switch {
			case !running && isAway && at.State == coord.AwayStopped:
				out = append(out, BrokerFinding{Kind: BrokerDeadMember, Node: at.Node,
					Peer: peer.Peer,
					Detail: "the metadata group counts it as a voter and its node is stopped: " +
						"every election and create goes on counting it until the node is " +
						"started again or the member is removed"})
			case !running && isAway:
			case !running && peer.Name == "":
				out = append(out, BrokerFinding{Kind: BrokerDeadMember, Peer: peer.Peer,
					Detail: "the metadata group counts it as a voter, no live node is " +
						"it, and the member that answered has not heard its name since " +
						"it started: its process is gone, and every election and create " +
						"goes on counting it until it comes back or is removed by its " +
						"peer id"})
			case !running:
				out = append(out, BrokerFinding{Kind: BrokerDeadMember, Node: peer.Name,
					Peer: peer.Peer,
					Detail: "the metadata group counts it as a voter and no live node " +
						"is it: its process is gone, and every election and create " +
						"goes on counting it until it comes back or is removed"})
			case profile.Broker == placement.BrokerLeaf || profile.Broker == placement.BrokerClient:
				out = append(out, BrokerFinding{Kind: BrokerDeadMember, Node: id,
					Peer: peer.Peer,
					Detail: fmt.Sprintf("the metadata group counts it as a voter, and "+
						"its node now runs as a %s: the member it was is gone and is "+
						"counted in every election until it is removed", profile.Broker)})
			}
		}
	}
	for _, id := range sortedLiveIDs(live) {
		profile := live[id].profile
		switch {
		case profile.Broker == placement.BrokerUnknown:
			out = append(out, BrokerFinding{Kind: BrokerUnknownKind, Node: id,
				Detail: "its presence advertises no broker kind this build knows — " +
					"a kind a newer build added — so it is counted as a member wherever " +
					"that is the safe reading"})
		case group != nil && profile.Broker == placement.BrokerMember &&
			!group.Counts(raftpeer.IDOf(id)):
			out = append(out, BrokerFinding{Kind: BrokerNotInGroup, Node: id,
				Detail: "it advertises a member and the metadata group does not " +
					"count it: it is still joining, which takes a node that was removed " +
					"five minutes at least, or it was taken out while it ran and joins " +
					"again once it is restarted"})
		}
	}
	return out
}

// Remove removes a voter from the metadata group through a live member's
// system account. Unless forced, it is REFUSED while the voter's node is away and
// comes back ([Engine.staysAway]) or holds a live presence lease as a member or an unknown
// kind: a running member taken out stores and answers nothing until its next start; one
// alive as a LEAF or a CLIENT never rejoins. Forced or not, it is refused where the others can't do without it ([VoterNeeded]). The voter never carries its own
// removal ([jetstream.ErrRemovingSelf]): with no other member, it is refused.
//
// ONE DEADLINE, [BrokerRemoveWait], for the whole gesture, members asked in
// [FleetBroker.askOrder]: one that cannot carry it answers at once and the
// next is asked; one that may have proposed and settles nothing ENDS it
// ([ErrRemovalOutcomeUnknown] says how), since a second proposal would at best
// meet a membership change in flight.
func (f *FleetBroker) Remove(ctx context.Context, req BrokerRemoval) (BrokerRemoved, error) {
	peer, node, err := req.target()
	if err != nil {
		return BrokerRemoved{}, err
	}
	if f.e.profile.Broker == placement.BrokerClient {
		return BrokerRemoved{}, ErrExternalBroker
	}
	ctx, cancel := context.WithTimeout(ctx, BrokerRemoveWait())
	defer cancel()
	// IN A WAIT OF ITS OWN: the store that it is read from may be what has no leader for want of this very removal, and would use up all of
	// the group's time.
	reads, done := context.WithTimeout(ctx, brokerReadWait)
	live, _, awayPeers, err := f.presentAndAway(reads)
	done()
	unread := ""
	if err != nil {
		said := &PresenceUnread{Voter: voterName(peer, node), Hears: f.e.hears(ctx, peer), Err: err}
		if !req.Force {
			return BrokerRemoved{}, said
		}
		log.WarnContext(ctx, "fleet_broker_presence_unread", "peer", peer, "node", node, "error", err.Error(),
			"detail", "the removal goes on without knowing whether the voter's node runs, since it was forced")
		// NOBODY ELSE CAN BE ASKED, since a member is asked as its presence names it.
		live, unread = f.e.presentNodes(fleetWhere{}), said.Says()
	}
	for id, n := range live {
		if raftpeer.IDOf(id) != peer {
			continue
		}
		node = id
		switch n.profile.Broker {
		case placement.BrokerMember, placement.BrokerUnknown:
			if !req.Force {
				return BrokerRemoved{}, &BrokerMemberLive{Node: id, Kind: n.profile.Broker}
			}
		}
	}
	if n, is := awayPeers[peer]; is {
		node = n.Node
		if _, running := live[node]; !running && !req.Force {
			if stays, err := f.e.staysAway(ctx, n); err != nil {
				return BrokerRemoved{}, err
			} else if !stays {
				return BrokerRemoved{}, &BrokerMemberLive{Node: node, Away: &n}
			}
		}
	}
	removed := func(reply brokerReply) BrokerRemoved {
		return BrokerRemoved{Node: node, Peer: peer, By: reply.Node, Group: reply.Group, Unread: unread}
	}
	// cannotCarry is an answer that says nothing about the group: no metadata
	// group, an unknown operation, or a request it could not verify or was not
	// addressed and so ran nothing of. The next member is asked.
	cannotCarry := func(reply brokerReply, err error) bool {
		return errors.Is(err, jetstream.ErrNoMetaGroup) || errors.Is(err, jetstream.ErrMetaGroupDown) ||
			errors.Is(err, errUnverifiedRequest) ||
			reply.Code == brokerCodeUnknownOp
	}

	local, remote := f.askOrder(live, peer)
	var why []error
	if local {
		reply := f.e.removeHere(ctx, peer, node, req.By, f.e.id)
		err := reply.errorOf()
		switch {
		case err == nil:
			return removed(reply), nil
		case !cannotCarry(reply, err):
			return BrokerRemoved{}, err
		}
		why = append(why, fmt.Errorf("%s: %w", f.e.id, err))
	}
	for _, member := range remote {
		reply, how, err := f.ask(ctx, member, brokerRequest{
			Op: brokerOpRemove, Peer: peer, Node: node, From: f.e.id,
			By: req.By.Name, ByKind: req.By.Kind, OperatorID: req.By.OperatorID,
		})
		switch {
		case how == askNotSent:
			why = append(why, err)
			continue
		case how == askSilent:
			return BrokerRemoved{}, fmt.Errorf("%w: %s was asked to carry the removal "+
				"of %s and did not answer within %s — read the group "+
				"(`crewlet fleet broker list`) before asking again",
				ErrRemovalOutcomeUnknown, member.node, voterName(peer, node), BrokerRemoveWait())
		case err != nil:
			// AN ANSWER NOTHING HERE CAN READ OR BELIEVE: what the member
			// did is not known either.
			return BrokerRemoved{}, fmt.Errorf("%w: %w", ErrRemovalOutcomeUnknown, err)
		}
		if err := reply.errorOf(); err != nil {
			if cannotCarry(reply, err) {
				why = append(why, err)
				continue
			}
			return BrokerRemoved{}, err
		}
		return removed(reply), nil
	}
	if unread != "" && !local {
		return BrokerRemoved{}, fmt.Errorf("%w: %s can't, and which other nodes are members couldn't be read from the fleet's store: ask one "+
			"of them itself", ErrNoBrokerMember, f.e.id)
	}
	if len(why) > 0 {
		return BrokerRemoved{}, fmt.Errorf("%w: %s", ErrNoBrokerMember, joinReasons(why))
	}
	if n, running := live[node]; running && n.profile.Broker == placement.BrokerMember {
		return BrokerRemoved{}, fmt.Errorf("%w: the only live member is %s, the one "+
			"to be removed, and a member cannot carry its own removal — it could not "+
			"see the group drop it, and loses JetStream the moment the change "+
			"commits. Start another member to carry it, or stop %s and remove it "+
			"once another is running", ErrNoBrokerMember, node, node)
	}
	return BrokerRemoved{}, fmt.Errorf("%w: no live node advertises a member, so "+
		"there is nobody whose system account can carry the removal of %s",
		ErrNoBrokerMember, voterName(peer, node))
}

// voterName is how a removal's voter reads in a sentence: its node id and peer
// id where it has both, its peer id alone where it has only that.
func voterName(peer, node string) string {
	if node == "" {
		return "the voter " + peer
	}
	return fmt.Sprintf("%s (peer %s)", node, peer)
}

// sortedLiveIDs is the live nodes' ids, sorted.
func sortedLiveIDs(live map[string]presentNode) []string {
	return slices.Sorted(maps.Keys(live))
}

// joinReasons is several members' reasons as one clause.
func joinReasons(why []error) string {
	said := make([]string, len(why))
	for i, err := range why {
		said[i] = err.Error()
	}
	return strings.Join(said, "; ")
}
