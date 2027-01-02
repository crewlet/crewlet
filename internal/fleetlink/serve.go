package fleetlink

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodetls"
)

// proveWithin is how long the two ends have to prove themselves to each other: two round trips, each as long
// as a request across the link is given ([jsapi.RequestTerm]).
const proveWithin = 2 * jsapi.RequestTerm

// carried is what one direction of a link is copied through: two TLS records.
const carried = 32 << 10

// Server takes links for the broker of this node.
type Server struct {
	identity *nodetls.Identity
	broker   func(context.Context) (net.Conn, error)
	log      *slog.Logger
}

// NewServer takes the links of whoever proves itself to identity. Each goes to a connection that broker
// opens: one to this node's own leaf listener, which then asks for the leaf's key, as on a link that dialled
// it.
func NewServer(identity *nodetls.Identity, broker func(context.Context) (net.Conn, error)) *Server {
	return &Server{identity: identity, broker: broker, log: logging.Get("fleetlink")}
}

// Take takes the link that r asks for and carries it until either end closes it. The log names whoever asks
// as client, which the caller knows: r comes from a proxy where one stands in front.
func (s *Server) Take(w http.ResponseWriter, r *http.Request, client string) {
	ctx, from := r.Context(), logging.Remote(client)
	// DEBUG: whoever reaches the dashboard can cause it as often as they like. A server that is refused says why in
	// its own log.
	refused := func(why any) { s.log.DebugContext(ctx, "fleet_link_refused", from, "error", why) }
	// BEFORE ANYTHING IS HELD FOR WHOEVER ASKS (package doc).
	if !s.identity.Admits(r.Header.Get(PassHeader)) {
		refused(httpjson.CodeLinkOtherKeys)
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeLinkOtherKeys)
		return
	}
	// Both headers are one hop's own, and something in front that passes no WebSocket on leaves them out.
	if !names(r.Header, "Connection", "upgrade") || !names(r.Header, "Upgrade", "websocket") {
		refused(httpjson.CodeLinkNoWebSocket)
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "websocket")
		httpjson.Fail(w, http.StatusUpgradeRequired, httpjson.CodeLinkNoWebSocket)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		refused(err)
		return
	}
	l := &link{raw: newConn(ws, client)}
	defer func() { _ = l.Close() }()
	if err = s.prove(ctx, l); err != nil {
		refused(err)
		return
	}
	broker, err := s.broker(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "fleet_link_not_taken", from, "error", err,
			"detail", "a server of the company came to this node's broker over the dashboard's address, and the "+
				"broker took no connection; the server dials again")
		return
	}
	if _, err = l.Write(hasIt); err != nil {
		_ = broker.Close()
		refused(err)
		return
	}
	node := l.ConnectionState().PeerCertificates[0].Subject.CommonName
	s.log.InfoContext(ctx, "fleet_link_opened", "node", node, from)
	join(l, broker)
	s.log.InfoContext(ctx, "fleet_link_closed", "node", node, from)
}

// names reports whether a header that holds a list has word in it.
func names(h http.Header, header, word string) bool {
	return slices.ContainsFunc(h.Values(header), func(list string) bool {
		return slices.ContainsFunc(strings.Split(list, ","), func(one string) bool {
			return strings.EqualFold(strings.TrimSpace(one), word)
		})
	})
}

// prove has the caller on l show its certificate, and shows it this node's.
func (s *Server) prove(ctx context.Context, l *link) error {
	ctx, done := context.WithTimeout(ctx, proveWithin)
	defer done()
	l.Conn = tls.Server(l.raw, s.identity.Server(Protocol))
	return l.HandshakeContext(ctx)
}

// join carries bytes both ways between a and b until either ends, then closes both.
func join(a, b net.Conn) {
	var both sync.WaitGroup
	both.Go(func() { carry(a, b) })
	carry(b, a)
	both.Wait()
}

// carry copies what from sends into to until one of them ends, and closes both, so that the other direction
// ends too.
func carry(to, from net.Conn) {
	defer func() {
		_ = from.Close()
		_ = to.Close()
	}()
	held := make([]byte, carried)
	for {
		n, err := from.Read(held)
		if n > 0 {
			if _, werr := to.Write(held[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
