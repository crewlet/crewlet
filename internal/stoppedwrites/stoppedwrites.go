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
// The check has no code for this state, only its words: "write error", and "apply error"
// for a member that stopped applying the list of streams and consumers. A case on the
// real server holds the first, so a release that says it otherwise turns red. A copy that
// is behind or without a majority is reported by the check in other words, and is not this.
//
// # A disk that doesn't answer
//
// The check takes locks the server holds while it writes a message, and reads
// directories (stream.go, getWriteErr; filestore.go; v2.15.3). So where the disk hangs
// rather than fails, the check hangs with it, and a caller that waited would hang too:
// every alarm of this node is judged on one beat. [Watch] takes the check on a goroutine
// of its own and waits [lookWithin] for it.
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

// The server's check words a write error, a stream's, its log's or a consumer's, as
// writeError (jetstream_cluster.go, isStreamHealthy; monitor.go, healthz; v2.15.3), and
// as applyError one that ended this member's copy of the list of streams until it
// restarts (jetstream_cluster.go, setMetaWriteErr).
const (
	writeError = "write error"
	applyError = "meta layer apply error"
)

// switchedOff is the cause of a [Broker] stop, which the check has no words for.
const switchedOff = "the server switched its streams off"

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
// [ErrUnread] where it can't tell, beside what it found before that. It waits for as long
// as the disk does, so what may not hang asks a [Watch].
func Read(ns *server.Server) ([]Stop, error) {
	if !ns.Running() {
		return nil, fmt.Errorf("%w: it is stopped", ErrUnread)
	}
	if !ns.JetStreamEnabled() {
		return []Stop{{Scope: Broker, Cause: switchedOff}}, nil
	}
	question := Question
	stops, err := Judge(ns.Healthz(&question))
	if len(stops) > 0 {
		countCopies(ns, question.Account, stops)
	}
	return stops, err
}

// Question is what a server's health check is asked, here and by the other members of its
// cluster (internal/shortcopy).
var Question = server.HealthzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Details: true}

// ReadList is whether ns stopped writing its list of streams, or every stream, and what
// ended that. It reads no stream, so it is cheap enough for a wait's every poll.
func ReadList(ns *server.Server) (Stop, bool) {
	if !ns.Running() {
		return Stop{}, false
	}
	if !ns.JetStreamEnabled() {
		return Stop{Scope: Broker, Cause: switchedOff}, true
	}
	// What it can't tell is no stop: a member that starts has no leader yet.
	stops, _ := Judge(ns.Healthz(&server.HealthzOptions{JSMetaOnly: true, Details: true}))
	if len(stops) == 0 {
		return Stop{}, false
	}
	return stops[0], true
}

// Judge is what health, a server's answer to [Question], says is no longer written, the
// widest first, and [ErrUnread] where it ended before the streams.
func Judge(health *server.HealthStatus) ([]Stop, error) {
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
		if strings.Contains(e.Error, writeError) || strings.Contains(e.Error, applyError) {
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

// lookWithin is how long a caller waits for a look: a hundred times what the slowest
// twentieth takes, so a busy machine's is still heard, and a quarter of the second a
// health probe commonly gives the whole answer.
const lookWithin = 250 * time.Millisecond

// errOut is a look that stays out.
var errOut = fmt.Errorf("%w: it hasn't answered within %s", ErrUnread, lookWithin)

// Watch keeps what the last look found. A nil one is a node whose broker holds no
// streams, and has found nothing.
type Watch struct {
	read func() ([]Stop, error)

	mu    sync.Mutex
	stops []Stop
	err   error
	at    time.Time

	// out is the look that hasn't answered yet, nil where none is.
	out *look
}

// look is one asking of the check.
type look struct {
	began time.Time
	// answered closes once the answer is kept.
	answered chan struct{}
	// said is whether the log has heard that it stays out.
	said bool
}

// For is the watch over ns.
func For(ns *server.Server) *Watch {
	return &Watch{read: func() ([]Stop, error) { return Read(ns) }}
}

// Stops is [Watch.Look] for a caller that shows what is known: the last look's finding
// stands where this one can't tell.
func (w *Watch) Stops() []Stop {
	stops, _ := w.Look()
	return stops
}

// Look is what the broker no longer writes, the widest first, by a look no older than
// [lookEvery]. [ErrUnread] is one that can't tell, or hasn't answered within
// [lookWithin]: what the last one found then stands, beside what this one did find. A
// stop ends only with the server's own word that the stream is well.
//
// ONE LOOK AT A TIME, since one that hangs can't be ended: it is on the server's own
// locks. A call while it is out answers from what is known, and its answer counts
// whenever it comes. It leaves nothing else running, and ends with the process.
func (w *Watch) Look() ([]Stop, error) {
	if w == nil {
		return nil, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.out == nil {
		if !w.at.IsZero() && time.Since(w.at) < lookEvery {
			return slices.Clone(w.stops), w.err
		}
		w.out = &look{began: time.Now(), answered: make(chan struct{})}
		go w.take(w.out)
	}
	out := w.out
	w.mu.Unlock()
	bound := time.NewTimer(lookWithin - time.Since(out.began))
	defer bound.Stop()
	select {
	case <-out.answered:
	case <-bound.C:
	}
	w.mu.Lock()
	if w.out != out {
		return slices.Clone(w.stops), w.err
	}
	if !out.said {
		out.said = true
		logging.Get("stoppedwrites").Error("broker_check_unanswered", "within", lookWithin.String(),
			"detail", "the embedded broker's health check waits, as it does on a disk that doesn't answer: "+
				"what it no longer writes is unknown until it does, and no other look is taken meanwhile")
	}
	return slices.Clone(w.stops), errOut
}

// take asks the check and keeps its answer, however late.
func (w *Watch) take(out *look) {
	found, err := w.read()
	w.mu.Lock()
	defer w.mu.Unlock()
	if out.said {
		logging.Get("stoppedwrites").Info("broker_check_answered", "after", time.Since(out.began).String())
	}
	if err != nil {
		for _, was := range w.stops {
			if !slices.ContainsFunc(found, was.same) {
				found = append(found, was)
			}
		}
	}
	w.report(found)
	w.stops, w.err, w.at, w.out = found, err, time.Now(), nil
	close(out.answered)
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
