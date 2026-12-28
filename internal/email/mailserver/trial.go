package mailserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/emersion/go-msgauth/dkim"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// Try shows that this machine can take, open and send email: one that is built in goes through
// all four jobs, over a connection that this machine has with itself, and has to come out as it
// was written, encrypted on its way, proven, and with its hidden line marked. It asks nobody.
//
// THE TRIES OF THE WALLS SHOW THAT NOTHING GETS OUT, AND ONLY THIS THAT THE WORK GETS DONE: a
// kernel or a release of Go that wants one more call would else show with somebody's email.
// The processes are new, so the walls were tried anew too (internal/walled).
//
// NOBODY CAN HAVE IT FAIL BY SENDING MUCH, since whoever could would shut this server to everybody
// else. It has processes of its own, waits for no other email, and is none of those that share
// what emails may take of the disk. The metrics do not count it.
//
// The error is [walled.ErrNotHeld] where something got past a wall, [walled.ErrNoLock] on a
// machine that has none, and [ErrNoRoom] where its disk is full.
func (s *Server) Try(ctx context.Context) error { return s.try(ctx, builtIn()) }

// trialTime is how long one may take: about a hundred times what forty of them did on a server
// that others kept busy, which was 0.3 to 0.7 seconds.
const trialTime = time.Minute

// trial is an email of Crewlet's to itself, and all that there is to know of it.
type trial struct {
	client               netip.Addr // where it is said to come from
	helo, name, from, to string
	letter               string // without its signature
	records              table  // the DNS, without the key of that
	copy                 string // what stands in it (internal/email/mailread)
}

// builtIn is the trial of every server. Its names are ones that nobody can have (RFC 2606), and
// its client is an address on the internet, since no other proves anything. Nobody is asked or
// called there.
//
// It has in it what gets lost where something goes wrong: a line that begins with a dot, a sign
// that is not ASCII, and a line that a person would not see.
func builtIn() trial {
	return trial{
		client: netip.AddrFrom4([4]byte{93, 184, 215, 14}),
		helo:   "out.trial.example.com",
		name:   "mx.trial.example.org",
		from:   "ada@trial.example.com",
		to:     "maya@trial.example.org",
		letter: "From: Ada <ada@trial.example.com>\r\nTo: maya@trial.example.org\r\nSubject: A trial\r\n" +
			"Date: Sun, 27 Dec 2026 12:00:00 +0000\r\nMessage-ID: <1@trial.example.com>\r\nMIME-Version: 1.0\r\n" +
			"Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" +
			"<p>This is shown: =E2=82=AC 5\r\n.50</p>\r\n<p style=3D\"display:none\">This is hidden</p>\r\n",
		records: table{"trial.example.com.": "v=spf1 ip4:93.184.215.14 -all"},
		copy:    "⟦subject⟧ A trial\n\n⟦text⟧\nThis is shown: € 5 .50\n\n⟦hidden, not shown: This is hidden⟧",
	}
}

// signed is the letter with a signature on top, and the DNS with the key of that, which is made
// for it alone.
func (t trial) signed() (string, table, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	var letter bytes.Buffer
	err = dkim.Sign(&letter, strings.NewReader(t.letter), &dkim.SignOptions{Domain: "trial.example.com", Selector: "s", Signer: private,
		HeaderKeys: []string{"From", "To", "Subject", "Date", "Message-ID", "MIME-Version", "Content-Type", "Content-Transfer-Encoding"}})
	if err != nil {
		return "", nil, err
	}
	records := table{"s._domainkey.trial.example.com.": "v=DKIM1; k=ed25519; p=" + base64.StdEncoding.EncodeToString(public)}
	for name, record := range t.records {
		records[name] = record
	}
	return letter.String(), records, nil
}

func (s *Server) try(ctx context.Context, t trial) error {
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		return err
	}
	defer leave()
	ctx, stop := context.WithTimeout(ctx, trialTime)
	defer stop()
	letter, records, err := t.signed()
	if err != nil {
		return fmt.Errorf("mailserver: writing the trial: %w", err)
	}
	its := New(Options{Names: records, Folder: s.texts.folder})
	its.command, its.limits, its.texts.free = s.command, s.limits, s.texts.free
	defer func() { _ = its.Close() }()
	came := &trialDoor{s: its}
	defer func() { _ = came.text.Close() }()
	if err = its.carry(ctx, t, letter, came); err != nil {
		return fmt.Errorf("mailserver: carrying the trial: %w", err)
	}
	proof, err := its.Prove(ctx, mailproof.Envelope{Client: came.Client, Helo: came.Helo, From: came.From}, came.text)
	if err != nil {
		return fmt.Errorf("mailserver: proving the trial: %w", err)
	}
	if proof.Proven != mailproof.Yes || proof.Both != mailproof.Yes || proof.Writer.String() != t.from {
		return errors.New("mailserver: the trial is not proven, though its proofs are good: it was changed on its way, or its proof is wrong")
	}
	said, err := its.Read(ctx, came.text)
	if err != nil {
		return fmt.Errorf("mailserver: reading the trial: %w", err)
	}
	if said.Text != t.copy {
		return errors.New("mailserver: the trial says something else than was written")
	}
	return nil
}

// carry has a letter delivered to this very server, by door.
func (s *Server) carry(ctx context.Context, t trial, letter string, door *trialDoor) error {
	from, wrong := mailtext.ParseAddress(t.from)
	to, bad := mailtext.ParseAddress(t.to)
	// Without a place for it the other half would hear so, and not why.
	if err := errors.Join(wrong, bad, s.texts.room(email.NetworkOf(t.client))); err != nil {
		return err
	}
	out, in, err := loopback(ctx)
	if err != nil {
		return fmt.Errorf("connecting this machine with itself: %w", err)
	}
	served := make(chan error, 1)
	go func() { served <- s.serve(ctx, in, caller{Client: t.client, Name: t.name}, door) }()
	became, err := s.Deliver(ctx, out, smtptalk.Delivery{Name: t.helo, From: from, To: to, Message: strings.NewReader(letter)})
	cut := <-served // behind which the door is asked nothing more
	if err = errors.Join(err, cut, door.err); err == nil && (became.Outcome != smtptalk.Delivered || !became.Encrypted || door.text == nil) {
		err = fmt.Errorf("it was to be delivered, and encrypted (%t), and is %s at the step %s with the code %d", became.Encrypted, became.Outcome, became.Step, became.Code)
	}
	return err
}

// trialDoor takes the one email of a trial.
type trialDoor struct {
	s *Server
	smtptalk.Envelope
	text *os.File
	err  error // why it could not be kept
}

func (*trialDoor) Connect(context.Context, netip.Addr) smtptalk.Answer     { return takes }
func (*trialDoor) Mail(context.Context, smtptalk.Envelope) smtptalk.Answer { return takes }
func (*trialDoor) Rcpt(context.Context, mailtext.Address) smtptalk.Answer  { return takes }
func (*trialDoor) Unheard(context.Context)                                 {}

func (d *trialDoor) Message(ctx context.Context, e smtptalk.Envelope, message io.Reader) smtptalk.Answer {
	d.Envelope = e
	if d.text, d.err = d.s.Keep(ctx, e.Client, message); d.err != nil {
		return smtptalk.Answer{}
	}
	return takes
}

// loopback is the two ends of a connection that this machine has with itself.
func loopback(ctx context.Context) (out, in *net.TCPConn, err error) {
	l, err := new(net.ListenConfig).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = l.Close() }()
	c, err := new(net.Dialer).DialContext(ctx, "tcp4", l.Addr().String())
	if err != nil {
		return nil, nil, err
	}
	for {
		came, err := l.Accept() // which waits for nobody: the one above is there
		if err != nil {
			_ = c.Close()
			return nil, nil, err
		}
		if came.RemoteAddr().String() == c.LocalAddr().String() {
			return c.(*net.TCPConn), came.(*net.TCPConn), nil
		}
		_ = came.Close() // somebody else on this machine was faster
	}
}

// table is a DNS of texts, by their names.
type table map[string]string

func (t table) LookupTXT(_ context.Context, name string) ([]string, error) {
	if record, is := t[name]; is {
		return []string{record}, nil
	}
	return nil, errNone
}
func (table) LookupMX(context.Context, string) ([]*net.MX, error)               { return nil, errNone }
func (table) LookupAddr(context.Context, string) ([]string, error)              { return nil, errNone }
func (table) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) { return nil, errNone }
