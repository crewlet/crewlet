package module

import (
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// Webhook is what the vendor sends the engine: how a delivery is proven, told
// from a repeat, and read. No module's code sees one before it is proven.
type Webhook struct {
	Address Address

	// Steps are what a person does with the address at the vendor.
	Steps []vendortext.Text

	// Register is [ByProgram] where the program gives the vendor the address, so
	// that nobody has Steps to follow.
	Register By

	Proof      Proof
	Handshakes []Handshake

	// ID is what makes two deliveries the same one.
	ID Value

	// At is when it happened by the vendor's clock, read by [Moment]. Zero,
	// and a delivery that does not say, take the arrival.
	At Path

	Events []Event
}

// Address is how many addresses a webhook has.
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

// half is whose form the address is announced on, and whose secret proves what
// comes to it.
func (a Address) half() half {
	if a == AddressAgent {
		return agentHalf
	}
	return companyHalf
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

	// Hash, Value and Signs are an [ProofHMAC]'s: the hash, how the
	// signature is written ({hex} or {base64}), and the text it covers.
	Hash  Hash
	Value Template
	Signs Template

	// Time is when the vendor signed, which makes an old delivery useless to
	// whoever copied it. Nil where the vendor signs no time.
	Time *ProofTime

	// Secret is the one place holding the secret.
	Secret Template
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

// Hash is the hash of an HMAC.
type Hash string

// The hashes a vendor's HMAC may use.
const (
	SHA256 Hash = "sha256"
	SHA512 Hash = "sha512"
	// SHA1 is still what some vendors sign with. An HMAC does not rest on
	// what SHA-1 lost.
	SHA1 Hash = "sha1"
)

// Hashes is every one.
var Hashes = []Hash{SHA256, SHA512, SHA1}

// Valid reports whether h is one this build knows.
func (h Hash) Valid() bool { return slices.Contains(Hashes, h) }

// ProofTime is where the time of signing stands, read by [Moment], and how old
// one may be.
type ProofTime struct {
	Header string
	Part   string
	Within time.Duration
}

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
	w := &Webhook{Address: AddressCompany}
	var steps, register *at
	known := keys{
		"address": func(v at) { w.Address = oneOf(v, Addresses) },
		"steps":   func(v at) { steps = &v },
		"register": func(v at) {
			register = &v
			v.object(keys{"by": func(v at) { w.Register = oneOf(v, Bys) }}, "by")
			v.asks(companyHalf)
		},
		"proof":      func(v at) { w.Proof = v.proof() },
		"handshakes": func(v at) { v.oneOrMore(4, func(v at) { w.Handshakes = append(w.Handshakes, v.handshake()) }) },
		"id":         func(v at) { w.ID = v.value() },
		"at":         func(v at) { w.At = v.pathInto() },
		"events":     func(v at) { v.list(maxEvents, func(v at) { w.Events = append(w.Events, v.event()) }) },
	}
	a.object(known, "proof", "id", "events")
	switch {
	case register == nil:
	case steps != nil:
		register.fail("is the program's to do, so nobody has steps to follow: write one of the two")
	case w.Address == AddressAgent:
		register.fail("is for one address of the company's: with an address per agent, steps say where a person writes each")
	}
	if steps != nil {
		// READ LAST: they stand on the form the address is announced by, and
		// it may be written after them.
		w.Steps = steps.steps(w.Address.half())
	}
	return w
}

func (a at) proof() Proof {
	var p Proof
	a.r.proof = a
	signed := spot{own: []string{"body", "time", "address"}, headers: true}
	a.object(keys{
		"kind":   func(v at) { p.Kind = oneOf(v, ProofKinds) },
		"header": func(v at) { p.Header = v.phrase(maxLabel) },
		"part":   func(v at) { p.Part = v.phrase(MaxName) },
		"query":  func(v at) { p.Query = v.phrase(MaxName) },
		"hash":   func(v at) { p.Hash = oneOf(v, Hashes) },
		"value":  func(v at) { p.Value = v.template(maxLabel, spot{own: []string{"hex", "base64"}}) },
		"signs":  func(v at) { p.Signs = v.template(maxValue, signed) },
		// An optional secret is a webhook a company may leave alone.
		"secret": func(v at) { p.Secret = v.template(maxLabel, spot{half: agentHalf, secrets: true, alone: true}) },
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
	}, "kind", "secret")

	hmac := p.Hash != "" || !p.Value.IsZero() || !p.Signs.IsZero() || p.Time != nil || p.Part != ""
	switch p.Kind {
	case ProofHMAC:
		if p.Header == "" || p.Query != "" || p.Hash == "" || p.Value.IsZero() || p.Signs.IsZero() {
			a.fail("is an hmac and needs header, hash, value and signs")
			break
		}
		signsTime := slices.Contains(p.Signs.Places(), "time")
		switch {
		case len(p.Value.Places()) != 1:
			a.fail("has a value that is not one signature: it holds {hex} or {base64}, once")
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
	if _, only := p.Secret.Only(); !only && !p.Secret.IsZero() {
		a.fail("has a secret that is more than one place such as {company.signing_secret}")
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
