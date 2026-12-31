//go:build linux

package engine

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"maps"
	"net"
	"net/http/httptest"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailready"
	"github.com/crewlet/crewlet/internal/email/mailserver"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// realMailServer is a whole node that is a mail server, with its own stores, a real port and real
// processes behind their walls. What stands in for the world is what a test can't have: the DNS, the
// other mail servers and the machine's memory. All of it is as email needs it.
type realMailServer struct {
	*Engine
	world *mailWorld
	at    atomic.Pointer[net.TCPListener] // its port, as it was opened last
}

// aRealMailServer is one that does nothing else, whose emails model checks, in both looks, whose door is open and
// whose node writes what comes. Whoever connects is the server at mailTwo, unless one of change names a load balancer
// that has to say so.
func aRealMailServer(t *testing.T, model llm.Provider, change ...func(*Options)) *realMailServer {
	t.Helper()
	return aRealMailServerOf(t, emailDoc, model, change...)
}

// aRealMailServerOf is one of the company doc writes, booted with what change makes of its options.
func aRealMailServerOf(t *testing.T, doc string, model llm.Provider, change ...func(*Options)) *realMailServer {
	t.Helper()
	config.RunEmailInTests()
	o := aWorld(mailOne)
	s := &realMailServer{world: o}
	o.has["TXT client.example"] = []string{"v=spf1 ip4:" + mailTwo.String() + " -all"}
	seen, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	company := parseCompany(t, doc)
	company.Providers.Sandbox = &config.SandboxProvider{Fake: true} // A machine without docker can run this, too.
	s.Engine = newSandboxNodeWith(t, company, func(opts *Options) {
		opts.Bootstrap.Node.Roles = []string{string(placement.RoleData), string(placement.RoleMail)}
		opts.Metrics = seen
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
		for _, of := range change {
			of(opts)
		}
	})
	waitFor(t, "every test of the mail server to say yes", func() bool {
		s.asksAgain()
		return s.emailDoorOpen()
	})
	waitFor(t, "the port", func() bool {
		s.email.entrance.mu.Lock()
		defer s.email.entrance.mu.Unlock()
		return s.email.entrance.at != nil
	})
	waitUntil(t, emailsWithin, "the node to write emails", func() bool { return s.core.Load().log.lostEmail.refusal() == nil })
	return s
}

// asksAgain has the server ask each test that hasn't said yes again now, not in a minute: what some
// look at, such as its own record, is written a moment after its start.
//
// ITS OWN WORKERS ASK, never the test beside them: what a test keeps between two answers has no lock,
// since one worker alone asks it.
func (s *realMailServer) asksAgain() {
	s.email.server.mu.Lock()
	maps.DeleteFunc(s.email.server.found, func(_ string, got emailFound) bool { return got.Answer != coord.MailYes })
	s.email.server.mu.Unlock()
	s.kickEmail()
}

// isShut is whether nobody can connect.
func (s *realMailServer) isShut() bool {
	raw, err := s.at.Load().SyscallConn()
	return err != nil || raw.Control(func(uintptr) {}) != nil
}

// theLetter is what Ada writes to the agent Maya, now.
var theLetter = "From: Ada <ada@client.example>\r\nTo: maya@agents.example.com\r\nSubject: The offer\r\n" +
	"Message-ID: <1@client.example>\r\nDate: " + time.Now().Format(time.RFC1123Z) + "\r\n\r\nIs the offer from last week still good?\r\n"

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
// first, by themselves. The line that the server puts on top of the letter has its own name, and not the
// mail domain. Once the node is gone its port is, too.
//
// Mutations, each red: say yes before the book has it; leave the port's worker out of
// Engine.emailWorkers, or a test of the machine out of Engine.emailTests; have the server answer by
// another name in Engine.emailProcessOptions.
func TestAnEmailComesAllTheWayIn(t *testing.T) {
	t.Parallel()
	s := aRealMailServer(t, &promptModel{word: "fine"})
	var asked []string
	for _, test := range s.mailStatus().Tests {
		asked = append(asked, test.Name)
	}
	if want := []string{"builds", "settings", "check_model", "check_second_model", "dns_answers", "address", "dns", "reverse_name",
		"out_25", "boxes_25", "other_boxes_25", "port", "lock", "memory", "room"}; !slices.Equal(asked, want) {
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
	kept, err := io.ReadAll(file)
	if top, whole := strings.CutSuffix(string(kept), theLetter); err != nil || !whole || !strings.Contains(top, "\r\n\tby mx.agents.example.com with ") {
		t.Errorf("of what was sent the company keeps %q, %v", kept, err)
	}
	counted := map[string]uint64{}
	for _, c := range s.metrics.Read() {
		if c.Name == metrics.EmailConnections || c.Name == metrics.EmailMessages {
			counted[c.Attrs["outcome"]] += c.Total
		}
	}
	if len(counted) != 2 || counted[string(door.Open)] != 1 || counted[string(door.Accepted)] != 1 {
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

// halfway has Ada's server bring the letter, and comes back once a model is asked about it: heard is what it
// hears in the end, once model answers.
func (s *realMailServer) halfway(t *testing.T, model *tardyModel) (heard <-chan error) {
	t.Helper()
	hears := make(chan error, 1)
	go func() { hears <- s.brings(t.Context(), "") }()
	select {
	case <-model.asked:
	case err := <-hears:
		t.Fatalf("no model was asked about the letter, and Ada's server hears %v", err)
	}
	return hears
}

// isToComeAgain is whether that is what err says to the other mail server.
func isToComeAgain(err error) bool {
	var said *textproto.Error
	return errors.As(err, &said) && said.Code >= 400 && said.Code <= 499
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
	heard := s.halfway(t, model)
	if _, stopped, err := s.backends.Fleet.CreateEmailStop(t.Context(), coord.EmailStop{By: "jane-doe", ByKind: iam.ActorHuman,
		Reason: "a customer complained", At: time.Now()}); err != nil || !stopped {
		t.Fatalf("stop email: %t, %v", stopped, err)
	}
	waitFor(t, "the stop to be heard of", func() bool { return s.emailOn() != nil })
	close(model.let)
	if err := <-heard; !isToComeAgain(err) {
		t.Errorf("after the switch Ada's server hears %v, want that it is to come again", err)
	}
	waitFor(t, "the port to shut", s.isShut)
	for id, state := range states(t, emailBook(t, s.Engine), email.Filter{}) {
		if state == email.StateAccepted || id == uuid.Nil {
			t.Errorf("after the switch the book has an email %s that stands %s", id, state)
		}
	}
}

// hearsOneEmail is the relay's side of one email at l, whoever logs in and whatever it is, and what it
// heard.
func hearsOneEmail(l net.Listener) string {
	conn, err := l.Accept()
	if err != nil {
		return err.Error()
	}
	defer func() { _ = conn.Close() }()
	var heard strings.Builder
	in, letter, answer := bufio.NewReader(conn), false, "220 hello\r\n"
	for {
		if _, err := io.WriteString(conn, answer); err != nil {
			return heard.String()
		}
		line, err := in.ReadString('\n')
		if heard.WriteString(line); err != nil {
			return heard.String()
		}
		switch word := strings.TrimSpace(line); {
		case letter && word != ".":
			answer = ""
		case word == "DATA":
			letter, answer = true, "354 go on\r\n"
		case strings.HasPrefix(word, "EHLO "):
			answer = "250-example.com\r\n250 AUTH PLAIN\r\n"
		case strings.HasPrefix(word, "AUTH "):
			answer = "235 welcome\r\n"
		default:
			letter, answer = false, "250 fine\r\n"
		}
	}
}

// AN EMAIL GOES ALL THE WAY TO THE RELAY by what a server makes for itself: its own way there, and a
// process behind its walls that speaks with the relay in this server's name.
//
// Mutations, each red: make the relay without this server's processes, or without its way outside.
func TestAnEmailGoesAllTheWayToTheRelay(t *testing.T) {
	t.Parallel()
	certified := httptest.NewTLSServer(nil) // with a certificate that is good for example.com
	defer certified.Close()
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certified.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	heard, asked := make(chan string, 1), ""
	go func() { heard <- hearsOneEmail(l) }()

	e := aWorld(mailOne).asks(emailNode(coordmem.NewFleet(), "node-a", emailCompany(t, relayedDoc)))
	t.Cleanup(e.closeEmailProcesses)
	e.email.world.relay = func(ctx context.Context, address string) (net.Conn, error) {
		asked = address
		return new(net.Dialer).DialContext(ctx, "tcp", l.Addr().String())
	}
	knowsPassword(e, "correct horse")
	hasEmail(e, func(m *config.Email) { m.Relay.Host, m.Relay.Port = "example.com", 465 })
	a, _ := e.relayAccount(e.Company())
	a.Roots = x509.NewCertPool()
	a.Roots.AddCert(certified.Certificate())
	from, err := mailtext.ParseAddress("maya@agents.example.com")
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.emailRelay().Try(t.Context(), a, smtptalk.Delivery{Name: "mx.agents.example.com", From: from, To: from}, []byte(theLetter),
		func(context.Context) error { return nil })
	if err != nil || got.Outcome != smtptalk.Delivered || asked != "example.com:465" {
		t.Fatalf("at %q the email comes to %+v, %v", asked, got, err)
	}
	if said := <-heard; strings.Count(said, "EHLO mx.agents.example.com\r\n") != 1 || !strings.Contains(said, "\r\nDATA\r\n"+theLetter+".\r\n") {
		t.Errorf("the relay heard %q", said)
	}
}

// WHOEVER IS IN AS THE NODE STOPS HEARS "LATER", and not a connection that is gone, after which his server
// doesn't know whether the email was taken. Then the port shuts.
//
// Mutation: leave Engine.stopEmail out of Engine.Stop.
func TestAStoppingNodeSaysLaterToWhoeverIsIn(t *testing.T) {
	t.Parallel()
	model := &tardyModel{promptModel: promptModel{word: "fine"}, asked: make(chan struct{}, 2), let: make(chan struct{})}
	s := aRealMailServer(t, model)
	heard, gone := s.halfway(t, model), make(chan struct{})
	go func() { defer close(gone); s.Stop(context.WithoutCancel(t.Context())) }()
	waitFor(t, "the node to go down", s.ShuttingDown)
	close(model.let)
	if err := <-heard; !isToComeAgain(err) {
		t.Errorf("as the node stops Ada's server hears %v, want that it is to come again", err)
	}
	<-gone
	if !s.isShut() {
		t.Error("the node is gone, and its port is open")
	}
}

// A PLACE AT THE DOOR COMES BACK WITH THE CONNECTION THAT HAD IT: ten are all that one network has, so eleven
// that come one after the other from the same server would else be one too many.
//
// Mutation: leave Talk.End out of Engine.talkOfEmail.
func TestAPlaceAtTheDoorComesBack(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds")
	r.mu.Lock()
	r.from = mailTwo
	r.mu.Unlock()
	port, _ := r.last()
	for range 11 {
		c, err := smtp.Dial(port.Addr().String())
		if err != nil {
			t.Fatalf("no greeting: %v", err)
		}
		if err := errors.Join(c.Hello("mail.client.example"), c.Mail("ada@client.example"), c.Quit()); err != nil {
			t.Errorf("Ada's server hears %v", err)
		}
	}
	if got := r.counted(); got[door.Open] != 11 || got[door.NetworkBusy] != 0 {
		t.Errorf("eleven connections one after the other are counted as %v", got)
	}
}

// WHOEVER SAYS NOTHING WHILE OTHERS FIND NO ROOM IS TOLD GOODBYE over the connection that he has, once the door
// wants that: here as he takes the last one that strangers can have.
//
// Mutations, each red: tell the door nothing of how a talk ends; let the talk go on under what the port has.
func TestASilentTalkEndsWhileOthersFindNoRoom(t *testing.T) {
	t.Parallel()
	r := newPortRig(t, "builds")
	r.mu.Lock()
	r.from = mailTwo
	r.mu.Unlock()
	entrance := &r.e.email.entrance
	entrance.mu.Lock()
	at := entrance.at.door
	entrance.mu.Unlock()
	for i := range 179 {
		talk := at.Talk()
		t.Cleanup(talk.End)
		if said := talk.Connect(t.Context(), netip.AddrFrom4([4]byte{94, 1, byte(i / 10), byte(i % 10)})); said.Code != 250 {
			t.Fatalf("premise: stranger %d hears %d %s", i, said.Code, said.Text)
		}
	}
	port, _ := r.last()
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", port.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(time.Minute)) // so that silence fails the case and doesn't hang it
	said, err := io.ReadAll(conn)
	if lines := strings.SplitAfter(string(said), "\n"); err != nil || len(lines) != 3 ||
		!strings.HasPrefix(lines[0], "220 ") || !strings.HasPrefix(lines[1], "421 4.3.2 ") {
		t.Errorf("one who says nothing at a full port hears %q, and then %v", said, err)
	}
}

// NO ROOM FOR AN EMAIL IS SAID AND SHUTS NOTHING, since each that doesn't fit hears "later" by itself: on this
// server's disk, and among the company's files, of which the emails have a share. What can't be read is
// no answer.
//
// Mutations, each red: leave out the disk or the files; let the files take a byte more than they may; take
// what can't be read for a yes or a no; have the no of `room` shut the door.
func TestNoRoomForAnEmailIsSaidAndShutsNothing(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, parseCompany(t, emailSettingsDoc(9)), func(*Options) {})
	takenEmail(t, emailBook(t, e), emailToSWE(t, 1), email.StateAccepted)
	rows, err := e.emailRows()
	if err != nil {
		t.Fatal(err)
	}
	taken, err := rows.Space(t.Context())
	size := taken.Used[book.ShareAll]
	if err != nil || size == 0 {
		t.Fatalf("the premise: one email takes %d bytes, %v", size, err)
	}
	files := func(may int64) func() { return func() { may *= emailShare; holdStorageTo(t, e, &may) } }
	disk := func(folder string) func() {
		return func() {
			e.email.port.mu.Lock()
			defer e.email.port.mu.Unlock()
			e.email.port.processes = mailserver.New(mailserver.Options{Folder: folder})
		}
	}
	noFolder := filepath.Join(t.TempDir(), "a file")
	if err := os.WriteFile(noFolder, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	room := testsCalled(t, e, "room")[0]
	e.judgeEmailDoor(t.Context(), func(*emailServer) coord.MailState { return coord.MailOpen })
	for _, tc := range []struct {
		what   string
		is     func()
		answer coord.MailAnswer
		says   string
	}{
		{"room for a byte more", files(size + 1), coord.MailYes, "There is room"},
		{"files that take all they may", files(size), coord.MailNo, "take all of the"},
		{"files with room again", files(size + 1), coord.MailYes, "There is room"},
		{"a disk without room", disk("/proc"), coord.MailNo, "disk has no room"}, // which has none for anybody
		{"a disk that can't be read", disk(filepath.Join(noFolder, "in it")), coord.MailCantTell, "can't be read"},
	} {
		tc.is()
		e.askEmailTest(t.Context(), room)
		if got := emailSays(e, "room"); got.Answer != tc.answer || !strings.Contains(got.Said, tc.says) || !e.emailDoorOpen() {
			t.Errorf("%s: the server says %+v, and its door is open %v", tc.what, got, e.emailDoorOpen())
		}
	}
	disk(t.TempDir())()
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if got := e.testEmailRoom(gone); got.Answer != coord.MailCantTell || !strings.Contains(got.Said, "can't be read") {
		t.Errorf("a book that can't be read: the server says %+v", got)
	}
}
