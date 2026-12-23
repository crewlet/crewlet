// Package stoppedwrites tells which streams this node's embedded broker no longer
// writes.
//
// # What the broker does with a write that failed
//
// A file it can't write or create makes nats-server refuse every later write to that
// stream, for as long as the process runs: the files can be whole again and it still
// refuses (filestore.go, setWriteErr, v2.15.3). Measured on that release, with a
// message file that couldn't be made:
//
//   - THE WRITER HEARS NOTHING. A refused write gets no answer, so it ends at its own
//     deadline, as one the broker never saw. Reads, the stream's information and the
//     account's are answered at once, so no probe that asks finds it.
//   - ONE COPY of the stream: it takes no writes until the broker starts again, and
//     then does.
//   - THREE COPIES: the member lets go of the lead, one write is lost, and the stream
//     goes on with the other two. The second member to fail ends it.
//
// The server says so in one place, its own health check, which this package asks in
// process ([Read]).
//
// # Why nothing is told about an external cluster
//
// Its health check is on a port of its operator's. What reaches the engine is a write
// that wasn't answered, which an election or a slow disk explains as well.
//
// # What it goes by
//
// The check has no code for this state, only its words, "write error". A case on the
// real server holds them, so a release that says it otherwise turns red. A copy that is
// behind or without a majority is reported by the check in other words, and is not this.
package stoppedwrites

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/logging"
)

// ErrUnread is a check that didn't get as far as the streams, so that no stop in it
// proves nothing.
var ErrUnread = errors.New("stoppedwrites: the broker's health check did not reach its streams")

// writeError is how the server's check words a write error, a stream's, its log's or a
// consumer's (jetstream_cluster.go, isStreamHealthy; monitor.go, healthz; v2.15.3).
const writeError = "write error"

// Scope is what stopped taking writes.
type Scope string

// The scopes, the widest first.
const (
	// Broker is every stream: the server switched its streams off, as it does when the
	// disk is full or refuses it.
	Broker Scope = "broker"
	// Metadata is this member's copy of the list of streams and consumers.
	Metadata Scope = "metadata"
	// Stream is this member's copy of one stream.
	Stream Scope = "stream"
	// Consumer is this member's copy of one consumer's position.
	Consumer Scope = "consumer"
)

// scopes orders them, the widest first.
var scopes = []Scope{Broker, Metadata, Stream, Consumer}

// Valid reports whether s is one of the scopes.
func (s Scope) Valid() bool { return slices.Contains(scopes, s) }

// Stop is one thing this member no longer writes.
type Stop struct {
	Scope Scope
	// Stream is the stream, or the consumer's; empty for a wider scope.
	Stream string
	// Consumer is the consumer, for that scope alone.
	Consumer string
	// Copies is how many copies the stream has: with one it takes no writes at all.
	// Zero where it couldn't be read, and for a wider scope.
	Copies int
	// Cause is the server's own words. They name files of this machine, so they are
	// for its log.
	Cause string
}

// same is whether s and other are the same thing, whatever is said of it.
func (s Stop) same(other Stop) bool {
	return s.Scope == other.Scope && s.Stream == other.Stream && s.Consumer == other.Consumer
}

// Read asks ns what it no longer writes of the engine's account, the widest first.
// [ErrUnread] where it can't tell, beside what it found before that.
func Read(ns *server.Server) ([]Stop, error) {
	if !ns.Running() {
		return nil, fmt.Errorf("%w: it is stopped", ErrUnread)
	}
	if !ns.JetStreamEnabled() {
		return []Stop{{Scope: Broker, Cause: "the server switched its streams off"}}, nil
	}
	account := ns.GlobalAccount().GetName()
	stops, err := judge(ns.Healthz(&server.HealthzOptions{Account: account, Details: true}))
	if len(stops) > 0 {
		countCopies(ns, account, stops)
	}
	return stops, err
}

// judge is what health says is no longer written, the widest first, and [ErrUnread]
// where it ended before the streams.
func judge(health *server.HealthStatus) ([]Stop, error) {
	if health.StatusCode == http.StatusNotFound {
		// The account has no stream yet, so there is nothing to write.
		return nil, nil
	}
	var stops []Stop
	var unread error
	for _, e := range health.Errors {
		stop := Stop{Stream: e.Stream, Consumer: e.Consumer, Cause: e.Error}
		switch e.Type {
		case server.HealthzErrorStream:
			stop.Scope = Stream
		case server.HealthzErrorConsumer:
			stop.Scope = Consumer
		default:
			// The check ends at the group's own fault, before any stream.
			stop.Scope = Metadata
			unread = fmt.Errorf("%w: %s", ErrUnread, e.Error)
		}
		if strings.Contains(e.Error, writeError) {
			stops = append(stops, stop)
		}
	}
	slices.SortFunc(stops, func(a, b Stop) int {
		return cmp.Or(slices.Index(scopes, a.Scope)-slices.Index(scopes, b.Scope),
			strings.Compare(a.Stream, b.Stream), strings.Compare(a.Consumer, b.Consumer))
	})
	return stops, unread
}

// countCopies fills in how many copies each stream has, which the check doesn't say.
func countCopies(ns *server.Server, account string, stops []Stop) {
	info, err := ns.Jsz(&server.JSzOptions{Account: account, Streams: true, Config: true})
	if err != nil {
		return
	}
	for _, detail := range info.AccountDetails {
		for _, s := range detail.Streams {
			for i := range stops {
				if stops[i].Stream == s.Name && s.Config != nil {
					stops[i].Copies = max(s.Config.Replicas, 1)
				}
			}
		}
	}
}

// lookEvery is how old a look may be before the next is taken: under the alarm
// beat's ten seconds, so each beat looks anew, while screens and a caller about to act
// on a stream share one. A look over 50 streams and 300 consumers of three copies takes
// 1.2 ms, 2.3 ms at the 95th percentile, and slowed none of 4,700 writes a second even
// fifty times a second.
const lookEvery = 5 * time.Second

// Watch keeps what the last look found. A nil one is a node whose broker holds no
// streams, and has found nothing.
type Watch struct {
	read func() ([]Stop, error)

	mu    sync.Mutex
	stops []Stop
	at    time.Time
}

// For is the watch over ns.
func For(ns *server.Server) *Watch {
	return &Watch{read: func() ([]Stop, error) { return Read(ns) }}
}

// Stops is what the broker no longer writes, the widest first, by a look no older than
// [lookEvery]. A look that can't tell keeps what the last one found and adds what it
// did find: a stop ends only with the server's own word that the stream is well.
func (w *Watch) Stops() []Stop {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if !w.at.IsZero() && now.Sub(w.at) < lookEvery {
		return slices.Clone(w.stops)
	}
	found, err := w.read()
	w.at = now
	if err != nil {
		for _, was := range w.stops {
			if !slices.ContainsFunc(found, was.same) {
				found = append(found, was)
			}
		}
	}
	w.report(found)
	w.stops = found
	return slices.Clone(found)
}

// report logs what began and what ended since the last look, w.mu held.
func (w *Watch) report(found []Stop) {
	log := logging.Get("stoppedwrites")
	for _, s := range found {
		if !slices.ContainsFunc(w.stops, s.same) {
			log.Error("broker_writes_stopped", "scope", string(s.Scope), "stream", s.Stream, "consumer", s.Consumer,
				"copies", s.Copies, "cause", s.Cause,
				"detail", "the embedded broker takes no more writes here until this node starts again, even once the disk is well")
		}
	}
	for _, s := range w.stops {
		if !slices.ContainsFunc(found, s.same) {
			log.Info("broker_writes_resumed", "scope", string(s.Scope), "stream", s.Stream, "consumer", s.Consumer)
		}
	}
}
