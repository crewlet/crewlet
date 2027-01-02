package jetstream

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/logging"
)

// natsLogger adapts nats-server's printf-style logger onto the engine's
// structured one, under its own component so the broker's lines stand apart
// from the engine's. Without it nats-server logs NOTHING: a server never
// handed a logger returns early from every log call, silently, though
// `opts.NoLog` reads false.
//
// Noticef is boot narration the engine already announces, so DEBUG; whatever
// reports something wrong keeps its severity, but for what is another's doing
// ([natsLogger.Errorf]). Whether nats-server calls Debugf at all is
// [Config.Debug] (`stream.debug`), a knob apart from the engine's level: its
// lines run two per KV key listing, a steady stream on an idle node. Fatalf
// does not exit ([natsLogger.Fatalf]).
type natsLogger struct {
	log *slog.Logger
	// auth counts the callers that turn this server's certificate away ([natsLogger.unproven]).
	auth *brokerAuth
	// death is where a Fatalf is declared: the server's own, built beside
	// it so the declaration reaches whoever started this server.
	death *Death
	// removed is set once the server says that the others took it out ([embeddedServer.takenOut]).
	removed *atomic.Bool
	// names puts the address of a member's API where the server names what it was given for it ([memberAddresses]).
	names *strings.Replacer
}

// newNATSLogger builds the bridge, BOUND TO THE MEMBER IT SPEAKS FOR. It takes
// no verbosity: [natsLogger.emit] asks the sink per line, so a level raised
// after the server was built still takes effect.
//
// The server name is required because several brokers can share a process (a
// fleet test's members), and the question about a fleet that did not form is
// WHICH MEMBER said "has NO quorum". Empty is rendered, not omitted: a blank
// says "one member" (solo), a missing attribute "this build does not report it".
func newNATSLogger(cfg Config, auth *brokerAuth, death *Death, removed *atomic.Bool) natsLogger {
	var names []string
	// A list that can't be read starts no server ([embeddedOptions]).
	members, _ := memberAddresses(cfg.LeafURLs)
	// FROM THE LIST'S END: what stands for its twelfth begins with what stands for its first.
	for _, m := range slices.Backward(members) {
		if m.api != "" {
			names = append(names, m.dial.Host, m.api)
		}
	}
	return natsLogger{
		log:  logging.Get("queue.nats.server").With("server", cfg.ServerName),
		auth: auth, death: death, removed: removed, names: strings.NewReplacer(names...),
	}
}

// Every line is event `nats_server` with nats-server's sentence under
// `detail`, since an event name is a short token, never a sentence; the level
// carries the severity.
func (l natsLogger) emit(level slog.Level, format string, v ...any) {
	// Enabled before Sprintf: with debug on nats-server calls Debugf per
	// protocol event, and a suppressed line must not pay to format.
	if !l.log.Enabled(context.Background(), level) {
		return
	}
	l.log.Log(context.Background(), level, "nats_server", "detail", l.names.Replace(fmt.Sprintf(format, v...)))
}

func (l natsLogger) Noticef(format string, v ...any) { l.emit(slog.LevelDebug, format, v...) }
func (l natsLogger) Warnf(format string, v ...any)   { l.emit(slog.LevelWarn, format, v...) }
func (l natsLogger) Debugf(format string, v ...any)  { l.emit(slog.LevelDebug, format, v...) }
func (l natsLogger) Tracef(format string, v ...any)  { l.emit(slog.LevelDebug, format, v...) }

// Errorf is an Error line, but for some of nats-server's own reports.
//
// A connection its authenticator refused (server/client.go authViolation) is
// DEBUG: it repeats per attempt, at a rate and with a username the peer chooses,
// and the authenticator already counts every refusal and logs it as
// broker_peer_refused once a minute a class. The dialer's side ("Route Error
// 'Authorization Violation'") keeps its level: that is this node failing to
// join, bounded by the route's back-off.
//
// A handshake that came to nothing is as bad as whose doing it is ([natsLogger.unproven]).
//
// A peer that can't be reached is WARN ([unreachablePeer]), and so is that this server was taken out, which somebody asked for ([takenOutSaid]).
func (l natsLogger) Errorf(format string, v ...any) {
	level := slog.LevelError
	if h, ok := handshakeOf(format, v); ok {
		l.unproven(h)
		return
	}
	switch {
	case refusedAuthentication(format, v):
		level = slog.LevelDebug
	case unreachablePeer(format):
		level = slog.LevelWarn
	case format == takenOutSaid:
		level = slog.LevelWarn
		l.removed.Store(true)
	}
	l.emit(level, format, v...)
}

// handshake is a TLS handshake of a route or a leaf link that came to nothing, as nats-server reports it
// (server/client.go doTLSHandshake, v2.15.4).
type handshake struct {
	with     string
	listener Listener
	err      error
	said     string
}

func handshakeOf(format string, v []any) (handshake, bool) {
	with, ours := strings.CutSuffix(format, " - TLS %s handshake error: %v%s")
	if !ours || len(v) != 3 {
		return handshake{}, false
	}
	err, ours := v[1].(error)
	h := handshake{with: hostOf(strings.Split(with, " - ")[0]), listener: ListenerLeaf, err: err, said: fmt.Sprintf(format, v...)}
	if v[0] == "route" {
		h.listener = ListenerRoute
	}
	return h, ours
}

// What crypto/tls says of the handshakes that fail for want of a key in common. No type of it tells one alert from another.
const (
	// namedNobody is said where a caller named a key that this node hasn't got.
	namedNobody = "tls: no certificates configured"
	// hasNoKey is said where this node dialled and named a key that the member hasn't got.
	hasNoKey = "remote error: tls: unrecognized name"
	// turnedAway is said where a caller has other material for the key it named, so that it trusts nothing signed here.
	turnedAway = "remote error: tls: bad certificate"
)

// otherKeys is what to do about it, for who dialled.
const otherKeys = "this node and the one that it dialled have no key in common, or other material under one id: " +
	"give both files the same secrets.keys"

// unproven says that a route or a leaf link wasn't made, and counts the one refusal that the listener hears of here alone.
//
// AN ERROR WHERE THIS NODE DIALLED and the two have no key in common: it doesn't join. Who came here is the other node's
// failure, or a stranger's knocking, at a rate that they choose: the first is counted ([brokerAuth.refuse]) and says so
// itself, and of the second whoever only connects and goes, as a probe does, is no news.
func (l natsLogger) unproven(h handshake) {
	var theirs *tls.CertificateVerificationError
	level := slog.LevelWarn
	switch said := h.err.Error(); {
	case errors.As(h.err, &theirs), said == hasNoKey:
		level, h.said = slog.LevelError, h.said+": "+otherKeys
	case said == turnedAway:
		level = slog.LevelDebug
		l.auth.refuse(PeerRefusal{h.listener, PresentedInvalid}, "", h.with)
	case said == namedNobody, isGone(h.err):
		level = slog.LevelDebug
	}
	l.emit(level, "%s", h.said)
}

// isGone reports whether the other end went before the handshake was over, or never said a word of it.
func isGone(err error) bool {
	var late net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.As(err, &late) && late.Timeout()
}

// takenOutSaid is nats-server's report that the others took this server out of their group, in the moment before it switches its streams off
// (jetstream_cluster.go processRemovePeer, v2.15.4). NOTHING ELSE IT OFFERS TELLS THAT from streams switched off for a disk. That it still says
// so in these words is jetstreamtest's to hold, on a real one.
const takenOutSaid = "JetStream being DISABLED, our server was removed from the cluster"

// refusedAuthentication reports whether a line is nats-server's report of an
// authentication it refused: [server.ErrAuthentication] handed in as an
// argument, or its text closing the format — a client's Errorf prefixes the
// format with the connection's own label, so the bare form is the TAIL.
func refusedAuthentication(format string, v []any) bool {
	for _, arg := range v {
		if err, ok := arg.(error); ok && errors.Is(err, server.ErrAuthentication) {
			return true
		}
	}
	return strings.HasSuffix(format, server.ErrAuthentication.Error())
}

// unreachablePeer reports whether a line is nats-server's report of a member it
// dialled and didn't reach (server/route.go connectToRoute, server/leafnode.go
// connectToRemoteLeafNode, v2.15.4).
//
// NO FAILURE OF THIS NODE'S: a member goes at every restart, and stays away for as
// long as somebody stopped it. Whether one that is away should run is judged from
// what the company's stores say of it (`node_gone`), and an Error line here would
// have the Advisor find a fault in every node beside it (internal/errorcount).
func unreachablePeer(format string) bool {
	return strings.HasPrefix(format, "Error trying to connect to route ") ||
		strings.HasPrefix(format, "Error trying to connect as leafnode ")
}

// Fatalf is an Error line and a declaration of the broker's death ([Death]),
// and it RETURNS: exiting would take the engine down from inside a library,
// which `NoSigs` exists to prevent. Logging alone is not enough: stock
// nats-server exits on Fatalf, so it calls one and returns from the step it
// was on (a store it could not take, a listener it could not bind), leaving a
// half-started server a boot would wait its whole readiness budget on. During
// boot [startEmbedded] refuses with nats-server's reason; after it the engine
// ends the node ([Server.Death]).
func (l natsLogger) Fatalf(format string, v ...any) {
	l.emit(slog.LevelError, format, v...)
	l.death.declare(format, v...)
}
