package mailserver

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/netip"
	"slices"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// Job is what a process of this package is started for.
type Job string

// The jobs.
const (
	// JobProof says who wrote an email and what proves it (internal/email/mailproof).
	JobProof Job = "proof"
	// JobReading says what stands in an email (internal/email/mailread).
	JobReading Job = "reading"
	// JobDeliver hands an email to another mail server (internal/email/smtptalk).
	JobDeliver Job = "deliver"
	// JobTalk talks with every mail server that brings an email (internal/email/smtptalk).
	// It is the only one whose process does it more than once.
	JobTalk Job = "talk"
)

// Jobs is every [Job].
var Jobs = []Job{JobProof, JobReading, JobDeliver, JobTalk}

// Valid reports one of [Jobs].
func (j Job) Valid() bool { return slices.Contains(Jobs, j) }

// order is the first thing that a process is sent.
type order struct {
	Job Job `json:"job"`
	// Size is how long the email is that comes next, for a proof and a reading.
	Size int64 `json:"size,omitempty"`
	// Envelope is what a proof is told of the email's way here.
	Envelope mailproof.Envelope `json:"envelope,omitzero"`
	// Visit is where a delivery goes. The connection comes beside this.
	Visit visit `json:"visit,omitzero"`
	// Caller is whom a talk is with, over the connection that comes beside this.
	Caller caller `json:"caller,omitzero"`
}

// visit is a [smtptalk.Delivery] without its message, which is sent once the other server
// wants it. With Greet nothing is delivered ([smtptalk.Greet]). With Ready the talk has begun and
// is encrypted already, as the engine does it with a relay ([Server.Carry]).
type visit struct {
	Name  string           `json:"name"`
	From  mailtext.Address `json:"from,omitzero"`
	To    mailtext.Address `json:"to,omitzero"`
	Plain bool             `json:"plain,omitempty"`
	Greet bool             `json:"greet,omitempty"`
	Ready bool             `json:"ready,omitempty"`
}

// caller is a mail server that has connected, and the name that this one answers by.
type caller struct {
	Client netip.Addr `json:"client"`
	Name   string     `json:"name"`
}

// proving is what the process of a proof says: a question, or its result.
type proving struct {
	Ask    *question         `json:"ask,omitempty"`
	Result *mailproof.Result `json:"result,omitempty"`
	// Received is how many Received lines the email has.
	Received int `json:"received,omitempty"`
}

// question is one to the DNS.
type question struct {
	Kind kind   `json:"kind"`
	Name string `json:"name"`
}

// kind is what is asked for.
type kind string

const (
	kindTXT kind = "txt"
	kindMX  kind = "mx"
	kindIP4 kind = "ip4" // the addresses of a name, of one family
	kindIP6 kind = "ip6"
	kindPTR kind = "ptr" // the names of an address
)

// answer is what the DNS said to a question. Without a record there is none, unless nobody
// said so.
type answer struct {
	Silent bool         `json:"silent,omitempty"`
	Text   []string     `json:"text,omitempty"` // of TXT records, or names
	Hosts  []host       `json:"hosts,omitempty"`
	IPs    []netip.Addr `json:"ips,omitempty"`
}

// host is one MX record.
type host struct {
	Name  string `json:"name"`
	First uint16 `json:"first,omitempty"` // the lowest goes first
}

// reading is what the process of a reading says.
type reading struct{ mailread.Message }

// delivering is what the process of a delivery says, one of the three.
type delivering struct {
	// Wants is that the other server agreed to take the email.
	Wants bool `json:"wants,omitempty"`
	// Unfit is that the email is none that can be sent, and nobody has it.
	Unfit bool `json:"unfit,omitempty"`
	// Result is what became of it.
	Result *smtptalk.Result `json:"result,omitempty"`
}

// asked is what a talk asks its door ([smtptalk.Door]), one after the other. Who may connect the
// engine asks before there is one ([Server.Serve]).
type asked string

const (
	askedMail    asked = "mail"
	askedRcpt    asked = "rcpt"
	askedMessage asked = "message" // the text comes next, as a stream
	askedUnheard asked = "unheard" // which is told and not asked, and has an empty answer
	// notWaiting is no question: nobody waits for the answer to the last one any more.
	notWaiting asked = "not_waiting"
)

// talking is what the process of all talks says over the channel of one. NOTHING THAT THE
// ENGINE KNOWS ITSELF IS IN IT: whom it talks with, and which recipients the door took.
type talking struct {
	What asked `json:"what"`
	// Helo and Encryption come with MAIL, as in [smtptalk.Envelope].
	Helo       string `json:"helo,omitempty" untrusted:"name"`
	Encryption string `json:"encryption,omitempty"`
	// Address is the return address with MAIL, and none for the empty one. With RCPT it is the
	// recipient, and none for <postmaster>.
	Address mailtext.Address `json:"address,omitzero"`
}

// answering is what the engine says to a talk: an answer, or without one that it is to end.
type answering struct {
	Answer *smtptalk.Answer `json:"answer,omitempty"`
}

// The most that a process may say at once, in bytes of JSON.
const (
	// maxProving is for a proof's result with each of its texts as long as it may be, four
	// addresses, a name and eight domains, which comes to half of this.
	maxProving = 8 << 10
	// maxDelivering is for a delivery's, with 500 characters of the other server's words:
	// a quarter of this, though each character took two bytes.
	maxDelivering = 4 << 10
	// maxAsking is for a talk's, with an address of 254 characters and a name of 255: less than
	// half of this, though each of the name took two bytes.
	maxAsking = 2 << 10
	// maxValues is how many names, values and brackets there may be in any of them. A
	// reading has the most: some 3,000, with 100 files, 100 recipients and 100 message
	// IDs. An array of nothing but `{}` would else take fifty times its length in the
	// engine's memory.
	maxValues = 5_000
)

// UnmarshalJSONFrom reads no more than a proof has to say.
func (p *proving) UnmarshalJSONFrom(from *jsontext.Decoder) error {
	type fields proving
	return within(from, maxProving, (*fields)(p))
}

// UnmarshalJSONFrom reads no more than a reading has to say.
func (r *reading) UnmarshalJSONFrom(from *jsontext.Decoder) error {
	return within(from, mailread.MaxJSON, &r.Message)
}

// UnmarshalJSONFrom reads no more than a delivery has to say.
func (d *delivering) UnmarshalJSONFrom(from *jsontext.Decoder) error {
	type fields delivering
	return within(from, maxDelivering, (*fields)(d))
}

// UnmarshalJSONFrom reads no more than a talk has to ask.
func (a *talking) UnmarshalJSONFrom(from *jsontext.Decoder) error {
	type fields talking
	return within(from, maxAsking, (*fields)(a))
}

// within reads what a process said into v, by the rules it is read by anyway, unless it is
// longer than most or holds more than [maxValues].
func within(from *jsontext.Decoder, most int, v any) error {
	said, err := from.ReadValue()
	if err != nil {
		return err
	}
	if len(said) > most {
		return errors.New("it is too long")
	}
	values := jsontext.NewDecoder(bytes.NewReader(said))
	for n := 0; ; n++ {
		if _, err := values.ReadToken(); err != nil {
			break
		}
		if n == maxValues {
			return errors.New("it holds too much")
		}
	}
	return jsonv2.Unmarshal(said, v, from.Options())
}
