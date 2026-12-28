package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
)

// fetchWithin bounds the question, which a node routes nothing else beside
// (internal/notify): room for a slow vendor's answer or two ([call.Timeout]).
const fetchWithin = 30 * time.Second

// MostFetched is the most that may be fetched for an event, in bytes: the longest page or
// comment that somebody reads to know what an event is about, and an agent is shown.
const MostFetched = 64 << 10

// FetchQuestion asks for what an event leaves out ([module.Event.Fetch]).
type FetchQuestion struct {
	Question

	// Event is which one it is, by its place among the definition's, from 0.
	Event    int       `json:"event"`
	Delivery Delivered `json:"delivery"`
}

// Delivered is what the vendor sent, WITHOUT WHAT PROVED IT: a token there is the secret
// itself, and a signature is of no use to anybody who does not have that.
type Delivered struct {
	// Headers are those that the definition reads.
	Headers map[string]string `json:"headers,omitempty" untrusted:"name"`
	Query   map[string]string `json:"query,omitempty" untrusted:"name"`

	// Body is its JSON, whose numbers keep their digits.
	Body any `json:"body"`
}

// FetchAnswer is what the event's entry reads as `fetched.<path>`, an object.
type FetchAnswer struct {
	// Fetched is not one text that could be fenced: each that the event shows is, as one of
	// the delivery's own is (internal/notify).
	Fetched json.RawMessage `json:"fetched,omitempty" untrusted:"name"`

	// Refused is why the vendor won't tell. Nothing is asked again then, and the event says
	// what the delivery does.
	Refused *Refused `json:"refused,omitempty"`

	read any
}

// Fetch has the program look up, as the company, what event leaves out of the delivery d. A
// vendor that won't tell is a [*Refused].
func (a *Asker) Fetch(ctx context.Context, event int, d deliver.Delivery) (any, error) {
	hook := a.Definition.Webhook
	if hook == nil || event < 0 || event >= len(hook.Events) || hook.Events[event].Fetch != module.ByProgram {
		return nil, fmt.Errorf("ask: %s has no event %d that its program looks anything up for", a.Connection, event)
	}
	doc, err := d.Doc(hook.Proof)
	if err != nil {
		return nil, err
	}
	asked, err := a.question(ctx, DoFetch, fetchWithin)
	if err != nil {
		return nil, err
	}
	question := FetchQuestion{Question: asked, Event: event,
		Delivery: Delivered{Headers: map[string]string{}, Query: map[string]string{}, Body: doc.Body}}
	for _, name := range hook.Headers {
		if v, ok := doc.Header(name); ok {
			question.Delivery.Headers[name] = v
		}
	}
	for name := range d.Public(hook.Proof).Query {
		question.Delivery.Query[name], _ = doc.Query(name)
	}
	answer := &FetchAnswer{}
	if err := a.ask(ctx, DoFetch, allowed{within: fetchWithin}, question, answer); err != nil {
		return nil, err
	}
	if answer.Refused != nil {
		return nil, answer.Refused
	}
	return answer.read, nil
}

func (f *FetchAnswer) judge(*module.Definition) error {
	switch {
	case f.Refused != nil:
		return f.Refused.judge()
	case len(f.Fetched) > MostFetched:
		return fmt.Errorf("has fetched more than %d bytes: leave out what the event does not read", MostFetched)
	}
	read, ok := module.Decode(string(f.Fetched)).(map[string]any)
	if !ok {
		return errors.New("has neither fetched, an object, nor refused")
	}
	f.read = read
	return nil
}
