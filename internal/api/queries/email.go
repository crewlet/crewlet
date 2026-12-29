package queries

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
)

// EmailReader is how the company's email stands, as the answering node has it
// ([engine.Engine.EmailState]).
type EmailReader interface {
	EmailState(ctx context.Context) (engine.EmailState, error)
}

// EmailStatus is `email_status`: whether the company's agents have email at this moment and
// if not, why and what to do about it, and how each server stands.
type EmailStatus struct {
	// Enabled is the switch in the company's settings, and On whether there is email at this
	// moment, both as the answering node has them. On says nothing of a server: email can
	// be on while none takes any yet.
	Enabled bool `json:"enabled"`
	On      bool `json:"on"`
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
	// Nodes is every live node, by its id. Always a list.
	Nodes []EmailNode `json:"nodes"`
}

// EmailStop is the stop of the company's email as an answer carries it: with its version,
// which whoever lifts it names.
type EmailStop struct {
	coord.EmailStop
	Version uint64 `json:"version"`
}

// NewEmailStop is s as an answer carries it, without what only the engine reads of it.
func NewEmailStop(s coord.EmailStop) EmailStop {
	s.Lost = coord.EmailLoss{}
	return EmailStop{EmailStop: s, Version: s.Version}
}

// EmailNode is one node's part in the company's email, as it says it on its status record.
type EmailNode struct {
	Node string `json:"node"`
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
		Entries: state.Entries, Systems: systemsFor(principal, state.Systems), Nodes: make([]EmailNode, 0, len(leases))}
	if out.Off == nil {
		out.Off = []engine.EmailOff{}
	}
	if out.Entries == nil {
		out.Entries = []engine.EmailEntry{}
	}
	if state.Stop != nil {
		stop := NewEmailStop(*state.Stop)
		out.Stop = &stop
	}
	for _, lease := range leases {
		id, ok := coord.NodeID(lease.Resource)
		if !ok {
			continue
		}
		node := EmailNode{Node: id, State: coord.MailOff, Tests: []coord.MailTest{}}
		if m := records[id].Mail; m != nil {
			node.Said, node.Carries, node.State, node.Since, node.Address = true, m.Carries, m.State, m.Since, m.Address
			node.Tests = append(node.Tests, m.Tests...)
		}
		out.Nodes = append(out.Nodes, node)
	}
	return out, nil
}
