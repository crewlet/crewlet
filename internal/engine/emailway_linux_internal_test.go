//go:build linux

package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// realMailServer is a whole node that is a mail server and nothing else, with its own stores, a real
// port and real processes behind their walls. What stands in for the world is what a test can't have:
// the DNS, the other mail servers and the machine's memory. All of it is as email needs it.
type realMailServer struct {
	*Engine
	at atomic.Pointer[net.TCPListener] // its port, as it was opened last
}

// aRealMailServer is one whose emails model checks, in both looks, and whose door is open. Whoever
// connects is the server at mailTwo, unless one of change names a load balancer that has to say so.
func aRealMailServer(t *testing.T, model llm.Provider, change ...func(*Options)) *realMailServer {
	t.Helper()
	config.RunEmailInTests()
	s, o := &realMailServer{}, aWorld(mailOne)
	o.has["TXT client.example"] = []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
	seen, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	company := parseCompany(t, emailDoc)
	company.Providers.Sandbox = &config.SandboxProvider{Fake: true} // A machine without docker can run this, too.
	s.Engine = newSandboxNodeWith(t, company, func(opts *Options) {
		opts.Bootstrap.Node.Roles = []string{string(placement.RoleData), string(placement.RoleMail)}
		opts.Metrics = seen
		for _, of := range change {
			of(opts)
		}
		opts.email = func(e *Engine) {
			e.Company().Checkers = map[string]llm.Provider{"big": model, "other": model}
			world := o.asks(e).email.world
			world.locks = walled.CanLock
			world.client = clientOf
			if len(opts.Bootstrap.Mail.TrustedProxies) == 0 {
				world.client = func(*net.TCPConn) netip.Addr { return mailTwo }
			}
			world.listen = func(ctx context.Context, _ string) (*net.TCPListener, error) {
				socket, err := listenAt(ctx, "127.0.0.1:0")
				if err == nil {
					s.at.Store(socket)
				}
				return socket, err
			}
			if err := e.keepEmailKey(t.Context()); err != nil {
				t.Fatalf("make the key of the company's email: %v", err)
			}
			want, err := e.emailWant(t.Context(), e.Company())
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range mailready.Entries(want) {
				o.enter(EmailEntry{Entry: entry})
			}
		}
	})
	waitFor(t, "every test of the mail server to say yes", func() bool {
		for _, test := range s.emailTests() { // This server's own record is written a moment after its start.
			if emailSays(s.Engine, test.name).Answer != coord.MailYes {
				s.askEmailTest(t.Context(), test)
			}
		}
		return s.emailDoorOpen()
	})
	waitFor(t, "the port", func() bool {
		s.email.entrance.mu.Lock()
		defer s.email.entrance.mu.Unlock()
		return s.email.entrance.at != nil
	})
	return s
}

// isShut is whether nobody can connect.
func (s *realMailServer) isShut() bool {
	raw, err := s.at.Load().SyscallConn()
	return err != nil || raw.Control(func(uintptr) {}) != nil
}

// theLetter is what Ada writes to the agent Maya.
const theLetter = "From: Ada <ada@client.example>\r\nTo: maya@agents.example.com\r\nSubject: The offer\r\n" +
	"Message-ID: <1@client.example>\r\nDate: Mon, 28 Dec 2026 09:00:00 +0000\r\n\r\nIs the offer from last week still good?\r\n"

// brings has Ada's mail server bring the letter, encrypted as the large ones do, and is what it hears of
// it, nil for a yes: a [textproto.Error] of the letter alone, and none of what was said before it. first is
// what a load balancer puts before the talk.
func (s *realMailServer) brings(ctx context.Context, first string) error {
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", s.at.Load().Addr().String())
	if err != nil {
		return err
	}
	if _, err := io.WriteString(conn, first); err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, "mx.agents.example.com")
	if err != nil {
		return errors.New("no greeting: " + err.Error())
	}
	defer func() { _ = c.Close() }()
	for _, step := range []func() error{
		func() error { return c.Hello("mail.client.example") },
		func() error { return c.StartTLS(&tls.Config{InsecureSkipVerify: true}) },
		func() error { return c.Mail("ada@client.example") },
		func() error { return c.Rcpt("maya@agents.example.com") },
	} {
		if err := step(); err != nil {
			return errors.New("before the letter: " + err.Error())
		}
	}
	w, err := c.Data()
	if err != nil {
		return errors.New("before the letter: " + err.Error())
	}
	if _, err := io.WriteString(w, theLetter); err != nil {
		return err
	}
	return w.Close()
}

// AN EMAIL COMES ALL THE WAY IN: from another mail server, over a real socket at this server's port, through
// the processes behind their walls, past the door, the proof and both checks, and into the company's
// log and its files, before the other server hears a yes. All tests of a mail server have said yes
// first, by themselves. Once the node is gone its port is, too.
//
// Mutations, each red: say yes before the book has it; leave the port's worker out of
// Engine.emailWorkers, or a test of the machine out of Engine.emailTests.
func TestAnEmailComesAllTheWayIn(t *testing.T) {
	t.Parallel()
	s := aRealMailServer(t, &promptModel{word: "fine"})
	var asked []string
	for _, test := range s.mailStatus().Tests {
		asked = append(asked, test.Name)
	}
	if want := []string{"builds", "check_model", "check_second_model", "address", "dns", "reverse_name", "out_25", "boxes_25",
		"other_boxes_25", "port", "lock", "memory", "room"}; !slices.Equal(asked, want) {
		t.Fatalf("the door is open, and these said yes: %q, want %q", asked, want)
	}
	if err := s.brings(t.Context(), ""); err != nil {
		t.Fatalf("Ada's server hears %v", err)
	}
	b := emailBook(t, s.Engine)
	listed, _, err := b.List(t.Context(), email.Filter{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("the book has %+v, %v; want the one email", listed, err)
	}
	got := listed[0]
	if got.State != email.StateAccepted || got.Agent != "maya" || got.Subject != "The offer" || got.Party.Address.String() != "ada@client.example" ||
		got.Party.Who != email.WhoOutsider || !got.SPF || got.Out {
		t.Errorf("the book says of it %+v", got)
	}
	body, err := b.Body(t.Context(), got.ID)
	if err != nil || !strings.Contains(body.Text, "Is the offer from last week still good?") {
		t.Errorf("its agent reads %q, %v", body.Text, err)
	}
	file, err := b.Original(t.Context(), got.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if kept, err := io.ReadAll(file); err != nil || !strings.HasSuffix(string(kept), theLetter) {
		t.Errorf("of what was sent the company keeps %q, %v", kept, err)
	}
	counted := map[string]uint64{}
	for _, c := range s.metrics.Read() {
		if c.Name == metrics.EmailConnections || c.Name == metrics.EmailMessages {
			counted[c.Attrs["direction"]+c.Attrs["outcome"]] += c.Total
		}
	}
	if len(counted) != 2 || counted[string(door.Open)] != 1 || counted["in"+string(door.Accepted)] != 1 {
		t.Errorf("one email over one connection is counted as %v", counted)
	}
	s.Stop(context.WithoutCancel(t.Context()))
	if !s.isShut() {
		t.Error("the node is gone, and its port is open")
	}
}

// THROUGH A LOAD BALANCER IT COMES IN AS WELL, and is judged by the address in the PROXY line: the SPF entry of
// Ada's domain lists that one, and not the load balancer's. The talk starts right behind the line, in the
// process that was handed the connection.
//
// Mutations, each red: go by the address that connected; read a byte more than the line.
func TestAnEmailComesInThroughALoadBalancer(t *testing.T) {
	t.Parallel()
	s := aRealMailServer(t, &promptModel{word: "fine"}, func(opts *Options) { opts.Bootstrap.Mail.TrustedProxies = []string{"127.0.0.1"} })
	if err := s.brings(t.Context(), "PROXY TCP4 "+mailTwo.String()+" "+mailOne.String()+" 40000 25\r\n"); err != nil {
		t.Fatalf("Ada's server hears %v", err)
	}
	listed, _, err := emailBook(t, s.Engine).List(t.Context(), email.Filter{})
	if err != nil || len(listed) != 1 || listed[0].State != email.StateAccepted || !listed[0].SPF {
		t.Errorf("the book has %+v, %v; want the one email, proven by SPF", listed, err)
	}
}

// tardyModel finds everything fine, and the letter only once it is let.
type tardyModel struct {
	promptModel
	asked, let chan struct{}
}

func (m *tardyModel) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if strings.Contains(req.Messages[1].Content, "the offer from last week") {
		m.asked <- struct{}{}
		<-m.let
	}
	return m.promptModel.Complete(context.WithoutCancel(ctx), req)
}

// WHOEVER TURNS EMAIL OFF HAS TURNED IT OFF: an email that is just being checked gets no yes any more, also
// where the check itself comes to one a moment later. Its sender hears "later", so nothing is lost,
// and no line of it stands among the emails that an agent has. The port shuts.
//
// Mutations, each red: ask the door's Company.Now only at the connection, or leave the port open when
// its worker ends.
func TestSwitchingOffSaysNoYes(t *testing.T) {
	t.Parallel()
	model := &tardyModel{promptModel: promptModel{word: "fine"}, asked: make(chan struct{}, 2), let: make(chan struct{})}
	s := aRealMailServer(t, model)
	heard := make(chan error, 1)
	go func() { heard <- s.brings(t.Context(), "") }()
	select {
	case <-model.asked:
	case err := <-heard:
		t.Fatalf("no model was asked about the letter, and Ada's server hears %v", err)
	}
	if _, stopped, err := s.backends.Fleet.CreateEmailStop(t.Context(), coord.EmailStop{By: "jane-doe", ByKind: iam.ActorHuman,
		Reason: "a customer complained", At: time.Now()}); err != nil || !stopped {
		t.Fatalf("stop email: %t, %v", stopped, err)
	}
	waitFor(t, "the stop to be heard of", func() bool { return s.emailOn() != nil })
	close(model.let)
	var said *textproto.Error
	if err := <-heard; !errors.As(err, &said) || said.Code < 400 || said.Code > 499 {
		t.Errorf("after the switch Ada's server hears %v, want that it is to come again", err)
	}
	waitFor(t, "the port to shut", s.isShut)
	for id, state := range states(t, emailBook(t, s.Engine), email.Filter{}) {
		if state == email.StateAccepted || id == uuid.Nil {
			t.Errorf("after the switch the book has an email %s that stands %s", id, state)
		}
	}
}
