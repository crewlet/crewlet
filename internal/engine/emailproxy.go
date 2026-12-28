package engine

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/proxyline"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/httpx"
)

// WHO IS AT THE OTHER END of a connection for email. The proof of who wrote and every limit of the
// door go by that address, so it has to be the other mail server's own.
//
// A load balancer that brings connections under an address of its own can say whose each is, in one
// line before everything else (internal/email/proxyline). THAT LINE IS BELIEVED FROM THE ADDRESSES OF
// `mail.trusted_proxies` ALONE, and no server has any unless somebody enters them: from anybody else
// it would be a way to write in the name of every mail server there is.

const (
	// proxyLineTime is what a load balancer has for its line. The protocol asks for three seconds at
	// least, in which TCP sends a lost packet again, and the mail server behind it waits five
	// minutes for a greeting (RFC 5321, section 4.5.3.2.1).
	proxyLineTime = 5 * time.Second

	// mostProxyLines is how many lines are waited for at once: as many as there may be talks
	// (internal/email/door), so that whoever can't get in through a load balancer that says
	// nothing holds no more of this server than whoever can.
	mostProxyLines = 200

	// firstWordTime is how long somebody from inside the network is watched for a word before the
	// greeting. A load balancer sends its line in one go with the connection, and it is near.
	firstWordTime = 50 * time.Millisecond
)

// clientOfEmail is whom conn comes from, and whether there is anybody to talk to: not where a load
// balancer only looked, and not where nobody can say who came, who has heard so then.
func (e *Engine) clientOfEmail(ctx context.Context, l *emailListener, conn *net.TCPConn, talk *door.Talk) (client netip.Addr, stays bool) {
	peer := e.emailOutside().client(conn)
	switch {
	case l.isLeaving(): // Whoever comes now hears that at once.
		return peer, true
	case e.boot.Mail.Trusts(peer):
		return e.clientOfProxy(ctx, l, conn, talk, peer)
	case !httpx.Public(peer) && saysAWord(conn):
		// A LOAD BALANCER THAT NOBODY NAMED says whom it brings, and nobody believes it. Its line is no
		// mail, so without a look at it all email would stay out and nobody would hear why.
		smtptalk.Refuse(conn, talk.Hidden())
		return netip.Addr{}, false
	}
	return peer, true
}

// clientOfProxy is the same for the load balancer at peer, which has to say it.
func (e *Engine) clientOfProxy(ctx context.Context, l *emailListener, conn *net.TCPConn, talk *door.Talk, peer netip.Addr) (netip.Addr, bool) {
	defer l.lines.Add(-1)
	if l.lines.Add(1) > mostProxyLines {
		smtptalk.Refuse(conn, talk.Nameless())
		return netip.Addr{}, false
	}
	_ = conn.SetReadDeadline(time.Now().Add(proxyLineTime))
	stays := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	client, err := proxyline.Read(conn)
	stays()
	switch {
	case ctx.Err() != nil:
		client = peer // Email went off meanwhile, and that is what whoever comes hears.
	case errors.Is(err, proxyline.ErrNothing):
		return netip.Addr{}, false
	case err != nil:
		smtptalk.Refuse(conn, talk.Nameless())
		return netip.Addr{}, false
	case !client.IsValid():
		// The load balancer's own look, or one it can't name. A look brings nothing, and of the other
		// nobody can tell who writes: an address of nobody's is held like one inside a network.
		client = netip.IPv4Unspecified()
	}
	_ = conn.SetReadDeadline(time.Time{})
	return client, true
}

// saysAWord is whether whoever has just connected says something before the greeting. What was said is
// gone, so there is nobody left to talk to.
func saysAWord(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(firstWordTime))
	n, _ := conn.Read(make([]byte, 1))
	_ = conn.SetReadDeadline(time.Time{})
	return n > 0
}
