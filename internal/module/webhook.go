package module

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/vendortext"
	"github.com/crewlet/crewlet/internal/words"
)

// Webhook is what the vendor sends the engine: how a delivery is proven, told
// from a repeat, and read. No module's code sees one before it is proven.
type Webhook struct {
	// Addresses are whose addresses it has: the company's, each agent's, or both.
	Addresses []Address

	// Steps are what a person does with each of them at the vendor. An agent's needs none
	// where the program makes the account, and gives the vendor the address with it
	// ([Definition.Pasted]).
	Steps map[Address][]vendortext.Text

	// Register is [ByProgram] where the program gives the vendor every address that has no
	// Steps ([Webhook.Registers]).
	Register By

	Proof      Proof
	Handshakes []Handshake

	// Missed is how a delivery that was not taken comes again, nil for a vendor that sends
	// it again by itself, or never.
	Missed *Missed

	// GivesUp is how long the vendor bears deliveries that fail before it stops sending any,
	// nil for one that never stops or whose program sees it and switches the webhook on again.
	GivesUp *GivesUp

	// ID is what makes two deliveries the same one: the vendor's id of the event, the same
	// in every try of it and at every address it is sent to. One that differs by address
	// would wake an agent of both twice.
	ID Value

	// At is when it happened by the vendor's clock, read by [Moment]. Zero,
	// and a delivery that does not say, take the arrival.
	At Value

	Events []Event

	// Headers are those that the file reads, the one that proves a delivery aside.
	Headers []string
}

// Has reports whether w has such an address. A module without a webhook has none.
func (w *Webhook) Has(a Address) bool { return w != nil && slices.Contains(w.Addresses, a) }

// WakesFollowers reports whether any of the events wakes those who are in a conversation
// already ([Audience.Followers]), without which nobody has to be remembered.
func (w *Webhook) WakesFollowers() bool {
	return slices.ContainsFunc(w.Events, func(e Event) bool {
		return slices.ContainsFunc(e.For, func(a Audience) bool { return a.Followers })
	})
}

// Fetches reports whether the program looks up more about any of w's events.
func (w *Webhook) Fetches() bool {
	return w != nil && slices.ContainsFunc(w.Events, func(e Event) bool { return e.Fetch != "" })
}

// Registers reports whether the program is asked at every pass to see to it that the vendor
// has that address of w's. One with steps is a person's to give.
func (w *Webhook) Registers(a Address) bool {
	return w.Has(a) && w.Register == ByProgram && len(w.Steps[a]) == 0
}

// Address is whose the address is that a vendor sends its events to.
//
// A VENDOR SENDS ONE EVENT TO EACH ADDRESS THAT LISTENS FOR IT. Where each agent is an app
// of its own there, every one of them is sent a copy, and with a webhook of the company's
// beside theirs there is one more. A copy at an agent's address wakes that agent, the
// company's everybody the event names, and nobody is woken twice (internal/module/deliver).
type Address string

const (
	// AddressCompany is one for the company, proven with its secret.
	AddressCompany Address = "company"
	// AddressAgent is one per agent, each proven with that agent's own.
	AddressAgent Address = "agent"
)

// Addresses is every one.
var Addresses = []Address{AddressCompany, AddressAgent}

// Valid reports whether a is one this build knows.
func (a Address) Valid() bool { return slices.Contains(Addresses, a) }

// AddressOf is the kind of address that agent has, and the company's where none is named.
func AddressOf(agent string) Address {
	if agent == "" {
		return AddressCompany
	}
	return AddressAgent
}

// half is whose form the address is announced on, and whose secret proves what
// comes to it.
func (a Address) half() half {
	if a == AddressAgent {
		return agentHalf
	}
	return companyHalf
}

// Pasted reports whether a person gives the vendor that address of d's webhook, and the
// secret with it where the engine makes one. Nobody has to where the program registers it,
// or makes the agent's account and the file has no steps for its address.
func (d *Definition) Pasted(a Address) bool {
	switch {
	case !d.Webhook.Has(a), d.Webhook.Registers(a):
		return false
	case a == AddressCompany:
		return true
	}
	return !d.Makes() || len(d.Webhook.Steps[a]) > 0
}

// Proof is how the engine knows a delivery came from the vendor. The engine
// computes and compares; a definition only says what is signed and where the
// signature stands.
type Proof struct {
	Kind ProofKind

	// Header holds the signature or the token, and Part names one entry of a
	// header written as a list (`t=1718,v1=5257a8`). Query holds a token
	// instead, for a vendor that sends nothing but the address it was given:
	// the engine then writes no such address to a log.
	Header string
	Part   string
	Query  string

	// Signature is a [ProofHMAC]'s.
	Signature

	// Time is when the vendor signed, which makes an old delivery useless to
	// whoever copied it. Nil where the vendor signs no time.
	Time *ProofTime

	// Secret is the place holding the secret that proves what comes to each address, such
	// as `company.signing_secret`.
	Secret map[Address]string
}

// ProofKind is a scheme of proof.
type ProofKind string

const (
	// ProofHMAC is a signature over the delivery.
	ProofHMAC ProofKind = "hmac"
	// ProofToken is the secret itself, sent in a header or in the address.
	ProofToken ProofKind = "token"
	// ProofStandard is the Standard Webhooks scheme, its headers and all.
	ProofStandard ProofKind = "standard"
)

// ProofKinds is every scheme.
var ProofKinds = []ProofKind{ProofHMAC, ProofToken, ProofStandard}

// Valid reports whether k is a scheme this build knows.
func (k ProofKind) Valid() bool { return slices.Contains(ProofKinds, k) }

// ProofTime is where the time of signing stands, read by [Moment], and how old
// one may be.
type ProofTime struct {
	Header string
	Part   string
	Within time.Duration
}

// Missed is a vendor that keeps a log of what it sent, and sends one again only when it is
// asked to. The program finds those that nobody took while no node was there, and has each
// sent once more (internal/redeliver).
type Missed struct {
	// Horizon is how far back the vendor can still send one again.
	Horizon time.Duration

	// Pace is the least time between two that are asked for.
	Pace time.Duration
}

// GivesUp is a vendor that stops sending events once its deliveries fail for long enough,
// tells nobody, and starts again only where a person has it do so. The engine knows when no
// node of its own took any for so long, and says which addresses heard nothing since
// (internal/redeliver).
type GivesUp struct {
	// After is how long it bears that.
	After time.Duration

	// Remedy is what a person does at the vendor then, in the words of its own pages.
	Remedy string
}

const (
	// MinGivesUp is the least that a module may name: the fleet keeps no shorter absence of
	// its own (EdgeAwayThreshold in internal/coord).
	MinGivesUp = time.Hour

	// MaxGivesUp is the most: a longer absence leaves no record that it could be measured by
	// (DeliveryRetention in internal/coord).
	MaxGivesUp = 7 * 24 * time.Hour

	// MaxHorizon is the longest a module may name. The fleet remembers what it took for
	// longer (DeliveryRetention in internal/coord), or one that comes again would be taken
	// for a new one.
	MaxHorizon = 7 * 24 * time.Hour

	// defaultPace is the pace of a module that names none. The module of a vendor that
	// allows fewer than sixty a minute says so.
	defaultPace = time.Second
)

// Handshake is a delivery the vendor sends to try the address. It is
// answered, and never read as an event. One that comes as a GET, as some
// vendors send theirs, can be nothing else.
type Handshake struct {
	When Condition

	// Echo is the value sent back: in Header, as the whole body where Text,
	// and otherwise as JSON under Key, which is the last key of its own path
	// unless the definition names another.
	Echo   Value
	Header string
	Text   bool
	Key    string

	// Unsigned answers before the proof, for a vendor that tries the address
	// before it has shown anybody the secret.
	Unsigned bool

	// Keep names the kept secret the vendor sends in this delivery. It is
	// taken once, while there is none, or a stranger could replace it.
	Keep string
}

const maxEvents = 100

func (a at) webhook() *Webhook {
	w, before := &Webhook{Steps: map[Address][]vendortext.Text{}}, len(a.r.headers)
	var steps, register, missed, proof *at
	a.object(keys{
		"address": func(v at) {
			v.oneOrMore(len(Addresses), func(v at) {
				switch whose := oneOf(v, Addresses); {
				case whose == "":
				case w.Has(whose):
					v.fail("is there twice")
				default:
					w.Addresses = append(w.Addresses, whose)
				}
			})
		},
		"steps": func(v at) { steps = &v },
		"register": func(v at) {
			register = &v
			v.object(keys{"by": func(v at) { w.Register = oneOf(v, Bys) }}, "by")
		},
		"proof":      func(v at) { proof = &v },
		"missed":     func(v at) { missed = &v },
		"gives_up":   func(v at) { w.GivesUp = v.givesUp() },
		"handshakes": func(v at) { v.oneOrMore(4, func(v at) { w.Handshakes = append(w.Handshakes, v.handshake()) }) },
		"id":         func(v at) { w.ID = v.value() },
		"at":         func(v at) { w.At = v.value() },
		"events":     func(v at) { v.list(maxEvents, func(v at) { w.Events = append(w.Events, v.event()) }) },
	}, "proof", "id", "events")
	if len(w.Addresses) == 0 {
		w.Addresses = []Address{AddressCompany}
	}
	// READ LAST, since each rests on the addresses, and those may be written after it.
	if missed != nil {
		w.Missed = missed.missed(w.Addresses)
	}
	if proof != nil {
		w.Proof = proof.proof(w.Addresses)
	}
	w.Headers = slices.Clone(a.r.headers[before:])
	slices.Sort(w.Headers)
	w.Headers = slices.DeleteFunc(slices.Compact(w.Headers), func(name string) bool { return strings.EqualFold(name, w.Proof.Header) })
	if steps != nil {
		steps.byAddress(w.Addresses, false, func(whose Address, v at) { w.Steps[whose] = v.steps(whose.half()) })
	}
	if register != nil {
		register.registers(w)
	}
	return w
}

// registers holds that w has an address without steps, which is the program's to register,
// and that it may bring what is kept with each of those.
func (a at) registers(w *Webhook) {
	var brings []half
	for _, whose := range w.Addresses {
		if len(w.Steps[whose]) == 0 {
			brings = append(brings, whose.half())
		}
	}
	if len(brings) == 0 {
		a.fail("is the program's to do, so nobody has steps to follow: write one of the two for each address")
	}
	a.asks(brings...)
}

// missed reads how the events that nobody took at these addresses come again. The program
// may keep ids and names as it has one sent, never a secret: the company's for its address,
// and an agent's for that agent's.
func (a at) missed(addresses []Address) *Missed {
	m := &Missed{Pace: defaultPace}
	a.object(keys{
		"by":      func(v at) { oneOf(v, Bys) },
		"horizon": func(v at) { m.Horizon = v.span(time.Hour, MaxHorizon) },
		"pace":    func(v at) { m.Pace = v.span(time.Second, time.Minute) },
	}, "by", "horizon")
	asks := asked{at: a, open: true}
	for _, whose := range addresses {
		asks.brings = append(asks.brings, whose.half())
	}
	a.r.asked = append(a.r.asked, asks)
	return m
}

func (a at) givesUp() *GivesUp {
	g := &GivesUp{}
	a.object(keys{
		"after":  func(v at) { g.After = v.span(MinGivesUp, MaxGivesUp) },
		"remedy": func(v at) { g.Remedy = v.phrase(maxSentence) },
	}, "after", "remedy")
	return g
}

// byAddress reads what a webhook that has these addresses says of each: the value itself
// where there is one, and one under each one's name where there are two. all is something
// that none of them can do without.
func (a at) byAddress(has []Address, all bool, each func(Address, at)) {
	switch {
	case a.isMapping():
	case len(has) == 1:
		each(has[0], a)
		return
	default:
		a.fail("is not the same for both addresses: write one under %s", words.And(has))
		return
	}
	known, needed := keys{}, []string{}
	for _, whose := range Addresses {
		known[string(whose)] = func(v at) { each(whose, v) }
		switch {
		case !slices.Contains(has, whose):
			known[string(whose)] = func(v at) { v.fail("is for an address that the webhook does not have") }
		case all:
			needed = append(needed, string(whose))
		}
	}
	a.object(known, needed...)
}

func (a at) proof(of []Address) Proof {
	p := Proof{Secret: map[Address]string{}}
	a.r.proof = a
	known := p.keys(spot{own: []string{"body", "time", "address"}, headers: true})
	maps.Copy(known, keys{
		"kind":   func(v at) { p.Kind = oneOf(v, ProofKinds) },
		"header": func(v at) { p.Header = v.phrase(maxLabel) },
		"part":   func(v at) { p.Part = v.phrase(MaxName) },
		"query":  func(v at) { p.Query = v.phrase(MaxName) },
		"secret": func(v at) {
			v.byAddress(of, true, func(whose Address, v at) {
				// An optional secret is a webhook a company may leave alone.
				p.Secret[whose], _ = v.signingSecret(spot{half: agentHalf, alone: true}).Only()
			})
		},
		"time": func(v at) {
			t := &ProofTime{}
			v.object(keys{
				"header": func(v at) { t.Header = v.phrase(maxLabel) },
				"part":   func(v at) { t.Part = v.phrase(MaxName) },
				"within": func(v at) { t.Within = v.span(time.Minute, time.Hour) },
			}, "within")
			if t.Header == "" && t.Part == "" {
				v.fail("needs a header, or a part of the signature's own")
			}
			p.Time = t
		},
	})
	a.object(known, "kind", "secret")

	hmac := p.Hash != "" || !p.Value.IsZero() || !p.Signs.IsZero() || p.Time != nil || p.Part != ""
	switch p.Kind {
	case ProofHMAC:
		if p.Header == "" || p.Query != "" || p.Hash == "" || p.Value.IsZero() || p.Signs.IsZero() {
			a.fail("is an hmac and needs header, hash, value and signs")
			break
		}
		signsTime := slices.Contains(p.Signs.Places(), "time")
		switch {
		case !slices.Contains(p.Signs.Places(), "body"):
			a.fail("does not sign {body}, so a copied signature would carry any event")
		case signsTime != (p.Time != nil):
			a.fail("needs both time and {time} in signs: a time nobody signed proves nothing")
		}
	case ProofToken:
		if (p.Header == "") == (p.Query == "") || hmac {
			a.fail("is a token and takes one of header and query, and the secret")
		}
	case ProofStandard:
		if p.Header != "" || p.Query != "" || hmac {
			a.fail("is the standard scheme, which says everything but the secret")
		}
	}
	return p
}

func (a at) handshake() Handshake {
	var h Handshake
	a.object(keys{
		"when":     func(v at) { h.When = v.condition() },
		"echo":     func(v at) { h.Echo = v.value() },
		"header":   func(v at) { h.Header = v.phrase(maxLabel) },
		"text":     func(v at) { h.Text = v.flag() },
		"key":      func(v at) { h.Key = v.phrase(maxLabel) },
		"unsigned": func(v at) { h.Unsigned = v.flag() },
		"keep": func(v at) {
			h.Keep = v.phrase(MaxName)
			a.r.fills = append(a.r.fills, fill{at: v, name: h.Keep, secret: true})
		},
	}, "when", "echo")
	switch {
	case h.Keep != "" && !h.Unsigned:
		a.fail("brings the secret itself, so nothing can have signed it: write unsigned: true")
	case h.Header != "" && (h.Text || h.Key != ""), h.Text && h.Key != "":
		a.fail("sends its echo back in one way: header, text or key")
	case h.Header == "" && !h.Text && h.Key == "":
		if h.Key = h.Echo.key(); h.Key == "" && !h.Echo.IsZero() {
			a.fail("sends back an echo that has no name of its own: write header, text or key")
		}
	}
	return h
}
