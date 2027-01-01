package queries

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// EmailAnsweredWithin is how long a node looks for the answer to a question about the company's email: how it
// stands, which emails there are, or one of them. EIGHT SECONDS, since the command line, the dashboard and, for how
// it stands, crewlet-operator wait ten for it, and a busy node would otherwise leave them without a word. The other
// two are for the way there and back and for finding out who asks. How email stands takes the longest: the book and
// the DNS, side by side, have five of the eight ([engine.Engine.EmailState]), and the reads of the coordination store
// before them the rest.
const EmailAnsweredWithin = 8 * time.Second

// errEmailTime is why this node ended such a question. IT IS A DEADLINE, since much of what an answer is read from
// reports only why it was ended ([context.Cause]), and a reason that is none is told as a fault of the engine's.
var errEmailTime = fmt.Errorf("queries: the time for an answer about the company's email is over: %w", context.DeadlineExceeded)

// withinEmailTime is answer, ended by this node after [EmailAnsweredWithin]. It then says what it waited for, which
// what names. ONLY WHAT A NEXT TRY MAY ANSWER IS PUT DOWN TO THE TIME: that there is no such email, that it isn't the
// asker's to read, or that this node can't say at all stays so, however late it comes.
func withinEmailTime(what string, answer Answer) Answer {
	return func(ctx context.Context, p Params) (any, error) {
		ctx, end := context.WithTimeoutCause(ctx, EmailAnsweredWithin, errEmailTime)
		defer end()
		data, err := answer(ctx, p)
		if errors.Is(context.Cause(ctx), errEmailTime) && errors.Is(ClassifyFailure(err), ErrUnavailable) &&
			builtin.RetryAfter(err, time.Second) > 0 {
			err = &builtin.GaveUp{For: what, After: EmailAnsweredWithin, Err: err}
		}
		return data, err
	}
}

// EmailReader is how the company's email stands, as the answering node has it
// ([engine.Engine.EmailState]), and what is left of its budgets alone.
type EmailReader interface {
	EmailState(ctx context.Context) (engine.EmailState, error)
	EmailBudgets(ctx context.Context) ([]engine.EmailBudget, error)
}

// EmailStatus is `email_status`: whether the company's agents have email at this moment and
// if not, why and what to do about it, and how each server stands.
type EmailStatus struct {
	// Enabled is the switch in the company's settings, and On whether there is email at this
	// moment, both as the answering node has them. On says nothing of a server: email can
	// be on while none takes any.
	Enabled bool `json:"enabled"`
	On      bool `json:"on"`
	// Leaves is whether what agents write leaves at this moment ([engine.EmailLeaves]).
	Leaves bool `json:"leaves"`
	// Off is every reason why there is none. Always a list.
	Off []engine.EmailOff `json:"off"`
	// Stop is the stop that stands, null for none. OFF THE STORE, where the rest is what the
	// answering node goes by: a node that hasn't heard of a stop yet still answers it.
	Stop *EmailStop `json:"stop"`
	// Domain is the mail domain in the settings, absent while they name none.
	Domain string `json:"domain,omitempty"`
	// Entries is what the company's email needs in the DNS, each ready to paste, and whether it
	// stands, with email off too. Always a list: empty while the settings name no mail domain,
	// or the answering node hasn't read the key.
	Entries []engine.EmailEntry `json:"entries"`
	// Systems are the systems that the settings list, each with the address to enter there.
	// Always a list. THE ADDRESS IS A CREDENTIAL: an administrator reads it in person or with a
	// token, and Crewlet's own AI is answered the rest without it.
	Systems []engine.EmailSystem `json:"systems"`
	// WayIn is whether other mail servers were seen to get in at port 25, null while the settings
	// have email off. Budgets is how much is used up of each budget there is to look at: empty then,
	// and null where the company's emails can't be read at the moment.
	WayIn   *engine.EmailWayIn   `json:"way_in"`
	Budgets []engine.EmailBudget `json:"budgets"`
	// NoServer says what to do where no live node can be a mail server, absent where one can.
	NoServer string `json:"no_server,omitempty"`
	// Nodes is every live node, by its id. Always a list.
	Nodes []EmailNode `json:"nodes"`
}

// EmailStop is the stop of the company's email as an answer carries it: who stopped it, why and
// when, with its version, which whoever lifts it names. What only the engine reads of a
// [coord.EmailStop] has no field here, so that no reader is promised one that never comes.
type EmailStop struct {
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	Reason     string        `json:"reason" untrusted:"fence"`
	At         time.Time     `json:"at"`
	Version    uint64        `json:"version"`
}

// NewEmailStop is s as an answer carries it.
func NewEmailStop(s coord.EmailStop) EmailStop {
	return EmailStop{By: s.By, ByKind: s.ByKind, OperatorID: s.OperatorID, Reason: s.Reason, At: s.At, Version: s.Version}
}

// EmailNode is one node's part in the company's email, as it says it on its status record.
type EmailNode struct {
	Node string `json:"node"`
	// Server is whether it can be a mail server, by the role `mail`. Off its presence, so it is
	// known of a node that has said nothing yet too.
	Server bool `json:"server"`
	// Said is whether the node has said anything: false for one that has just started, and
	// for one whose Crewlet knows nothing of email, which then carries nothing of it.
	Said bool `json:"said"`
	// Carries is what the Crewlet it runs can do with the work an email starts: 0 is
	// nothing, and keeps every server from taking email.
	Carries int `json:"carries"`
	// State is how its door stands: `off`, `shut` or `open`; Since since when, absent for
	// one that has been so since the node's start.
	State   coord.MailState `json:"state"`
	Since   time.Time       `json:"since,omitzero"`
	Address string          `json:"address,omitempty"`
	// Takes is whether it takes email at this moment: its door is open, a DNS server answers it, and neither
	// `address`, the test of a checking model nor `room` says no ([engine.TakesEmail]).
	Takes bool `json:"takes"`
	// Works is whether it works on the emails that were taken, behind a shut door too, and Sends whether
	// what agents write leaves from it at this moment ([coord.MailStatus]).
	Works bool `json:"works"`
	Sends bool `json:"sends"`
	// Tests is what each of its tests found. Always a list.
	Tests []coord.MailTest `json:"tests"`
}

// systemsFor is what p is answered of the listed systems: their addresses only where a person or a
// token asks for itself. What the assistant reads stands in its conversation, and what the Advisor
// reads in its reports, both longer and for more readers than a credential may.
func systemsFor(p iam.Principal, systems []engine.EmailSystem) []engine.EmailSystem {
	out := append([]engine.EmailSystem{}, systems...)
	if _, assisted := p.Assisted(); !assisted && (p.Kind == iam.KindPerson || p.Kind == iam.KindMachine) {
		return out
	}
	for i := range out {
		out[i].Address = ""
	}
	return out
}

// emailStatus answers `email_status`. What can't be read is no answer, never a company
// without a server or a stop.
func (s Sources) emailStatus(ctx context.Context, _ Params) (any, error) {
	principal, err := caller(ctx, "email_status")
	if err != nil {
		return nil, err
	}
	leases, records, err := s.liveStatuses(ctx, coord.NodeStatusRead{Mail: true})
	if err != nil {
		return nil, err
	}
	state, err := s.Email.EmailState(ctx)
	if err != nil {
		return nil, err
	}
	out := EmailStatus{Enabled: state.Enabled, On: len(state.Off) == 0, Off: state.Off, Domain: state.Domain,
		Entries: state.Entries, Systems: systemsFor(principal, state.Systems), WayIn: state.WayIn, Budgets: state.Budgets,
		Nodes: make([]EmailNode, 0, len(leases))}
	if out.Off == nil {
		out.Off = []engine.EmailOff{}
	}
	if out.Entries == nil {
		out.Entries = []engine.EmailEntry{}
	}
	if state.WayIn == nil {
		out.Budgets = []engine.EmailBudget{}
	}
	if state.Stop != nil {
		stop := NewEmailStop(*state.Stop)
		out.Stop = &stop
	}
	var mails []*coord.MailStatus
	for _, lease := range leases {
		id, ok := coord.NodeID(lease.Resource)
		if !ok {
			continue
		}
		node := EmailNode{Node: id, Server: placement.FromMeta(id, lease.Meta).RunsMail(), State: coord.MailOff, Tests: []coord.MailTest{}}
		if m := records[id].Mail; m != nil {
			node.Said, node.Carries, node.State, node.Since, node.Address = true, m.Carries, m.State, m.Since, m.Address
			node.Takes, node.Works, node.Sends = engine.TakesEmail(m), m.Works, m.Sends
			node.Tests = append(node.Tests, m.Tests...)
			mails = append(mails, m)
		}
		out.Nodes = append(out.Nodes, node)
	}
	if !slices.ContainsFunc(out.Nodes, func(n EmailNode) bool { return n.Server }) {
		out.NoServer = engine.EmailNoServer
	}
	out.Leaves = out.On && engine.EmailLeaves(mails)
	return out, nil
}
