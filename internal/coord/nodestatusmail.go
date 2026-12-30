package coord

import (
	"slices"
	"time"
)

// MailStatus is what a node says of its part in the company's email ([NodeStatusMail]):
// what it can do with the work an email starts, and, where it is a mail server, how its
// tests stand and whether it takes email.
//
// EVERY NODE WRITES ONE, also in a company without email, so that a node whose record has
// none is known for a build that knows nothing of email.
type MailStatus struct {
	// Carries is what this node's build can do with the work an email starts, which may
	// reach any node of the fleet: 0 is nothing. A mail server opens only while every live
	// node carries at least 1, since one that carries nothing would let a stranger's work
	// join somebody else's.
	Carries int `json:"carries"`

	// State is how its door stands, and Since since when, zero for one that was never
	// anything else since the node's start.
	State MailState `json:"state"`
	//fleettime:local it says when to a person, and nobody judges by it
	Since time.Time `json:"since,omitzero"`

	// Works is whether it works on the emails that were taken, behind a shut door too: it hands them to
	// their agents, and has what those write checked and sent. Sends is whether what they write leaves from
	// here now. ONLY THE NODE ITSELF CAN SAY EITHER: a test that can't tell holds everything back until each
	// has once said yes, and nothing after that, but where no DNS server answers.
	Works bool `json:"works,omitempty"`
	Sends bool `json:"sends,omitempty"`

	// Address is its public IPv4 address, from which it sends where the company has no relay.
	// Empty where that isn't known.
	Address string `json:"address,omitempty"`

	// Tests is what each of its tests found, in the order they are run, none while email is
	// off. A node that is no mail server has only those that every node is asked.
	Tests []MailTest `json:"tests,omitempty"`
}

// MailState is how a mail server's door stands.
type MailState string

// The states of a door.
const (
	// MailOff: email isn't on, or the node is no mail server, or it drains.
	MailOff MailState = "off"
	// MailShut: its tests haven't all said yes, or one that must hold said no since.
	MailShut MailState = "shut"
	// MailOpen: its port is open. It takes email while the mail server's name leads to it, it can tell who
	// wrote it, can check it and has room, as its tests say.
	MailOpen MailState = "open"
)

// MailStates is every [MailState].
var MailStates = []MailState{MailOff, MailShut, MailOpen}

// Valid reports one of [MailStates].
func (s MailState) Valid() bool { return slices.Contains(MailStates, s) }

// MailTest is what one test of a mail server found.
type MailTest struct {
	Name   string     `json:"name"`
	Answer MailAnswer `json:"answer"`
	// Said is what was found, and for a no what to do about it, in sentences for a
	// person. The engine's own words: nothing a stranger wrote stands in it.
	Said string `json:"said,omitempty"`
	// Asked is when it was last asked, to the second. A test asked again that found the same is no
	// reason to write the row, which is written again within [ReconcileInterval] anyway: so this
	// is at most that much behind.
	//fleettime:local it says when to a person, and nobody judges by it
	Asked time.Time `json:"asked,omitzero"`
}

// MailAnswer is a test's answer.
type MailAnswer string

// The three answers. The third neither opens a door nor shuts one.
const (
	MailYes      MailAnswer = "yes"
	MailNo       MailAnswer = "no"
	MailCantTell MailAnswer = "cant_tell"
)

// MailAnswers is every [MailAnswer].
var MailAnswers = []MailAnswer{MailYes, MailNo, MailCantTell}

// Valid reports one of [MailAnswers].
func (a MailAnswer) Valid() bool { return slices.Contains(MailAnswers, a) }

// Bounds on a node's mail row. MaxMailTests of them, each with MaxMailSaidBytes, a few
// sentences as [MaxMCPErrorBytes] gives a server's failure, are 12,090 bytes at their widest,
// within [MaxNodeStatusRowBytes]. MaxMailWordBytes holds every state and answer with room for
// a test's name, and MaxMailAddressBytes an address of either kind.
const (
	MaxMailTests        = 16
	MaxMailWordBytes    = 32
	MaxMailAddressBytes = 64
	MaxMailSaidBytes    = 600
)

// fitMail is m within its row's bounds.
func fitMail(m MailStatus) MailStatus {
	m.State = MailState(fitBytes(string(m.State), MaxMailWordBytes))
	m.Address = fitBytes(m.Address, MaxMailAddressBytes)
	m.Tests = slices.Clone(m.Tests[:min(len(m.Tests), MaxMailTests)])
	for i := range m.Tests {
		t := &m.Tests[i]
		t.Name = fitBytes(t.Name, MaxMailWordBytes)
		t.Answer = MailAnswer(fitBytes(string(t.Answer), MaxMailWordBytes))
		t.Said = fitWithin(t.Said, MaxMailSaidBytes)
	}
	return m
}
