package engine

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// proxyRig is a port that a load balancer brings connections to, and what the door counted there.
type proxyRig struct {
	*testing.T
	e       *Engine
	l       *emailListener
	socket  *net.TCPListener
	counted []door.Outcome
}

// newProxyRig is one on this machine, whose settings name trusted. at is the address that whoever
// connects has.
func newProxyRig(t *testing.T, at netip.Addr, trusted ...string) *proxyRig {
	t.Helper()
	r := &proxyRig{T: t, e: emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))}
	r.e.boot.Mail.TrustedProxies = trusted
	meets(r.e, func(w *emailWorld) { w.client = func(*net.TCPConn) netip.Addr { return at } })
	socket, err := listenAt(t.Context(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	r.socket = socket
	r.l = &emailListener{door: door.New(door.Options{
		// NONE OF THESE IS ASKED ANYTHING before it is known who has come.
		Mail: struct{ door.Mail }{}, Checks: struct{ door.Checks }{}, Company: struct{ door.Company }{}, Book: struct{ door.Book }{},
		Broken: func(error) bool { return false }, Domain: func() string { return "agents.example.com" },
		Contact: func() string { return "https://example.com/contact" }, Count: func(o door.Outcome) { r.counted = append(r.counted, o) },
	})}
	return r
}

// brings is what the server makes of a connection over which said comes first, and what whoever
// said it hears then. A said of nothing leaves without a word.
func (r *proxyRig) brings(said string) (client netip.Addr, stays bool, rest, hears string) {
	r.Helper()
	other, err := new(net.Dialer).DialContext(r.Context(), "tcp", r.socket.Addr().String())
	if err != nil {
		r.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	conn, err := r.socket.AcceptTCP()
	if err != nil {
		r.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(other, said); err != nil {
		r.Fatal(err)
	}
	if err := other.(*net.TCPConn).CloseWrite(); err != nil { //nolint:errcheck,forcetypeassert // what net has for "tcp"
		r.Fatal(err)
	}
	talk := r.l.door.Talk()
	defer talk.End()
	if client, stays = r.e.clientOfEmail(r.Context(), r.l, conn, talk); stays {
		unread, err := io.ReadAll(conn)
		if err != nil {
			r.Fatal(err)
		}
		return client, stays, string(unread), ""
	}
	_ = conn.Close()                                   // as its caller does
	hears, _ = bufio.NewReader(other).ReadString('\n') // nothing, where nobody was told anything
	return client, stays, "", strings.TrimSpace(hears)
}

// ONLY A LOAD BALANCER THAT THE SETTINGS NAME SAYS WHO BRINGS AN EMAIL. From the internet whoever says
// so is taken at his own address, and what he said is no more than the first words of a talk, which
// doesn't begin like that. Behind one that is named the address is the one in its line, also where that
// is inside a network, and nothing behind the line is lost. Where the line names nobody, nobody
// can tell who writes.
//
// Mutations, each red: believe everybody, whoever is inside a network, or the first of the list
// alone; read more than the line; take a line that names nobody for the load balancer's own email.
func TestOnlyATrustedProxyNamesTheClient(t *testing.T) {
	t.Parallel()
	const line, hello = "PROXY TCP4 93.184.216.34 198.51.100.7 40000 25\r\n", "EHLO mail.client.example\r\n"
	binary := "\r\n\r\n\x00\r\nQUIT\n\x21\x11\x00\x0c\x5d\xb8\xd8\x22\xc6\x33\x64\x07\x9c\x40\x00\x19"
	writer, balancer, nobody := netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5"), netip.IPv4Unspecified()
	for name, tc := range map[string]struct {
		at      netip.Addr
		trusted []string
		said    string
		client  netip.Addr
		rest    string
	}{
		"a stranger who says so":              {mailTwo, nil, line + hello, mailTwo, line + hello},
		"a stranger beside a load balancer":   {mailTwo, []string{"10.0.0.0/8"}, line + hello, mailTwo, line + hello},
		"the load balancer":                   {balancer, []string{"192.0.2.1", "10.0.0.0/8"}, line + hello, writer, hello},
		"in the second version":               {balancer, []string{"10.0.0.5"}, binary + hello, writer, hello},
		"one on the internet":                 {mailTwo, []string{mailTwo.String()}, line, writer, ""},
		"somebody inside a network behind it": {balancer, []string{"10.0.0.5"}, strings.Replace(line, "93.184.216.34", "10.0.0.9", 1), netip.MustParseAddr("10.0.0.9"), ""},
		"somebody whom it can't name":         {balancer, []string{"10.0.0.5"}, "PROXY UNKNOWN\r\n" + hello, nobody, hello},
		"its own look at the server":          {balancer, []string{"10.0.0.5"}, "\r\n\r\n\x00\r\nQUIT\n\x20\x00\x00\x00", nobody, ""},
		"whoever comes from inside a network": {balancer, nil, "", balancer, ""},
	} {
		r := newProxyRig(t, tc.at, tc.trusted...)
		client, stays, rest, _ := r.brings(tc.said)
		if !stays || client != tc.client || rest != tc.rest {
			t.Errorf("%s: the client is %v (there is one: %v), and this is left to read: %q; want %v and %q", name, client, stays, rest, tc.client, tc.rest)
		}
		if len(r.counted) != 0 {
			t.Errorf("%s: before anybody has talked %v is counted", name, r.counted)
		}
	}
}

// WHERE NOBODY CAN SAY WHO COMES, NO TALK BEGINS and whoever it is hears to come again: where a load
// balancer of the settings doesn't say whom it brings, and where one says it that nobody named, since all
// email would stay out for a setting that nobody hears of. A load balancer that only looks whether
// the port is open leaves nothing behind.
//
// Mutations, each red: go on with the load balancer's own address, or count its look.
func TestAProxyThatNamesNobodyBringsNoEmail(t *testing.T) {
	t.Parallel()
	balancer := netip.MustParseAddr("10.0.0.5")
	const line = "PROXY TCP4 93.184.216.34 198.51.100.7 40000 25\r\n"
	for name, tc := range map[string]struct {
		trusted []string
		said    string
		counted []door.Outcome
		hears   string
	}{
		"it says something else":     {[]string{"10.0.0.5"}, "EHLO mail.client.example\r\n", []door.Outcome{door.NoProxyLine}, "421 4.7.0 This connection doesn't say"},
		"half of its line":           {[]string{"10.0.0.5"}, line[:30], []door.Outcome{door.NoProxyLine}, "421 4.7.0 This connection doesn't say"},
		"it only looks":              {[]string{"10.0.0.5"}, "", nil, ""},
		"nobody named it":            {nil, line, []door.Outcome{door.PrivateClient}, "421 4.7.0 This connection comes from inside a network"},
		"the settings name another":  {[]string{"10.0.0.6"}, line, []door.Outcome{door.PrivateClient}, "421 4.7.0 This connection comes from inside a network"},
		"somebody else speaks first": {nil, "EHLO printer\r\n", []door.Outcome{door.PrivateClient}, "421 4.7.0 This connection comes from inside a network"},
	} {
		r := newProxyRig(t, balancer, tc.trusted...)
		_, stays, _, hears := r.brings(tc.said)
		if stays || !slices.Equal(r.counted, tc.counted) || !strings.HasPrefix(hears, tc.hears) || tc.hears == "" && hears != "" {
			t.Errorf("%s: there is somebody to talk to: %v, it is counted as %v, and whoever it is hears %q", name, stays, r.counted, hears)
		}
	}
}

// A LINE THAT DOESN'T COME IS WAITED FOR NO LONGER THAN EMAIL IS ON, and not at all by a server that is
// leaving: whoever comes then hears that at once. And for no more than so many at a time.
//
// Mutations, each red: wait for the line in a drain; wait on when email goes off; wait for all.
func TestNobodyWaitsForALineForLong(t *testing.T) {
	t.Parallel()
	balancer := netip.MustParseAddr("10.0.0.5")
	opened := func(r *proxyRig) (ours *net.TCPConn, theirs net.Conn) {
		t.Helper()
		theirs, err := new(net.Dialer).DialContext(t.Context(), "tcp", r.socket.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = theirs.Close() })
		if ours, err = r.socket.AcceptTCP(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ours.Close() })
		return ours, theirs
	}
	t.Run("email goes off", func(t *testing.T) {
		t.Parallel()
		r := newProxyRig(t, balancer, "10.0.0.5")
		conn, _ := opened(r)
		ctx, off := context.WithCancel(t.Context())
		defer off()
		over := make(chan struct{})
		var client netip.Addr
		var stays bool
		go func() {
			defer close(over)
			client, stays = r.e.clientOfEmail(ctx, r.l, conn, r.l.door.Talk())
		}()
		waitFor(t, "the line to be waited for", func() bool { return r.l.lines.Load() == 1 })
		off()
		<-over
		if client != balancer || !stays || len(r.counted) != 0 {
			t.Errorf("the client is %v (there is one: %v), counted as %v", client, stays, r.counted)
		}
	})
	t.Run("the server leaves", func(t *testing.T) {
		t.Parallel()
		r := newProxyRig(t, balancer, "10.0.0.5")
		r.l.leaving = true
		conn, _ := opened(r)
		if client, stays := r.e.clientOfEmail(t.Context(), r.l, conn, r.l.door.Talk()); client != balancer || !stays || len(r.counted) != 0 {
			t.Errorf("the client is %v (there is one: %v), counted as %v", client, stays, r.counted)
		}
	})
	t.Run("too many wait", func(t *testing.T) {
		t.Parallel()
		r := newProxyRig(t, balancer, "10.0.0.5")
		r.l.lines.Store(mostProxyLines)
		// ONE WHOSE LINE IS THERE ALREADY is turned away too, so nobody has looked for it.
		conn, theirs := opened(r)
		if _, err := io.WriteString(theirs, "PROXY TCP4 93.184.216.34 198.51.100.7 40000 25\r\n"); err != nil {
			t.Fatal(err)
		}
		if _, stays := r.e.clientOfEmail(t.Context(), r.l, conn, r.l.door.Talk()); stays {
			t.Error("the line of one more is read")
		}
		r.counted = nil
		conn, theirs = opened(r)
		if _, stays := r.e.clientOfEmail(t.Context(), r.l, conn, r.l.door.Talk()); stays || !slices.Equal(r.counted, []door.Outcome{door.NoProxyLine}) {
			t.Errorf("one more is waited for: %v, counted as %v", stays, r.counted)
		}
		if heard, err := io.ReadAll(theirs); err != nil || !strings.HasPrefix(string(heard), "421 ") {
			t.Errorf("whoever is behind it hears %q, %v", heard, err)
		}
		if got := r.l.lines.Load(); got != mostProxyLines {
			t.Errorf("then %d are waited for", got)
		}
	})
}

// WHOEVER ONLY LOOKS WHETHER THE PORT IS OPEN COUNTS FOR NOTHING, however often: a load balancer does so
// every few seconds, mostly from an address inside the network. It is told to nobody, and it shows
// nobody that this server sees who comes. Somebody behind such an address who wants to bring an email
// is told of, as everybody's email would stay out like his.
//
// Mutations, each red: take a look for somebody hidden, or for somebody from the internet.
func TestAHealthCheckCountsForNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := readyEmailNode(t, coordmem.NewFleet(), "node-a", emailCompany(t, emailDoc))
		e.email.server.state = coord.MailOpen
		e.email.entrance.at = &emailListener{} // open, so that its test tries no port
		var err error
		if e.metrics, err = metrics.New(); err != nil {
			t.Fatal(err)
		}
		for range 1000 {
			e.countEmailAtDoor(door.Silent)
		}
		if got := doorReading(t, e); got.EmailHidden != 0 || got.EmailHiddenFor != 0 {
			t.Errorf("after a thousand looks an operator is told of %d for %v", got.EmailHidden, got.EmailHiddenFor)
		}
		e.countEmailAtDoor(door.PrivateClient)
		e.countEmailAtDoor(door.Silent)
		if got := doorReading(t, e); got.EmailHidden != 1 {
			t.Errorf("of one who wanted to bring an email, and a look behind him, an operator is told of %d", got.EmailHidden)
		}
	})
}

// saysAWord takes what it hears for a word, and silence for none.
func TestALoadBalancerNobodyNamedIsHeard(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]bool{"": false, "P": true} {
		ours, theirs := net.Pipe()
		go func() { _, _ = io.WriteString(theirs, said) }()
		if got := saysAWord(ours); got != want {
			t.Errorf("one who says %q says something: %v", said, got)
		}
		_ = ours.SetReadDeadline(time.Now().Add(-time.Second))
		if _, err := ours.Read(make([]byte, 1)); err == nil || !os.IsTimeout(err) {
			t.Errorf("the connection is broken: %v", err)
		}
		_, _ = ours.Close(), theirs.Close()
	}
}
