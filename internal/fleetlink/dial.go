package fleetlink

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/nodetls"
)

// dialStep is how long each step of a dial has before the far end has shown itself (the connection, the
// address's TLS, the answer): as long as a request across the link ([jsapi.RequestTerm]), so an address that
// is silent ends at its first.
const dialStep = jsapi.RequestTerm

// DialTerm is how long a dial takes at most: those three steps, and the proof.
const DialTerm = 3*dialStep + proveWithin

// ErrOtherKeys is a dial that reached a node with other keys than this one's.
var ErrOtherKeys = errors.New("the node that answers there has other secrets.keys than this one")

// Dialer opens links.
type Dialer struct {
	// Client is what it dials with, which in a running node is [Client]'s.
	Client *http.Client
	// Identity proves this node to the far end, and holds the far end to it.
	Identity *nodetls.Identity
}

// Client dials through the machine's proxy where it has one, and trusts an address's certificate where any client on
// this machine does.
func Client() *http.Client {
	return httpx.Customized(0, func(t *http.Transport) {
		t.DialContext = (&net.Dialer{Timeout: dialStep}).DialContext
		t.TLSHandshakeTimeout, t.ResponseHeaderTimeout = dialStep, dialStep
	})
}

// Dial opens a link at address, the one that the dashboard is opened at, and returns it once the node there
// has taken this one for the company's. counted is given the connection beneath the TLS, and what it returns
// is used in its place. ctx bounds the dialling alone.
func (d Dialer) Dial(ctx context.Context, address string, counted func(net.Conn) net.Conn) (net.Conn, error) {
	ctx, done := context.WithTimeout(ctx, DialTerm)
	defer done()
	open, err := d.open(ctx, address)
	if err != nil {
		return nil, fmt.Errorf("fleetlink: %s: %w", address, err)
	}
	raw := counted(open)
	l := &link{Conn: tls.Client(raw, d.Identity.Client(Protocol)), raw: raw}
	if err := l.taken(ctx); err != nil {
		_ = l.Close()
		return nil, fmt.Errorf("fleetlink: %s: %w", address, err)
	}
	return l, nil
}

// open opens the WebSocket.
func (d Dialer) open(ctx context.Context, address string) (*conn, error) {
	at, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	client := *d.Client
	// Nobody else is asked, and shown the pass, because this address says so ([Refusal]).
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ws, answer, err := websocket.Dial(ctx, at.JoinPath(Path).String(), &websocket.DialOptions{
		HTTPClient: &client, HTTPHeader: http.Header{PassHeader: {d.Identity.Pass()}},
	})
	var said []byte
	if answer != nil && answer.Body != nil {
		// At most the first KiB of it, which is what the library keeps.
		said, _ = io.ReadAll(answer.Body)
		_ = answer.Body.Close()
	}
	switch {
	case errors.Is(err, websocket.ErrBadStatus):
		return nil, Refusal(answer, said, Path, Path)
	case err != nil:
		return nil, bare(err)
	}
	return newConn(ws, address), nil
}

// bare is an HTTP client's error without the address, which whoever reads it has just been told.
func bare(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// Refusal is an answer to what was asked at path, for which nothing came of it: in the words of the node that gave it
// ([httpjson.Marked]), and else as the answer of something in front of one, or in its place, with what to do about it. opens is
// what something in front of the node is to let through.
func Refusal(answer *http.Response, said []byte, path, opens string) error {
	if httpjson.Marked(answer.Header) {
		var refused struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(said, &refused)
		if refused.Error == string(httpjson.CodeLinkOtherKeys) {
			return ErrOtherKeys
		}
		return fmt.Errorf("it answers %s: %s", answer.Status, cmp.Or(refused.Message, strings.TrimSpace(string(said))))
	}
	to, _ := answer.Location()
	switch status := answer.StatusCode; {
	case to != nil && strings.HasSuffix(to.Path, path):
		return fmt.Errorf("it sends whoever asks on to %s://%s%s: name that address in its place",
			to.Scheme, to.Host, strings.TrimSuffix(to.Path, path))
	case to != nil, status == http.StatusUnauthorized, status == http.StatusForbidden:
		return fmt.Errorf("it answers %s, as something in front of the node does that wants a sign-in of its own: "+
			"have it let %s through without one", answer.Status, opens)
	case status == http.StatusBadGateway, status == http.StatusServiceUnavailable, status == http.StatusGatewayTimeout:
		return fmt.Errorf("it answers %s: just now no node answers behind it", answer.Status)
	}
	return fmt.Errorf("it answers %s, and not as a Crewlet server does: name the address that the dashboard is opened at",
		answer.Status)
}

// link is a link whose two ends have proven themselves to each other.
type link struct {
	*tls.Conn
	raw net.Conn
	// first is what the far end's broker said before this end had asked for anything.
	first []byte
}

// taken proves both ends to each other. THE BROKER SPEAKS FIRST, and its first words are waited for: nothing
// before them says that the far end took this one's certificate, in TLS 1.3, nor that its broker took the link.
func (l *link) taken(ctx context.Context) error {
	defer context.AfterFunc(ctx, func() { _ = l.raw.Close() })()
	err := l.HandshakeContext(ctx)
	if err == nil {
		first := make([]byte, 4<<10)
		var n int
		n, err = l.Conn.Read(first)
		l.first = first[:n]
	}
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("the node there has not taken the link within %v: %w", DialTerm, ctx.Err())
	case errors.As(err, new(x509.UnknownAuthorityError)):
		// Either its active key is none of this node's, or it has none of theirs and took the pass all the same.
		return fmt.Errorf("%w (%w)", ErrOtherKeys, err)
	}
	return fmt.Errorf("the node there closed the link before its broker said anything: %w", err)
}

// Read reads the broker's first words before whatever follows them.
func (l *link) Read(p []byte) (int, error) {
	if len(l.first) > 0 {
		n := copy(p, l.first)
		l.first = l.first[n:]
		return n, nil
	}
	return l.Conn.Read(p)
}

// Close ends the link at once. NO GOODBYE OF ITS OWN, which waits for a far end that may read nothing any more:
// neither broker makes anything of how a link ended.
func (l *link) Close() error { return l.raw.Close() }
