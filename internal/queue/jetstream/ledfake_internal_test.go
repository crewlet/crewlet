package jetstream

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nats-io/nats-server/v2/server"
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

// forwards is js for a fake that stands before it: what it doesn't answer itself goes to the fake
// under it, or to the broker.
func forwards(ctx context.Context, js jetstream.JetStream, subject string, req []byte) (*nats.Msg, error) {
	if own, ok := js.(interface {
		RequestWithContext(context.Context, string, []byte) (*nats.Msg, error)
	}); ok {
		return own.RequestWithContext(ctx, subject, req)
	}
	return js.Conn().RequestWithContext(ctx, subject, req)
}

// infoAsked is the stream whose info is asked for on subject, empty where something else is.
func infoAsked(subject string) string {
	_, stream, _ := strings.Cut(subject, ".STREAM.INFO.")
	return stream
}

// noStream is a leader's answer that there is no such stream.
func noStream() (*nats.Msg, error) {
	return reply(server.ApiResponse{Error: server.NewJSStreamNotFoundError()})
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
