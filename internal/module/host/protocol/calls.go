package protocol

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/crewlet/crewlet/internal/words"
)

// Calls is the engine's side of what a program asks for in one run. Its methods
// are called side by side, each with a context that ends with the run or when the
// program closes the call. EACH RETURNS SOON AFTER THAT: a run is over once all of
// them have.
//
// WHAT A PROGRAM IS TOLD OF AN ERROR IS CHOSEN HERE: the words of a [Refusal] or a
// [Failure]. Any other error is told as a failure with no reason given, because an
// error's text can hold what a program may not read, such as an address with the
// credential the engine put in it. Whoever implements this logs that one.
type Calls interface {
	// Send sends a request to the vendor. What it returns is what the program
	// reads, so a secret the request keeps is out of it already.
	Send(ctx context.Context, r Request) (Response, error)

	// Read is a value of the module's state, nil where the key holds none.
	Read(ctx context.Context, key string) (json.RawMessage, error)

	// Write sets a key of the module's state, or clears it where value is null.
	Write(ctx context.Context, key string, value json.RawMessage) error

	// Log takes a line for the node's log, and returns at once: other runs of the
	// program wait for it. THE WORDS ARE THE PROGRAM'S, whatever level it gave
	// them, and no line at info or above carries such words (internal/logging).
	Log(ctx context.Context, level slog.Level, line string)
}

// Refusal is a call the engine did not do and never will as it is, in words the
// program is told.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// Failure is a call that did not work out, in words the program is told.
type Failure struct {
	Why string

	// Unsure is a request that may have changed something at the vendor all the
	// same: whoever makes it again looks there first.
	Unsure bool
}

func (f Failure) Error() string { return f.Why }

// Request is one a program asks the engine to send. This package holds it to its
// shape alone: which hosts and which names it may use is the definition's to say.
type Request struct {
	Method string `json:"method"`
	URL    string `json:"url"`

	// As names what the engine signs it with.
	As string `json:"as"`

	// Where are the words it is signed for, by name, where that takes any.
	Where map[string]string `json:"where"`

	// Agent is whose own credential that is, where the question is about several
	// agents.
	Agent string `json:"agent"`

	Headers map[string]string `json:"headers"`

	// Body is sent piece after piece. An [Address] can have pieces too.
	Body []Piece `json:"body"`

	// Keeps is what the engine takes out of the answer and keeps: the name the
	// definition gives it, and the path to it in the answer.
	Keeps map[string]string `json:"keeps"`
}

// Methods are the ones a request may have: those a definition may write
// (internal/module).
var Methods = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// Check holds a request to its shape.
func (r Request) Check() error {
	switch {
	case !slices.Contains(Methods, r.Method):
		return Refusal("a request's method is one of " + words.Or(Methods))
	case r.URL == "":
		return Refusal("a request needs a url")
	case len(r.Body) > 0 && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		return Refusal("a " + r.Method + " has no body")
	}
	return nil
}

// Address is where a request of a plan goes: one text, or pieces that are each a text or an id
// that an earlier request brings ([Piece.From]).
type Address []Piece

// UnmarshalJSONFrom reads one: a string, or a list of pieces.
func (a *Address) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*a = nil
	if dec.PeekKind() == '"' {
		*a = Address{{}}
		return jsonv2.UnmarshalDecode(dec, &(*a)[0].Text)
	}
	if err := jsonv2.UnmarshalDecode(dec, (*[]Piece)(a)); err != nil {
		return err
	}
	for _, p := range *a {
		if p.Bytes != nil || p.File != "" || p.Secret != nil {
			return errors.New("a piece of an address is text or from")
		}
	}
	return nil
}

// Piece is one part of a body: Text, Bytes, a File, a Secret or what an earlier request
// brings, and one of them only.
type Piece struct {
	Text  string
	Bytes []byte

	// File is the place in an agent's call of a file that stands here, whole: args.image,
	// or args.shots[0] for the first of a list. The program names it and never has it.
	File string

	// From is an id that an earlier request of the same plan brings: edit.id is what the answer
	// of the one called edit has as id.
	From string

	Secret *Secret
}

// Secret is one the engine writes into a body, for a vendor that is told it: what
// signs its events is agreed on that way. The program names it and never has it.
type Secret struct {
	// Place is what the definition calls it.
	Place string

	In SecretIn
}

// SecretIn is what a secret is written into, and so which of its characters are
// escaped.
type SecretIn string

const (
	// InJSON is between the quotes of a JSON text.
	InJSON SecretIn = "json"
	// InForm is a value of a form.
	InForm SecretIn = "form"
)

// SecretIns are both.
var SecretIns = []SecretIn{InJSON, InForm}

// Valid is whether i is one of them.
func (i SecretIn) Valid() bool { return slices.Contains(SecretIns, i) }

// UnmarshalJSONFrom reads a piece: a string, or an object with bytes, a file, a
// secret or from.
func (p *Piece) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*p = Piece{}
	if dec.PeekKind() == '"' {
		return jsonv2.UnmarshalDecode(dec, &p.Text)
	}
	var o struct {
		Bytes  *[]byte  `json:"bytes"`
		File   *string  `json:"file"`
		From   *string  `json:"from"`
		Secret *string  `json:"secret"`
		In     SecretIn `json:"in"`
	}
	if err := jsonv2.UnmarshalDecode(dec, &o); err != nil {
		return err
	}
	switch {
	case count(o.Bytes != nil, o.File != nil, o.From != nil, o.Secret != nil) != 1:
		return errors.New("a piece of a body is text, bytes, a file, a secret or from")
	case o.Secret == nil && o.In != "":
		return errors.New("in belongs to a secret")
	case o.Bytes != nil:
		p.Bytes = *o.Bytes
	case o.Secret != nil:
		if *o.Secret == "" || !o.In.Valid() {
			return errors.New("a secret needs its name, and says what it is written in: " + words.Or(SecretIns))
		}
		p.Secret = &Secret{Place: *o.Secret, In: o.In}
	case o.From != nil:
		if p.From = *o.From; p.From == "" {
			return errors.New("from needs the name of what brings it")
		}
	case *o.File == "":
		return errors.New("a file needs its name")
	default:
		p.File = *o.File
	}
	return nil
}

// Response is the vendor's answer to a [Request].
type Response struct {
	Status int
	Header http.Header

	// Body is read as the program asks for it, and closed once it has it all or
	// wants no more. Nil is an answer without one.
	Body io.ReadCloser

	// Outcome is what the definition makes of the answer, so a program need not
	// know the vendor's ways of saying no a second time.
	Outcome string

	// Unkept says why what the request was to keep is not kept, though the vendor
	// did what was asked. It is for the program to undo that.
	Unkept string
}
