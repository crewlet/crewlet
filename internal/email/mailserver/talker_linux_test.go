package mailserver

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// kills ends the one process that there is, as the kernel does where memory runs out.
func kills(t *testing.T) (pid int) {
	t.Helper()
	all := processes()
	if len(all) != 1 {
		t.Fatalf("there are the processes %v, want one", all)
	}
	if err := syscall.Kill(all[0], syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	return all[0]
}

// A DEAD TALK IS REPLACED, by the next mail server that connects. The ones that were in it have
// their connections closed, so they come again. Where it ends again and again each new start waits
// longer, so nobody can keep this machine busy with starts.
func TestADeadTalkIsReplaced(t *testing.T) {
	r := recorder(t)
	s := opened(t, Options{Metrics: r, Folder: t.TempDir()})
	said := logged(t)
	begins := func() (*dialog, <-chan error) {
		d, over := speaks(t.Context(), t, s, here, &porter{})
		if greeting := d.hears(); greeting != "220 "+here+" ESMTP" {
			t.Fatalf("a mail server hears %q", greeting)
		}
		return d, over
	}
	ends := func(d *dialog, over <-chan error) {
		t.Helper()
		var end *walled.EndError
		if err := <-over; !errors.As(err, &end) || end.Reason != walled.Killed {
			t.Errorf("its talk is %v", err)
		}
		if heard := d.hears(); heard != hung {
			t.Errorf("the mail server hears %q", heard)
		}
	}
	one, cut := begins()
	two, gone := begins() // which has no process of its own
	first := kills(t)
	ends(one, cut)
	ends(two, gone)

	one, cut = begins()
	if second := kills(t); second == first {
		t.Error("it is the same process")
	}
	ends(one, cut)
	s.talker.lives.Wait() // so that it is known to have ended
	s.talker.mu.Lock()
	if s.talker.pause.until.IsZero() {
		t.Error("the next one may start at once")
	}
	s.talker.pause.until = time.Now().Add(time.Hour) // as though none of it had passed, however busy this machine is
	s.talker.mu.Unlock()
	d, over := speaks(t.Context(), t, s, here, &porter{})
	if heard := d.hears(); heard != comeAgain || !errors.Is(<-over, errPause) {
		t.Errorf("behind the second end a mail server hears %q", heard)
	}
	if left := processes(); len(left) > 0 {
		t.Errorf("there still are the processes %v", left)
	}
	s.talker.mu.Lock()
	s.talker.pause.until = time.Time{} // as though all of it had
	s.talker.mu.Unlock()
	d, over = begins()
	d.says("QUIT")
	d.leaves()
	if err := <-over; err != nil {
		t.Error(err)
	}
	_ = s.Close()
	if got := counted(r, metrics.EmailWorkerRuns); !slices.Equal(got, []string{"talk killed 2", "talk stopped 1"}) {
		t.Errorf("counted are %q", got)
	}
	// One at once, and at its end how many more there were.
	if lines := said.String(); strings.Count(lines, "level=ERROR msg=email_worker_lost component=email.mailserver job=talk") != 2 || strings.Count(lines, "\n") != 2 {
		t.Errorf("the log says %q", lines)
	}
}

// comeAgain is what a mail server hears where there is no talk.
const comeAgain = "421 4.3.0 This server can take no email at the moment, try again later"

// WHERE THERE IS NO TALK A MAIL SERVER HEARS THAT IT IS TO COME AGAIN, and nothing of what it
// says is looked at.
func TestWhoCannotBeTalkedWith(t *testing.T) {
	closed, stillbornOne, paused := opened(t, Options{}), opened(t, Options{}), opened(t, Options{})
	_ = closed.Close()
	stillbornOne.command = stillbornCommand
	paused.talker.pause.until = time.Now().Add(time.Hour)
	at := netip.MustParseAddr(client)
	named := func(s *Server, name string) *Server { s.name = func() string { return name }; return s }
	const unserved, noName = "level=ERROR msg=email_not_served component=email.mailserver why=", `"email.server_name, `
	for what, c := range map[string]struct {
		s     *Server
		from  netip.Addr
		want  error
		asked int
		line  string // what the log has, and nothing where nobody has to do anything or it says so already
	}{
		"a server without a name":            {opened(t, Options{}), at, nil, 0, unserved + noName},
		"one whose name was taken away":      {named(opened(t, Options{}), ""), at, nil, 0, unserved + noName},
		"one whose name is none":             {named(opened(t, Options{}), "no name"), at, nil, 0, unserved + noName},
		"a client without an address":        {named(opened(t, Options{}), here), netip.Addr{}, nil, 0, unserved + `"the address of who has connected`},
		"a closed server":                    {named(closed, here), at, ErrClosed, 0, ""},
		"one that cannot start a process":    {named(stillbornOne, here), at, errNotStarted, 1, "level=ERROR msg=email_worker_not_started component=email.mailserver job=talk why="},
		"one that has to wait with the next": {named(paused, here), at, errPause, 1, ""},
	} {
		said := logged(t)
		its, mine := connected(t)
		over := make(chan error, 1)
		door := &porter{}
		go func() { over <- c.s.Serve(t.Context(), its, c.from, door) }()
		if heard, err := io.ReadAll(mine); err != nil || string(heard) != comeAgain+"\r\n" {
			t.Errorf("%s: it hears %q, %v", what, heard, err)
		}
		if err := <-over; err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: the engine hears %v", what, err)
		}
		if was := door.was(); len(was) != c.asked {
			t.Errorf("%s: the door is asked %q", what, was)
		}
		c.s.talker.lives.Wait() // behind which the log has it
		if line := said.String(); (line == "") != (c.line == "") || !strings.Contains(line, c.line) || strings.Count(line, "\n") > 1 {
			t.Errorf("%s: the log says %q, want %s", what, line, c.line)
		}
	}
}

// A CONNECTION THAT CANNOT BE HANDED OVER IS IN THE LOG, or nobody would know why no email comes:
// where this side has no descriptor left, say. Here somebody has closed it already.
func TestAConnectionThatIsNotHandedOver(t *testing.T) {
	said := logged(t)
	s := opened(t, Options{})
	its, _ := connected(t)
	_ = its.Close()
	if err := s.serve(t.Context(), its, caller{Client: netip.MustParseAddr(client), Name: here}, &porter{}); err == nil {
		t.Error("it is served")
	}
	if line := said.String(); !strings.Contains(line, `level=ERROR msg=email_not_served component=email.mailserver why="handing the connection to the process that talks: `) ||
		strings.Count(line, "\n") != 1 || len(processes()) != 1 {
		t.Errorf("the log says %q, and there are the processes %v", line, processes())
	}
}

// WHOEVER CONNECTS WHILE THE PROCESS ENDS HAS THE NEXT ONE, and does not have to come again.
func TestWhoeverMeetsADeadProcessHasTheNext(t *testing.T) {
	s := opened(t, Options{Folder: t.TempDir()})
	dead, err := s.speaker(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	kills(t)
	s.talker.lives.Wait()
	// As it is once it has ended and before anybody has taken note of that.
	ending := &speaker{p: dead.p, ready: make(chan struct{}), over: make(chan struct{})}
	s.talker.mu.Lock()
	s.talker.now = ending
	s.talker.mu.Unlock()
	d, over := speaks(t.Context(), t, s, here, &porter{})
	ending.ready <- struct{}{} // so that the talk has this one
	s.talker.mu.Lock()
	s.talker.now = nil
	s.talker.mu.Unlock()
	close(ending.over)
	if heard := d.hears(); heard != "220 "+here+" ESMTP" {
		t.Errorf("the mail server hears %q", heard)
	}
	d.leaves()
	if err := <-over; err != nil {
		t.Errorf("the talk is %v", err)
	}
}

// NOR IS THIS MACHINE KEPT BUSY WITH A PROCESS THAT DOES NOT START, as where its walls do not hold:
// each that fails counts as one that ended, or every stranger who connects would have one more
// started.
func TestAProcessThatDoesNotStartIsWaitedFor(t *testing.T) {
	s := opened(t, Options{})
	s.command = stillbornCommand
	for range 2 {
		if _, over := speaks(t.Context(), t, s, here, &porter{}); !errors.Is(<-over, errNotStarted) {
			t.Error("there is a process")
		}
		s.talker.lives.Wait()
	}
	s.talker.mu.Lock()
	defer s.talker.mu.Unlock()
	if s.talker.pause.until.IsZero() {
		t.Error("the third is started at once")
	}
}

// WHOM THE DOOR TURNS AWAY COSTS THE PROCESS NOTHING. It has room for 256, and a stranger can
// connect as fast as he likes: were each to go there for its no, one address would keep
// everybody else out. So a no comes from a server that has no process at all.
func TestWhomTheDoorTurnsAwayCostsNoProcess(t *testing.T) {
	r := recorder(t)
	s := opened(t, Options{Metrics: r})
	s.command = stillbornCommand
	for _, c := range []struct {
		from, is string // the address as a listener has it, and as the door has it
		no       smtptalk.Answer
		want     string
	}{
		{"::ffff:" + client, client, smtptalk.Answer{Code: 421, Enhanced: "4.7.0", Text: "Too many of you"}, "421 4.7.0 Too many of you"},
		{"fe80::1%eth0", "fe80::1", smtptalk.Answer{Code: 554, Text: "Not from there"}, "554 5.0.0 Not from there"},
		{client, client, smtptalk.Answer{}, "451 4.3.0 No answer just now, try again later"},
	} {
		its, mine := connected(t)
		door := &porter{answers: map[string]smtptalk.Answer{"connect": c.no}}
		if err := s.serve(t.Context(), its, caller{Client: netip.MustParseAddr(c.from), Name: here}, door); err != nil {
			t.Errorf("behind %q the engine hears %v", c.want, err)
		}
		if heard := newDialog(mine).script(t); !slices.Equal(heard, []string{c.want}) || !slices.Equal(door.was(), []string{"connect " + c.is}) {
			t.Errorf("it hears %q, want %q, and the door is asked %q", heard, c.want, door.was())
		}
	}
	if got := counted(r, metrics.EmailWorkerRuns); len(got) > 0 {
		t.Errorf("counted are the processes %q", got)
	}
}

// ONCE A SERVER STOPS EVERY TALK IS TOLD TO COME AGAIN, wherever it is, and one whose email the
// door just took hears that first: whoever is cut off there would bring it twice. Then nothing
// is left of any.
func TestAStopTellsEveryTalkToComeAgain(t *testing.T) {
	const stopping = "421 4.3.2 This server is stopping, try again later"
	r := recorder(t)
	s := opened(t, Options{Metrics: r, Folder: t.TempDir()})
	mail := []string{"EHLO out.example.com", "MAIL FROM:<ada@example.com>", "RCPT TO:<ann@example.org>", "DATA"}
	begins := func(ctx context.Context, door smtptalk.Door, lines ...string) (*dialog, <-chan error) {
		d, over := speaks(ctx, t, s, here, door)
		d.hears()
		for _, line := range lines {
			d.says(line)
		}
		return d, over
	}
	there := make(chan struct{})
	inItsText := func(ctx context.Context) (*dialog, <-chan error, *porter) {
		door := &porter{reads: func(_ context.Context, _ smtptalk.Envelope, message io.Reader) error {
			_, err := message.Read(make([]byte, 1))
			there <- struct{}{}
			if err == nil {
				_, err = io.Copy(io.Discard, message)
			}
			return err
		}}
		d, over := begins(ctx, door, mail...)
		if _, err := io.WriteString(d.conn, "Hello\r\n"); err != nil {
			t.Fatal(err)
		}
		<-there
		return d, over, door
	}
	idle, first := begins(t.Context(), &porter{}, mail[0])
	half, second, door := inItsText(t.Context())
	taken, third := begins(t.Context(), &porter{ponders: func(ctx context.Context, _ *smtptalk.Answer) { there <- struct{}{}; <-ctx.Done() }}, mail...)
	if _, err := io.WriteString(taken.conn, "Hello\r\n.\r\n"); err != nil {
		t.Fatal(err)
	}
	<-there

	// One alone, by its own context, whatever that ended for: its email came no more whole for it.
	ctx, stop := context.WithCancelCause(t.Context())
	alone, fourth, its := inItsText(ctx)
	stop(io.EOF)
	if heard := alone.hears(); heard != stopping {
		t.Errorf("the one that is to end hears %q", heard)
	}
	alone.leaves()
	if err := <-fourth; err != nil || len(its.emails) != 1 || its.emails[0].Whole {
		t.Errorf("the one that is to end is %v, with the emails %+v", err, its.emails)
	}
	if heard := idle.says("NOOP"); heard != "250 2.0.0 OK" {
		t.Errorf("another one hears %q", heard)
	}

	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	for name, c := range map[string]struct {
		d     *dialog
		over  <-chan error
		hears []string
	}{"idle": {idle, first, []string{stopping, hung}}, "in its text": {half, second, []string{stopping, hung}}, "with its text taken": {taken, third, []string{"250 2.0.0 Yes", stopping, hung}}} {
		for _, want := range c.hears {
			if heard := c.d.hears(); heard != want {
				t.Errorf("the one that is %s hears %q, want %q", name, heard, want)
			}
		}
		c.d.leaves()
		if err := <-c.over; err != nil {
			t.Errorf("the one that is %s is %v", name, err)
		}
	}
	if err := <-closed; err != nil || len(door.emails) != 1 || door.emails[0].Whole {
		t.Errorf("it closes with %v, and the one that was in its text is %+v", err, door.emails)
	}
	if left := processes(); len(left) > 0 || !slices.Equal(counted(r, metrics.EmailWorkerRuns), []string{"talk stopped 1"}) {
		t.Errorf("there still are the processes %v, and counted are %q", left, counted(r, metrics.EmailWorkerRuns))
	}
}

// A FULL DISK SAYS LATER BEFORE THE EMAIL IS SENT, so nobody sends 25 MB for nothing, and says
// so in the log, once a minute: whoever runs this machine is the only one who can help it.
func TestAFullDiskSaysLater(t *testing.T) {
	said := logged(t)
	s := opened(t, Options{Folder: t.TempDir()})
	s.texts.free = math.MaxInt64 / 2
	door := &porter{}
	d, over := speaks(t.Context(), t, s, here, door)
	d.hears()
	d.says("EHLO out.example.com")
	for range 2 {
		if heard := d.says("MAIL FROM:<ada@example.com>"); heard != "452 4.3.1 There is no room for another email at the moment, try again later" {
			t.Errorf("the mail server hears %q", heard)
		}
	}
	if was := door.was(); !slices.Equal(was, []string{"connect " + client}) {
		t.Errorf("the door is asked %q", was)
	}
	if lines := said.String(); strings.Count(lines, "level=WARN msg=email_no_room") != 1 || strings.Count(lines, "\n") != 1 || !strings.Contains(lines, s.texts.folder) {
		t.Errorf("the log says %q", lines)
	}
	s.texts.free = 0
	if heard := d.says("MAIL FROM:<ada@example.com>"); heard != "250 2.0.0 Yes" {
		t.Errorf("once there is room it hears %q", heard)
	}
	d.leaves()
	if err := <-over; err != nil {
		t.Error(err)
	}
}

// THE KEY OF THE CERTIFICATE IS THE PROCESS'S OWN: each has another, so it was not handed in. It
// stands for the name that the server answers by, and is one that the oldest mail server can
// go on with.
func TestTheCertificateIsTheProcessesOwn(t *testing.T) {
	s := opened(t, Options{Folder: t.TempDir()})
	encrypted := func(with *tls.Config) (*x509.Certificate, string) {
		t.Helper()
		door := &encryptedAs{}
		d, over := speaks(t.Context(), t, s, here, door)
		d.hears()
		d.says("EHLO out.example.com")
		d.says("STARTTLS")
		how, err := d.encrypts(with)
		if err != nil {
			t.Fatal(err)
		}
		d.says("EHLO out.example.com")
		d.says("MAIL FROM:<ada@example.com>")
		d.leaves()
		if err := <-over; err != nil {
			t.Error(err)
		}
		if want := tls.VersionName(how.Version) + " " + tls.CipherSuiteName(how.CipherSuite); door.how != want {
			t.Errorf("the door hears that it is encrypted with %q, want %q", door.how, want)
		}
		return how.PeerCertificates[0], door.how
	}
	one, how := encrypted(anyKey())
	if !strings.HasPrefix(how, "TLS 1.3 ") {
		t.Errorf("it is encrypted with %q", how)
	}
	itself := x509.NewCertPool()
	itself.AddCert(one)
	// Also for a clock that is behind, and for as long as a process may live.
	for _, off := range []time.Duration{-23 * time.Hour, 0, 5 * 365 * 24 * time.Hour} {
		if _, err := one.Verify(x509.VerifyOptions{DNSName: here, Roots: itself, CurrentTime: time.Now().Add(off)}); err != nil {
			t.Errorf("whoever would check it %s from now hears %v", off, err)
		}
	}
	old := anyKey()
	old.MinVersion, old.MaxVersion, old.CipherSuites = tls.VersionTLS10, tls.VersionTLS10, []uint16{tls.TLS_RSA_WITH_AES_128_CBC_SHA}
	again, how := encrypted(old)
	if !again.Equal(one) || how != "TLS 1.0 TLS_RSA_WITH_AES_128_CBC_SHA" {
		t.Errorf("the next in the same process has another one, or %q", how)
	}
	kills(t)
	s.talker.lives.Wait()
	if other, _ := encrypted(anyKey()); other.PublicKey.(*rsa.PublicKey).Equal(one.PublicKey) {
		t.Error("the next process has the same key")
	}
}

// encryptedAs is a door that writes down how an email comes.
type encryptedAs struct {
	porter
	how string
}

func (d *encryptedAs) Mail(_ context.Context, e smtptalk.Envelope) smtptalk.Answer {
	d.how = e.Encryption
	return smtptalk.Answer{Code: 250}
}

// A DOOR THAT FALLS TAKES NO TALK BUT ITS OWN WITH IT, and leaves nothing that a server which
// closes would wait for.
func TestADoorThatFalls(t *testing.T) {
	s := opened(t, Options{Folder: t.TempDir()})
	beside, over := speaks(t.Context(), t, s, here, &porter{})
	beside.hears()
	its, mine := connected(t)
	fell := make(chan any, 1)
	go func() {
		defer func() { fell <- recover() }()
		_ = s.serve(t.Context(), its, caller{Client: netip.MustParseAddr(client), Name: here}, falling{&porter{}})
	}()
	d := newDialog(mine)
	d.hears()
	for _, line := range []string{"EHLO out.example.com", "MAIL FROM:<ada@example.com>", "RCPT TO:<ann@example.org>", "DATA"} {
		d.says(line)
	}
	_, _ = io.WriteString(d.conn, strings.Repeat("Hello\r\n", 100_000)) // which may be cut off by then
	if why := <-fell; why != "the door fell" {
		t.Errorf("it fell with %v", why)
	}
	if heard := beside.says("NOOP"); heard != "250 2.0.0 OK" {
		t.Errorf("a talk beside it hears %q", heard)
	}
	beside.leaves()
	if err := <-over; err != nil {
		t.Error(err)
	}
}

// falling is a door that falls over an email, once it has begun to read it.
type falling struct{ *porter }

func (falling) Message(_ context.Context, _ smtptalk.Envelope, message io.Reader) smtptalk.Answer {
	_, _ = message.Read(make([]byte, 1))
	panic("the door fell")
}
