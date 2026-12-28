package jetstream

import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
)

// ledFake is what a fake client embeds whose stream's leader is read: with a RequestWithContext
// of its own, what a [jsapi.Leader] of it asks reaches the fake.
type ledFake struct{ jetstream.JetStream }

func (ledFake) API() (jsapi.API, error) { return jsapi.Embedded(), nil }

func (ledFake) Options() jetstream.JetStreamOptions {
	return jetstream.JetStreamOptions{DefaultTimeout: jsapi.RequestTerm}
}

// reply is v as a broker answers it.
func reply(v any) (*nats.Msg, error) {
	body, err := json.Marshal(v)
	return &nats.Msg{Data: body}, err
}

// stating is a client whose stream's leader states info, whatever it is asked.
type stating struct {
	ledFake
	info jetstream.StreamInfo
}

func (s *stating) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	return reply(s.info)
}

// holdsFrom is a leader's answer that its stream holds nothing below first.
func holdsFrom(first uint64) (*nats.Msg, error) {
	return reply(&jetstream.StreamInfo{State: jetstream.StreamState{FirstSeq: first}})
}
