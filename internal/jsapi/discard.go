package jsapi

import (
	"fmt"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Discard has the broker remove cons, a consumer of stream its maker alone reads
// ([jsprovision.MakeOwn]), and WAITS FOR NO ANSWER: a maker that has what it came
// for needs none, and an answer lost with a member that left would hold it for
// as long as it waits. Sent on the maker's own connection with no reply subject,
// as the server sends its own for a consumer nobody reads (v2.15.4,
// server/jetstream_cluster.go:8045). Best effort: one nobody heard leaves the
// consumer to its InactiveThreshold.
func (a API) Discard(nc *nats.Conn, stream string, cons jetstream.Consumer) {
	info := cons.CachedInfo()
	if info == nil {
		return
	}
	//metaterm:bound nobody waits for it: it has no reply subject
	subject, err := a.Subject(fmt.Sprintf(server.JSApiConsumerDeleteT, stream, info.Name))
	if err == nil {
		_ = nc.Publish(subject, nil)
	}
}
