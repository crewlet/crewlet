// Package jsapi decides which JetStream API a connection speaks.
//
// # Why there are two
//
// A node reaches JetStream in one of four ways, and they are two APIs:
//
//   - A MEMBER of the engine's own embedded fleet — solo, or one of a
//     clustered set — runs JetStream in its own process.
//   - A LEAF of that fleet — a node that keeps no durable state, holds no
//     stream replica and is in no raft group — runs a broker with JetStream
//     switched OFF and reaches the members' JetStream across its leaf link.
//   - A CLIENT of an external cluster dials somebody else's broker.
//   - A GUEST of the fleet's cluster (internal/queue/jetstream's OpenGuest),
//     for a node whose engine can't run, runs a broker with JetStream switched
//     OFF as well, beside the members and not across a link.
//
// A leaf's own broker answers nothing on `$JS.API.>`: that subject is served
// by a JetStream in the connection's account, and a leaf has none. What
// crosses a leaf link is a JetStream DOMAIN — `$JS.<domain>.API.>` — which a
// member serves for its whole account and a leaf forwards. So every member of
// the embedded fleet serves one fixed domain, [Domain], and every client of
// that fleet addresses it: a member's own clients, whose local server answers
// the domain's subjects exactly as it answers the plain ones, and a leaf's,
// for whom it is the only JetStream there is. One API on every node of the
// fleet, so no caller ever has to know which kind of node it is on — the
// shape that fails is the one where a caller picks, because the wrong pick is
// a node that boots, reaches its broker, and times out on its first stream.
//
// An external cluster is the other API. Its domain, if it has one, is its
// operator's; the engine addresses the connection account's own JetStream,
// which is what `stream.type: nats` has always meant. A guest takes it too: it
// must not have the members' domain, or they count it as one of them, and a
// cluster's server without JetStream passes its account's requests on to those
// that run it.
//
// # Why it is a package
//
// Five subsystems build a JetStream client over a connection they were
// handed — the queue, both coordination stores, the memory changelog and the
// backup — and a rule written five times is five places to disagree (see
// adr/0008). Measured on this build's broker: a leaf's client on the plain API
// timed out on its first call, and the same client on the domain created a
// stream, published under a per-subject expectation, fetched from a durable
// consumer and compare-and-set a KV key.
//
// # And the requests a caller makes past the client
//
// A caller that needs a request the client does not make in the shape it
// needs makes it through this package, addressed here: a stream leader's read
// of one message ([Leader]), the paged listings ([Leader.Subjects], [Meta]),
// and a reader's pulls of a consumer it made for one read ([Pulls]) — asked by
// hand on one inbox the reader holds for the whole read, every word the server
// sends about a pull named ([Event]), and which of them ends it counted as the
// server counts it, so one rule serves every reader that pulls a consumer
// itself (internal/queue/jetstream's copy reads and dead-letter listings; its
// domain consumers' standing pull reads its statuses with [PullStatus]).
//
// # The leader's reads, and their time
//
// A direct get can be answered "not found" by a replica that is behind, so a
// read whose "none" must be true goes to the stream's leader, and
// [ErrNoMessage] is only the leader's word. Even that word is checked: a server
// that cannot open its files for a moment answers "no message" for what it
// holds, so a read that finds nothing asks the leader's subject index, which is
// in its memory, and is [ErrUnread] where that names the message
// ([Leader.Confirm]). Its search by instant goes past such a file unsaid, so what
// that finds is held against what stands before it by sequence
// ([Leader.ConfirmSince]). Only the leader answers, and a
// member that still believes in a leader its group just lost takes the request
// and says nothing, so no read is asked once for its caller's deadline or the
// client's five seconds: it is hedged ([jsprovision.ReadBoundedWith]), and
// each page of a listing is its own hedged read, never the whole listing,
// which would restart from its first page every two seconds. NOR IS A MEMBER'S
// REFUSAL THE LEADER'S WORD: on the embedded fleet a question that was refused
// for want of a leader is put once more where each member's answer comes back,
// and read past every refusal there ([ServeEveryAnswer]). Only a reader with
// another way to ask ends at the first ([Leader.Heeding]).
//
// How long a read waits is ONE rule per direction, so callers do not size it
// apiece. A reply that may be a whole large message is given the time it takes
// to ARRIVE ([Arrival]: its handling in the engine's processes, which the race
// detector slows by orders of magnitude, and its crossing of a link at the
// floor), or each re-ask builds another whole reply beside the first. A write
// crosses raw ([Sending], [WriteBound], [Budget]), each send after the first
// given one more crossing up to [WriteSends], and the end is fixed when the
// budget starts, since counting per send gave a write met by an in-flight
// answer a crossing every time and no end. A reply past the transport never
// crosses a leaf's link, which the far server closes whole ([ReplyBytes]), so
// such a message is read raw from a consumer instead ([Leader.Leading]).
//
// # A read that a leader which was replaced can't answer
//
// Such a leader answers from its own copy as if it led: for up to twenty seconds where it was
// cut off, for as long as its disk hangs where that is why, also once it was taken out of the
// group and no answer names it. Nothing it says tells it from the leader. So [Leader.Proven]
// takes a message for the newest on its subject only where A COPY SHOWS THAT IT REACHES the
// stream's end, as a leader states it that lately heard from a majority ([Leader.Index]):
//
//   - THE MESSAGE ITSELF is at that end or past it.
//   - ELSE ANY MEMBER IS ASKED FOR A NEWER ONE, by a direct read from the sequence after it,
//     which sends that message or none and then where the copy ends (`multi_last`, though it
//     names one subject). One request more, small whatever the message holds, and nothing left
//     standing on a server. The value itself is not read so: a member behind would send a large
//     one for nothing, and a silent one have it sent twice.
//   - ELSE BY A PASS over the leader's copy ([Pass.UpTo]), beside the second question, for an
//     account in which no member answers.
//
// The end is kept for half a second for every read of the stream ([Proof]), which is how old
// an answer can be. NOTHING FOUND IS ABSENT BY THE NAMES ALONE, asked for by that read: a
// message can go by its age while an old leader still has it.
//
// THE PROCESS'S OWN WRITES are an end as well ([Proof.Wrote]). One that was heard is held against
// a leader that states less until it does so again after [lessFor], and against no other stream of
// the name, told by when the broker made it ([Index.Made]).
//
// A stream's messages from a sequence on ([Leader.Messages]) are a pass held to the same: after
// an index, and up to that index's end.
//
// ONE MESSAGE AT A SEQUENCE, or the next from it, is the same on every copy that has it, so
// [Leader.At] and [Leader.Next] hold finding none alone to that. An info ([Leader.Info]) is taken
// from a leader that heard from a majority, as the index is; a start alone goes by any copy's
// ([Leader.AnyInfo]). Where a stream lets no member answer, the newest on a subject is read as a
// listing is, by its place ([Leader.NewestOn]).
//
// WHAT IS LEFT is what [heardWithin] leaves, for WRITES OF OTHERS alone: a leader cut off from its
// successor alone, or whose machine was paused, is believed for about two seconds.
//
// # A window across a link
//
// [WindowCrossing] sizes what a node's bulk transfers hold out across a link
// at once, because what waits behind them is any request sent after them on
// the link, or whose answer crosses back after them: a read, a small write or
// a lease renewal on the same connection, the coordination store's, which
// every lease renewal of the node rides, or on another connection crossing
// the same link or a bottleneck on it that queues first in first out. Every
// one of them is held to [RequestTerm], whatever lease the node holds, and one
// not answered inside it is unknown. One read term is the least the request's
// own round trip is given anywhere ([jsprovision.ReadTerm]).
//
// THE SUM OF BOTH DIRECTIONS is what such a request waits behind: its bytes
// queue behind what the node sent, and its answer behind what the link is
// bringing back. So a link has ONE window ([Window], [LinkWindow]), owned by
// its queue's connection and shared first come first served by the object
// store's puts and its downloads' and walks' pulls; one window each way held such a request 7.75 seconds at the floor
// (ADR-0161).
//
// # The consumers a node makes for itself
//
// A consumer that its maker alone reads, a listing's or a watch's, says in its
// name what it is for, and which process of which node made it
// ([API.OwnConsumer]), as [API.For] told the client it was made through. So a
// node's next process can have the broker remove what one that was killed
// left behind ([ClearLeft]), which the broker may never do by itself
// (ADR-3656).
package jsapi

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// Domain is the JetStream domain every broker of the engine's own embedded
// fleet serves.
//
// A CONSTANT rather than a setting, because it names nothing an operator has
// to choose between: it is the fleet's internal address for its own
// JetStream, every member must agree on it or a leaf reaches half of them,
// and it never leaves the fleet. A knob here would be one that can only be
// set wrong.
const Domain = "crewlet"

// ErrUnnamed reports an API nobody chose.
var ErrUnnamed = errors.New("jsapi: no JetStream API was named — a connection " +
	"is to the embedded fleet (Embedded) or to an external cluster (Account)")

// API is the JetStream a client addresses.
//
// THE ZERO VALUE IS REFUSED rather than read as either API. Read as the
// account's own it works on every member of the embedded fleet and times out
// on every leaf; read as the domain it times out on every external cluster.
// Both are a node that boots and then fails on first use, so a caller that
// forgot to say is told at construction instead.
type API struct {
	domain string
	named  bool
	// owner is whose consumers a client of it names its own ([API.For]).
	owner owner
}

// Embedded is the API of the engine's own embedded fleet: its domain.
func Embedded() API { return API{domain: Domain, named: true} }

// Account is the API of the connection account's own JetStream: an external
// cluster the engine dials, or the fleet's own that it is a guest of.
func Account() API { return API{named: true} }

// Named reports whether this API was chosen.
func (a API) Named() bool { return a.named }

// Domain is the JetStream domain this API addresses, empty for an account's
// own.
func (a API) Domain() string { return a.domain }

// String names the API for a log line.
func (a API) String() string {
	switch {
	case !a.named:
		return "unnamed"
	case a.domain == "":
		return "account"
	}
	return "domain " + a.domain
}

// RequestTerm is how long one request of a client [API.Client] builds waits
// for its answer when its caller set no deadline: the client library's own
// five seconds, stated here so a release cannot move what the engine is sized
// against: a hedged read's bound ([Leader]), a coordination compare-and-set's
// wait on a leader's in-flight answer (internal/jsinflight's Decide), boot
// steps and duty ticks. IT IS A PUBLISH'S ACKNOWLEDGEMENT'S: milliseconds (a
// raft commit), never answered if not by then, and never re-asked (a second
// publish is a second write); one across a link is given more ([WriteSends],
// [WriteBound], [Budget]). NOT A METADATA WRITE'S: a stream's or consumer's
// create, update or delete is file-store work a loaded member takes seconds
// over, and waits [jsprovision.AskTerm] (#2468); a metadata read waits
// [jsprovision.ReadTerm].
const RequestTerm = 5 * time.Second

// WindowCrossing is the longest the bytes a link's window holds out, both
// directions together, may take to cross the link and still leave a request
// sent behind them answered inside its [RequestTerm]: the term less one
// [jsprovision.ReadTerm], the request's own round trip, four seconds. The
// window holds no more than the slowest link the engine allows
// (objstore.MiBPace) carries in that ([LinkWindow]). Sized by the request's
// term, never a lease's heartbeat (the package doc, "A window across a link").
const WindowCrossing = RequestTerm - jsprovision.ReadTerm

// Across is t for requests that cross a link: a consumer its maker alone reads
// ([jsprovision.MakeOwn]) is taken for lost only after [RequestTerm], inside
// which its reply crosses behind all the link's window holds out
// ([WindowCrossing]).
func Across(t jsprovision.Timing) jsprovision.Timing {
	t.OwnTerm = max(t.OwnTerm, RequestTerm)
	return t
}

// Renewing is nc as a read's timing watches it ([jsprovision.Timing.On]): by how
// often the client made it anew after a drop, and, where the server it dials in
// process counts one, the link behind that server too (a leaf's, which drops with
// nc still up). Nil for no connection, whose reads hear of none.
func Renewing(nc *nats.Conn) jsprovision.Renewals {
	if nc == nil {
		return nil
	}
	return renewing{nc}
}

type renewing struct{ nc *nats.Conn }

func (r renewing) Renewals() uint64 {
	n := r.nc.Stats().Reconnects
	if behind, ok := r.nc.Opts.InProcessServer.(jsprovision.Renewals); ok {
		n += behind.Renewals()
	}
	return n
}

// Client is a JetStream client over nc that speaks this API, its every
// request held to [RequestTerm] where its caller set no deadline.
func (a API) Client(nc *nats.Conn) (jetstream.JetStream, error) {
	switch {
	case !a.named:
		return nil, ErrUnnamed
	case nc == nil:
		return nil, errors.New("jsapi: a NATS connection is required")
	}
	var js jetstream.JetStream
	var err error
	if term := jetstream.WithDefaultTimeout(RequestTerm); a.domain == "" {
		js, err = jetstream.New(nc, term)
	} else {
		js, err = jetstream.NewWithDomain(nc, a.domain, term)
	}
	if err != nil {
		return nil, err
	}
	return client{JetStream: js, api: a}, nil
}

// client is a client as [API.Client] builds it, which says which API it speaks and for whom ([Of]).
type client struct {
	jetstream.JetStream
	api API
}

func (c client) API() (API, error) { return c.api, nil }

// speaker is a client that says which API it speaks and for whom: one [API.Client] built, or one
// around it.
type speaker interface{ API() (API, error) }

// Push is the client's legacy JetStream context over nc in this API, the one
// a push consumer is subscribed through (the jetstream package has none), its
// every request held to wait where its caller set no deadline: what the
// client's own KV watch builds (nats.go jetstream/kv.go legacyJetStream), for
// a caller that subscribes its own (internal/coord/kv's bucket watch). Its
// requests are the consumer's create and the client's re-creates of it, so
// wait is a metadata write's term ([jsprovision.AskTerm]), never
// [RequestTerm]; a wait of zero or less, which the client would read as
// none, is refused.
func (a API) Push(nc *nats.Conn, wait time.Duration) (nats.JetStreamContext, error) {
	switch {
	case !a.named:
		return nil, ErrUnnamed
	case nc == nil:
		return nil, errors.New("jsapi: a NATS connection is required")
	case wait <= 0:
		return nil, fmt.Errorf("jsapi: a push context's wait is %v; it needs the term of a metadata write", wait)
	case a.domain == "":
		return nc.JetStream(nats.MaxWait(wait))
	}
	return nc.JetStream(nats.Domain(a.domain), nats.MaxWait(wait))
}

// accountPrefix is the prefix of every subject the account's own JetStream
// answers.
const accountPrefix = "$JS.API."

// Subject turns a subject of the account's own API (one of nats-server's
// `JSApi…` constants) into the subject this API answers the same request on,
// for callers reaching past the client so a leaf of the embedded fleet reaches
// the same JetStream a member does:
//
//   - the backup's stream snapshot, which the client has no call for;
//   - `STREAM.MSG.GET` from a stream's LEADER ([Leader]): on a stream allowing
//     direct gets the client sends only `DIRECT.GET`, which a lagging replica
//     answers too;
//   - `STREAM.PURGE` and `STREAM.MSG.DELETE` ([Leader.Purge], [Leader.Delete]):
//     the client takes the first answer, a member's refusal too, and drops how
//     many messages a purge removed.
func (a API) Subject(subject string) (string, error) {
	switch {
	case !a.named:
		return "", ErrUnnamed
	case !strings.HasPrefix(subject, accountPrefix):
		return "", fmt.Errorf("jsapi: %q is not a JetStream API subject", subject)
	case a.domain == "":
		return subject, nil
	}
	return "$JS." + a.domain + ".API." + strings.TrimPrefix(subject, accountPrefix), nil
}
