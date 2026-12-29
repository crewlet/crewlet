// Package asktest stands in for a module's program, for the tests of what asks one.
package asktest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// Program answers each question it knows, by the question's `do`, with a function in
// place of a compiled program. The function's error is the program saying that it has
// no answer.
type Program map[string]func(ctx context.Context, q Question) (any, error)

// Question is what the program was asked, and the engine's side of what it may do
// about it.
type Question struct {
	Raw   json.RawMessage
	Calls protocol.Calls
}

// Into reads the question into v, whatever v leaves out.
func (q Question) Into(v any) error { return json.Unmarshal(q.Raw, v) }

// Reply is what came back of a request.
type Reply struct {
	Status  int
	Outcome string
	Unkept  string
	Body    string
}

// Send makes a request as a program does, and reads its answer whole.
func (q Question) Send(ctx context.Context, r protocol.Request) (Reply, error) {
	got, err := q.Calls.Send(ctx, r)
	if err != nil {
		return Reply{}, err
	}
	defer func() { _ = got.Body.Close() }()
	body, err := io.ReadAll(got.Body)
	return Reply{Status: got.Status, Outcome: got.Outcome, Unkept: got.Unkept, Body: string(body)}, err
}

// Get reads an address as as.
func (q Question) Get(ctx context.Context, url, as string) (Reply, error) {
	return q.Send(ctx, protocol.Request{Method: "GET", URL: url, As: as})
}

// Post sends body as JSON, as as, and has the engine keep what keeps names.
func (q Question) Post(ctx context.Context, url, as string, body any, keeps map[string]string) (Reply, error) {
	text, err := json.Marshal(body)
	if err != nil {
		return Reply{}, err
	}
	return q.Send(ctx, protocol.Request{Method: "POST", URL: url, As: as, Keeps: keeps,
		Headers: map[string]string{"Content-Type": "application/json"}, Body: []protocol.Piece{{Text: string(text)}}})
}

// Preparing is the question that stands for putting p on the node before its first run. One
// that p has no function for takes no time.
const Preparing = "preparing"

// Prepare does what p has for [Preparing].
func (p Program) Prepare(ctx context.Context, _ host.Program) error {
	if prepare := p[Preparing]; prepare != nil {
		_, err := prepare(ctx, Question{})
		return err
	}
	return nil
}

// Run runs p as a [host.Host] does a program.
func (p Program) Run(ctx context.Context, of host.Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	var asked struct {
		Do string `json:"do"`
	}
	if err := json.Unmarshal(question, &asked); err != nil {
		return nil, fmt.Errorf("asktest: the question: %w", err)
	}
	answer := p[asked.Do]
	if answer == nil {
		return nil, &host.RunError{Module: of.Module, Reason: host.Failed, Why: "it knows no question " + asked.Do}
	}
	said, err := answer(ctx, Question{Raw: question, Calls: calls})
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		if failed, ok := errors.AsType[*host.RunError](err); ok {
			return nil, failed
		}
		return nil, &host.RunError{Module: of.Module, Reason: host.Failed, Why: err.Error()}
	}
	return json.Marshal(said)
}
