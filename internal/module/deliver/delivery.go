package deliver

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
)

// ErrMalformed is a delivery that is no JSON object or list, or one that two
// readers could read differently. Sending it again changes nothing.
var ErrMalformed = errors.New("the delivery cannot be read")

// Delivery is one request as it arrived.
type Delivery struct {
	Body   []byte
	Header http.Header
	Query  url.Values

	// Address is the address the vendor was given, whole. It is what a
	// vendor signs, and never what the request says of itself: a caller
	// chooses its own Host header.
	Address string
}

// Kept is a delivery off the queue, once the edge has proven it. FROM THE BYTES THAT WERE
// SIGNED, never from the body the edge decoded: that one is no list, and its numbers have
// lost their digits.
func Kept(w types.RawWebhook) Delivery {
	d := Delivery{Body: w.BodyRaw, Header: http.Header{}, Query: url.Values{}}
	for name, value := range w.Headers {
		d.Header.Set(name, value)
	}
	for name, value := range w.Query {
		d.Query.Set(name, value)
	}
	return d
}

// Doc is the delivery as a definition's paths read it, without the value that
// proves it under p.
//
// NUMBERS KEEP THEIR DIGITS: an id of eighteen digits read as a float is
// another thing's id.
func (d Delivery) Doc(p module.Proof) (module.Doc, error) {
	if err := unambiguous(d.Body); err != nil {
		return module.Doc{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	dec := json.NewDecoder(bytes.NewReader(d.Body))
	dec.UseNumber()
	var body any
	if err := dec.Decode(&body); err != nil {
		return module.Doc{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	switch body.(type) {
	case map[string]any, []any:
	default:
		return module.Doc{}, fmt.Errorf("%w: it is neither an object nor a list", ErrMalformed)
	}
	doc := d.Bare(p)
	doc.Body = body
	return doc, nil
}

// Bare is the delivery without its body, which is all there is of a GET. A
// vendor sends one to try the address and never to tell of an event, so only
// [Handshake] is asked about it.
func (d Delivery) Bare(p module.Proof) module.Doc {
	d = d.Public(p)
	return module.Doc{
		Header: func(name string) (string, bool) {
			v := d.Header.Values(name)
			return strings.Join(v, ", "), len(v) > 0
		},
		Query: func(name string) (string, bool) { return d.Query.Get(name), d.Query.Has(name) },
	}
}

// Public is the delivery without the header or query value that holds p's
// token. A signature stays: it is no key, and it is what tells an operator an
// unsigned delivery from a wrongly signed one.
func (d Delivery) Public(p module.Proof) Delivery {
	if p.Kind != module.ProofToken {
		return d
	}
	if p.Header != "" {
		d.Header = d.Header.Clone()
		d.Header.Del(p.Header)
	}
	if p.Query != "" {
		d.Query = maps.Clone(d.Query)
		d.Query.Del(p.Query)
	}
	return d
}

// unambiguous reports what makes raw something other than one JSON value that
// every reader reads alike. Bytes that are no UTF-8 are let through: a vendor
// that cuts a long text in the middle of a letter still sent the event.
func unambiguous(raw []byte) error {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	if _, err := dec.ReadValue(); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("it is empty")
		}
		if errors.Is(err, jsontext.ErrDuplicateName) {
			return errors.New("it has one key twice in the same object")
		}
		return errors.New("it is no JSON")
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return errors.New("it goes on after its JSON ends")
	}
	return nil
}
