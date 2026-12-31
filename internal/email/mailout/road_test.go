package mailout_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/httpx"
)

// carrier speaks in the test's own process, as the locked one does. deliver, where it is
// set, does it in its place.
type carrier struct {
	deliver func(ctx context.Context, c *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error)
}

func (c carrier) Deliver(ctx context.Context, conn *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
	if c.deliver != nil {
		defer conn.Close()
		return c.deliver(ctx, conn, d)
	}
	return smtptalk.Deliver(ctx, conn, d)
}

// internet is a world of mail servers: the DNS that names them, and what each says at its
// address. It writes down who is dialled and which emails arrive whole.
type internet struct {
	t     *testing.T
	zone  *zone
	peers map[string]peer // by address

	mu      sync.Mutex
	dialled []string
	arrived []string // the text of each email, behind the address of its server
}

// peer is one mail server: its answers by the first word of what it is asked, or by the
// name of a moment, "greeting" and "text". What is not there is a yes. An answer "-" is that
// the connection breaks.
type peer map[string]string

var yes = map[string]string{"greeting": "220 hello", "EHLO": "250 mx", "MAIL": "250 ok", "RCPT": "250 ok", "DATA": "354 go on",
	"text": "250 taken", "QUIT": "221 bye", "STARTTLS": "220 go on"}

func (p peer) says(moment string) string {
	if answer, ok := p[moment]; ok {
		return answer
	}
	return yes[moment]
}

var errRefused = errors.New("connection refused")

// dial connects to the server at an address, over the loopback.
func (w *internet) dial(ctx context.Context, address string) (net.Conn, error) {
	w.mu.Lock()
	w.dialled = append(w.dialled, address)
	w.mu.Unlock()
	p, ok := w.peers[address]
	if !ok {
		return nil, errRefused
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		w.t.Error(err)
		return nil, err
	}
	served := make(chan struct{})
	w.t.Cleanup(func() { listener.Close(); <-served })
	go func() {
		defer close(served)
		defer listener.Close()
		if conn, err := listener.Accept(); err == nil {
			defer conn.Close()
			w.serve(address, p, conn)
		}
	}()
	return new(net.Dialer).DialContext(ctx, "tcp4", listener.Addr().String())
}

// serve is one talk of the server at address.
func (w *internet) serve(address string, p peer, conn net.Conn) {
	in := bufio.NewReader(conn)
	say := func(moment string) bool {
		answer := p.says(moment)
		if answer == "-" {
			return false
		}
		_, err := io.WriteString(conn, answer+"\r\n")
		return err == nil
	}
	if !say("greeting") {
		return
	}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		word, _, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		if !say(word) || word == "QUIT" {
			return
		}
		if word != "DATA" || !strings.HasPrefix(p.says("DATA"), "354") {
			continue
		}
		var text strings.Builder
		for {
			if line, err = in.ReadString('\n'); err != nil {
				return // without an end: nobody has it
			}
			if line == ".\r\n" {
				break
			}
			text.WriteString(strings.TrimPrefix(line, "."))
		}
		w.mu.Lock()
		w.arrived = append(w.arrived, address+" "+text.String())
		w.mu.Unlock()
		if !say("text") {
			return
		}
	}
}

// The addresses of the servers. They are public ones, and nothing connects to them.
const first, second, third = "93.184.216.1", "93.184.216.2", "93.184.216.3"

// world is one in which customer.example has two mail servers, and only what a test says is
// not well.
func world(t *testing.T, peers map[string]peer) *internet {
	return &internet{t: t, peers: peers, zone: &zone{records: map[string][]string{
		"MX customer.example":     {"20 mx2.customer.example.", "10 mx1.customer.example."},
		"A mx1.customer.example":  {first},
		"A mx2.customer.example":  {second},
		"MX elsewhere.example":    {"10 mx.elsewhere.example."},
		"A mx.elsewhere.example":  {third},
		"A nomx.customer.example": {first},
	}}}
}

const signedText = "From: maya@agents.example.com\r\nSubject: Plan B\r\n\r\nPlan B costs 49 euros a month.\r\n.\r\n"

func envelope(to string) smtptalk.Delivery {
	return smtptalk.Delivery{Name: "mx.agents.example.com", From: address("engine.k7f3q9@agents.example.com"), To: address(to)}
}

// try is one try to deliver signedText, and how often it was asked whether the last bytes
// may go.
func (w *internet) try(to string, ahead func(context.Context) error) (result smtptalk.Result, asked int, err error) {
	road := mailout.Road{Names: w.zone, Carrier: carrier{}, Dial: w.dial}
	result, err = road.Try(w.t.Context(), envelope(to), []byte(signedText), func(ctx context.Context) error {
		asked++
		if ahead == nil {
			return nil
		}
		return ahead(ctx)
	})
	return result, asked, err
}

// EACH DOMAIN SAYS WHERE ITS EMAIL GOES, and the email goes there: to its mail servers in the
// order it gives them, to the domain itself where it names none, and nowhere where it says
// that it takes none. What nobody could say is no no.
func TestADomainSaysWhereItsEmailGoes(t *testing.T) {
	t.Parallel()
	gone := func(enhanced string) smtptalk.Result {
		return smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Enhanced: enhanced}
	}
	later := smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting}
	delivered := smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250}
	for name, c := range map[string]struct {
		to      string
		change  func(w *internet)
		want    smtptalk.Result
		dead    bool // no agent writes to that address first any more
		dialled []string
	}{
		"the first server is there": {want: delivered, dialled: []string{first}},
		"the first server is not there": {
			change: func(w *internet) { delete(w.peers, first) }, want: delivered, dialled: []string{first, second},
		},
		"none is there": {
			change: func(w *internet) { clear(w.peers) }, want: later, dialled: []string{first, second},
		},
		"it is its own server":    {to: "tom@nomx.customer.example", want: delivered, dialled: []string{first}},
		"there is no such domain": {to: "tom@nowhere.example", want: gone("5.1.2"), dead: true},
		"it takes no email": {
			change: func(w *internet) { w.zone.records["MX customer.example"] = []string{"0 ."} }, want: gone("5.1.10"), dead: true,
		},
		"its servers have no address": {
			change: func(w *internet) {
				delete(w.zone.records, "A mx1.customer.example")
				delete(w.zone.records, "A mx2.customer.example")
			},
			want: gone("5.4.4"),
		},
		"it is its own server, at an address nobody reaches": {
			to: "tom@nomx.customer.example",
			change: func(w *internet) {
				w.zone.records["A nomx.customer.example"] = []string{"10.0.0.5"}
			},
			want: gone("5.4.4"),
		},
		"it is its own server, of IPv6 alone": {
			to: "tom@nomx.customer.example",
			change: func(w *internet) {
				delete(w.zone.records, "A nomx.customer.example")
				w.zone.records["AAAA nomx.customer.example"] = []string{"2606:4700::1"}
			},
			want: gone("5.4.4"),
		},
		"nobody says whether anything of it is there": {
			to:     "tom@nowhere.example",
			change: func(w *internet) { w.zone.silent = map[string]bool{"AAAA nowhere.example": true} }, want: later,
		},
		"it takes no email, and names a server all the same": {
			change: func(w *internet) { w.zone.records["MX customer.example"] = []string{"0 .", "10 mx1.customer.example."} },
			want:   delivered, dialled: []string{first},
		},
		"its server has an underscore": {
			change: func(w *internet) {
				w.zone.records["MX customer.example"] = []string{"10 mx_1.customer.example."}
				w.zone.records["A mx_1.customer.example"] = []string{second}
			},
			want: delivered, dialled: []string{second},
		},
		"it names what is no server": {
			change: func(w *internet) {
				w.zone.records["MX customer.example"] = []string{"10 localhost.", "20 93.184.216.1.", "30 ."}
				w.zone.records["A localhost"] = []string{first}
			},
			want: gone("5.4.4"),
		},
		"the DNS is silent about its servers": {
			change: func(w *internet) { w.zone.silent = map[string]bool{"MX customer.example": true} }, want: later,
		},
		"the DNS is silent about one address": {
			change:  func(w *internet) { w.zone.silent = map[string]bool{"A mx1.customer.example": true} },
			want:    delivered,
			dialled: []string{second},
		},
		"the DNS is silent about one address, and the other is none": {
			change: func(w *internet) {
				w.zone.silent = map[string]bool{"A mx1.customer.example": true}
				delete(w.zone.records, "A mx2.customer.example")
			},
			want: later,
		},
	} {
		w := world(t, map[string]peer{first: {}, second: {}, third: {}})
		if c.change != nil {
			c.change(w)
		}
		if c.to == "" {
			c.to = "tom@customer.example"
		}
		result, asked, err := w.try(c.to, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if result.NoSuchAddress() != c.dead {
			t.Errorf("%s: whether the address is dead is %v", name, !c.dead)
		}
		if c.want.Outcome != smtptalk.Delivered && result.Text == "" {
			t.Errorf("%s: nothing says why", name)
		}
		result.Text = ""
		if result != c.want || (asked > 0) != (c.want.Outcome == smtptalk.Delivered) {
			t.Errorf("%s: %+v, asked %d times, want %+v", name, result, asked, c.want)
		}
		if !slices.Equal(w.dialled, c.dialled) {
			t.Errorf("%s: dialled %q, want %q", name, w.dialled, c.dialled)
		}
		for _, question := range w.zone.asked {
			if !strings.HasSuffix(question, ".") {
				t.Errorf("%s: the question %q has no dot at its end, so a search domain is tried", name, question)
			}
		}
	}
}

// ONLY PUBLIC ADDRESSES ARE DIALLED, whatever a stranger's domain names as its mail server:
// the company's own network, the engine's machine and what a cloud tells its machines are
// all reached from here. The address is judged before anything is dialled, and once more by
// what dials.
func TestOnlyPublicAddressesAreDialled(t *testing.T) {
	t.Parallel()
	private := []string{"127.0.0.1", "10.0.0.5", "172.16.3.4", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"::1", "fd00::1", "::ffff:10.0.0.5", "2606:4700::1"} // the last is public, and not of IPv4
	for _, address := range private {
		w := world(t, map[string]peer{address: {}, second: {}})
		w.zone.records["A mx1.customer.example"] = []string{address}
		if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Delivered || !slices.Equal(w.dialled, []string{second}) {
			t.Errorf("with a server at %s the result is %+v, %v, and %q were dialled", address, result, err, w.dialled)
		}
	}
	// Where a domain has no other, the answer is a no: it would be the same tomorrow.
	w := world(t, nil)
	w.zone.records["A mx1.customer.example"], w.zone.records["A mx2.customer.example"] = private[:6], private[6:]
	if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Refused || result.Enhanced != "5.4.4" || len(w.dialled) > 0 {
		t.Errorf("the result is %+v, %v, and %q were dialled", result, err, w.dialled)
	}
	// One that is this machine's own is refused where the connection is made, which asks nobody.
	for want, own := range map[smtptalk.Outcome][]string{smtptalk.Delivered: {first}, smtptalk.Refused: {first, second}} {
		w = world(t, map[string]peer{second: {}})
		road := mailout.Road{Names: w.zone, Carrier: carrier{}, Dial: func(ctx context.Context, address string) (net.Conn, error) {
			if slices.Contains(own, address) {
				return nil, fmt.Errorf("dial: %w", httpx.ErrNotPublic)
			}
			return w.dial(ctx, address)
		}}
		result, err := road.Try(t.Context(), envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { return nil })
		if err != nil || result.Outcome != want || want == smtptalk.Refused && result.Enhanced != "5.4.4" {
			t.Errorf("where %q are this machine's own the result is %+v, %v", own, result, err)
		}
	}
}

// THE DNS IS ASKED FOR ADDRESSES OF IPV4 ALONE, which is what the sending domain's own entries
// speak for. A server that never answers the question for the others holds up no email.
func TestTheDNSIsAskedForIPv4Alone(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {}})
	w.zone.silent = map[string]bool{"AAAA mx1.customer.example": true}
	if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Delivered {
		t.Errorf("the result is %+v, %v", result, err)
	}
	if want := []string{"MX customer.example.", "A mx1.customer.example."}; !slices.Equal(w.zone.asked, want) {
		t.Errorf("the DNS was asked %q, want %q", w.zone.asked, want)
	}
}

// WHAT NOBODY SAID IS NO NO, whatever else the answer of the DNS says: only one that is well can
// tell that there is nothing.
func TestOnlyADNSThatIsWellSaysThatThereIsNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		said error
		want smtptalk.Outcome
	}{
		"there is none, so itself":    {&net.DNSError{IsNotFound: true}, smtptalk.Delivered},
		"none, and it is not well":    {&net.DNSError{IsNotFound: true, IsTemporary: true}, smtptalk.Later},
		"it is not well":              {&net.DNSError{IsTemporary: true}, smtptalk.Later},
		"it fails without saying how": {&net.DNSError{Err: "server misbehaving"}, smtptalk.Later},
		"nobody could ask":            {context.DeadlineExceeded, smtptalk.Later},
	} {
		w := world(t, map[string]peer{first: {}})
		w.zone.records["A customer.example"] = []string{first}
		road := mailout.Road{Names: unwell{w.zone, c.said}, Carrier: carrier{}, Dial: w.dial}
		result, err := road.Try(t.Context(), envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { return nil })
		if err != nil || result.Outcome != c.want {
			t.Errorf("%s: the result is %+v, %v, want %q", name, result, err, c.want)
		}
	}
}

// unwell is a DNS that says the same of every domain's mail servers.
type unwell struct {
	*zone
	said error
}

func (u unwell) LookupMX(context.Context, string) ([]*net.MX, error) { return nil, u.said }

// THE LAST BYTES WAIT FOR A YES. Whoever keeps the email may have given it to another server
// meanwhile, or have it no more, and then it must not go out. Without the last bytes nobody
// has an email, and with them the question is asked once and never again.
func TestTheLastBytesWaitForAhead(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {}, second: {}})
	result, asked, err := w.try("tom@customer.example", nil)
	if err != nil || result.Outcome != smtptalk.Delivered || asked != 1 || !slices.Equal(w.arrived, []string{first + " " + signedText}) {
		t.Errorf("a yes makes %+v, %v, asked %d times, and %q arrived", result, err, asked, w.arrived)
	}

	w = world(t, map[string]peer{first: {}, second: {}})
	no := errors.New("somebody else has it")
	result, asked, err = w.try("tom@customer.example", func(context.Context) error { return no })
	if !errors.Is(err, no) || result != (smtptalk.Result{}) || asked != 1 || len(w.arrived) > 0 || !slices.Equal(w.dialled, []string{first}) {
		t.Errorf("a no makes %+v, %v, asked %d times, and %q arrived, %q were dialled", result, err, asked, w.arrived, w.dialled)
	}

	// Whatever speaks with the other server has no byte of the end before the answer.
	for _, text := range []string{signedText, "Subject: x\r\n\r\nx\r\n\r\n   \r\n", "x"} {
		var before []byte
		road := mailout.Road{Names: w.zone, Dial: w.dial, Carrier: carrier{func(_ context.Context, _ *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
			_, _ = io.CopyBuffer(writer(func(p []byte) { before = append(before, p...) }), struct{ io.Reader }{d.Message}, make([]byte, 7))
			return smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage}, nil // it hides the no
		}}}
		w.peers = map[string]peer{first: {}}
		_, err = road.Try(t.Context(), envelope("tom@customer.example"), []byte(text), func(context.Context) error { return no })
		seen := strings.TrimRight(text, " \r\n")
		if !errors.Is(err, no) || string(before) != seen[:len(seen)-1] {
			t.Errorf("of %q the carrier had %q before the answer, %v", text, before, err)
		}
	}
}

// A CARRIER THAT READS NOTHING ASKS NOTHING ANEW: the question is one record on a log, and one
// yes is for one copy.
func TestAheadIsAskedOnce(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {}})
	road := mailout.Road{Names: w.zone, Dial: w.dial, Carrier: carrier{func(_ context.Context, _ *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
		for range 3 {
			if n, err := d.Message.Read(nil); n != 0 || err != nil {
				t.Errorf("a read of nothing gives %d, %v", n, err)
			}
		}
		_, err := io.Copy(io.Discard, d.Message)
		return smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250}, err
	}}}
	asked := 0
	result, err := road.Try(t.Context(), envelope("tom@customer.example"), []byte("x"), func(context.Context) error { asked++; return nil })
	if err != nil || result.Outcome != smtptalk.Delivered || asked != 1 {
		t.Errorf("the result is %+v, %v, asked %d times", result, err, asked)
	}
}

// writer is a function as an io.Writer.
type writer func([]byte)

func (w writer) Write(p []byte) (int, error) { w(p); return len(p), nil }

// A SERVER'S NO ENDS THE TRY WHERE IT IS ABOUT THE EMAIL OR ITS RECEIVER. One that says it
// before it knows either has something against us, and one that says "later" may be the only
// one that does: then the next one is asked. Two that came to the email are enough.
func TestAServersNoIsTheLastWordOnlyWhereItKnowsTheEmail(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		first, second peer
		alone         bool            // the domain has no third server, which takes everything
		want          smtptalk.Result // without its text
		asked         int
		dialled       []string
	}{
		"no such mailbox": {
			first: peer{"RCPT": "550 5.1.1 no"}, dialled: []string{first},
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Enhanced: "5.1.1"},
		},
		"no to the sender": {
			first: peer{"MAIL": "550 5.7.1 no"}, dialled: []string{first},
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMail, Code: 550, Enhanced: "5.7.1"},
		},
		"no to the text": {
			first: peer{"text": "554 5.7.1 no"}, dialled: []string{first}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMessage, Code: 554, Enhanced: "5.7.1"},
		},
		"later to the text": {
			first: peer{"text": "451 4.7.1 later"}, dialled: []string{first}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepMessage, Code: 451, Enhanced: "4.7.1"},
		},
		"no word to the text": {
			first: peer{"text": "-"}, dialled: []string{first}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage},
		},
		"no at the greeting, and the second takes it": {
			first: peer{"greeting": "554 5.7.1 no"}, dialled: []string{first, second}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250},
		},
		"no at the greeting of both": {
			alone: true, first: peer{"greeting": "554 5.7.1 no"}, second: peer{"greeting": "554 5.7.2 no"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepGreeting, Code: 554, Enhanced: "5.7.2"},
		},
		"no at the greeting, and the second is silent": {
			alone: true, first: peer{"greeting": "554 5.7.1 no"}, second: peer{"greeting": "-"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting},
		},
		"no to our name, and the second takes it": {
			first: peer{"EHLO": "550 5.7.1 no", "HELO": "550 5.7.1 no"}, dialled: []string{first, second}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250},
		},
		"two that know nothing of the email, and the third takes it": {
			first: peer{"greeting": "554 5.7.1 no"}, second: peer{"greeting": "-"}, dialled: []string{first, second, third}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250},
		},
		"later at both, and there is a third": {
			first: peer{"RCPT": "451 4.7.1 later"}, second: peer{"MAIL": "451 4.7.2 later"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 451, Enhanced: "4.7.1"},
		},
		"later, and the second takes it": {
			first: peer{"RCPT": "451 4.7.1 later"}, dialled: []string{first, second}, asked: 1,
			want: smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250},
		},
		"later, and the second breaks off": {
			first: peer{"RCPT": "451 4.7.1 later"}, second: peer{"MAIL": "-"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 451, Enhanced: "4.7.1"},
		},
		"silent, and the second says later": {
			alone: true, first: peer{"greeting": "-"}, second: peer{"RCPT": "451 4.7.1 later"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepRcpt, Code: 451, Enhanced: "4.7.1"},
		},
		"silent, and the second says no at the greeting": {
			alone: true, first: peer{"greeting": "-"}, second: peer{"greeting": "554 5.7.1 no"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting},
		},
		"later, and the second says no": {
			first: peer{"RCPT": "451 4.7.1 later"}, second: peer{"RCPT": "550 5.1.1 no"}, dialled: []string{first, second},
			want: smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550, Enhanced: "5.1.1"},
		},
	} {
		w := world(t, map[string]peer{first: c.first, second: c.second, third: {}})
		if !c.alone {
			w.zone.records["MX customer.example"] = append(w.zone.records["MX customer.example"], "30 mx.elsewhere.example.")
		}
		result, asked, err := w.try("tom@customer.example", nil)
		result.Text = ""
		if err != nil || result != c.want || asked != c.asked {
			t.Errorf("%s: %+v, %v, asked %d times, want %+v and %d times", name, result, err, asked, c.want, c.asked)
		}
		if !slices.Equal(w.dialled, c.dialled) {
			t.Errorf("%s: dialled %q, want %q", name, w.dialled, c.dialled)
		}
	}
}

// A DOMAIN WITH MANY SERVERS COSTS NO MORE THAN ONE WITH A FEW. A stranger can name hundreds.
func TestATryEndsAfterAFewServers(t *testing.T) {
	t.Parallel()
	w := world(t, nil)
	var servers, addresses []string
	for i := range 200 {
		servers = append(servers, "10 "+strings.Repeat("a", i%50+1)+strings.Repeat("b", i/50)+".customer.example.")
		addresses = append(addresses, netip.AddrFrom4([4]byte{93, 184, 217, byte(i)}).String())
	}
	w.zone.records["MX customer.example"] = servers
	for _, server := range servers {
		w.zone.records["A "+strings.Trim(server, "10 .")] = addresses
	}
	if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Later || len(w.dialled) != 5 {
		t.Errorf("the result is %+v, %v, and %d addresses were dialled", result, err, len(w.dialled))
	}
	w = world(t, nil)
	w.zone.records["MX customer.example"] = servers
	if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Later || len(w.zone.asked) != 6 {
		t.Errorf("the result is %+v, %v, and the DNS was asked %d questions", result, err, len(w.zone.asked))
	}
}

// A SERVER THAT WAS NOT ASKED MAY TAKE THE EMAIL, so a try that ends before it says no "never",
// whatever the others said. And none is asked twice, which would use up the place of another.
func TestAServerThatWasNotAskedMayTakeTheEmail(t *testing.T) {
	t.Parallel()
	hosts := func(w *internet, count int, record func(i int) (kind, address string)) {
		w.zone.records["MX customer.example"] = nil
		for i := range count {
			host := "one-of-many-" + strconv.Itoa(i) + ".customer.example"
			kind, address := record(i)
			w.zone.records["MX customer.example"] = append(w.zone.records["MX customer.example"], strconv.Itoa(10+i)+" "+host+".")
			w.zone.records[kind+" "+host] = []string{address}
		}
	}
	at := func(i int) string { return netip.AddrFrom4([4]byte{93, 184, 217, byte(i)}).String() }

	w := world(t, map[string]peer{at(5): {}}) // five that only IPv6 reaches, and one
	hosts(w, 6, func(i int) (string, string) {
		if i < 5 {
			return "AAAA", "2606:4700::" + strconv.Itoa(i+1)
		}
		return "A", at(i)
	})
	if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Later || len(w.dialled) > 0 || result.Text == "" {
		t.Errorf("behind five that can't be reached the result is %+v, %v, and %q were dialled", result, err, w.dialled)
	}

	no := peer{"greeting": "554 5.7.1 no"}
	for count, want := range map[int]smtptalk.Outcome{5: smtptalk.Refused, 6: smtptalk.Later} { // all of them, and all but one
		w = world(t, map[string]peer{at(0): no, at(1): no, at(2): no, at(3): no, at(4): no, at(5): {}})
		hosts(w, count, func(i int) (string, string) { return "A", at(i) })
		if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != want || result.Code != 554 || len(w.dialled) != 5 {
			t.Errorf("of %d servers five say no at the greeting: %+v, %v, and %q were dialled", count, result, err, w.dialled)
		}
	}

	w = world(t, map[string]peer{at(0): no, at(1): no, at(2): no, at(3): no, at(4): no, at(5): {}}) // one with six addresses
	w.zone.records["MX customer.example"] = []string{"10 mx1.customer.example."}
	w.zone.records["A mx1.customer.example"] = []string{at(0), at(1), at(2), at(3), at(4), at(5)}
	if result, _, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Later || result.Code != 554 || len(w.dialled) != 5 {
		t.Errorf("where five of six addresses say no at the greeting the result is %+v, %v, and %q were dialled", result, err, w.dialled)
	}

	w = world(t, map[string]peer{first: {"RCPT": "451 4.7.1 later"}, second: {}}) // three names of one server
	w.zone.records["MX customer.example"] = []string{"10 mx1.customer.example.", "10 mx1.customer.example.", "15 same.customer.example.", "20 mx2.customer.example."}
	w.zone.records["A same.customer.example"] = []string{first, first}
	if result, asked, err := w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Delivered || asked != 1 || !slices.Equal(w.dialled, []string{first, second}) {
		t.Errorf("behind three names of one server the result is %+v, %v, asked %d times, and %q were dialled", result, err, asked, w.dialled)
	}
}

// AN EMAIL THAT CAN'T BE ENCRYPTED GOES IN THE CLEAR, over a connection of its own to the same
// server. Not every server that offers encryption has it.
func TestWhereEncryptionFailsTheEmailGoesInTheClear(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {"EHLO": "250-mx\r\n250 STARTTLS", "STARTTLS": "-"}, second: {}})
	result, asked, err := w.try("tom@customer.example", nil)
	if err != nil || result.Outcome != smtptalk.Delivered || result.Encrypted || asked != 1 || !slices.Equal(w.dialled, []string{first, first}) {
		t.Errorf("the result is %+v, %v, asked %d times, and %q were dialled", result, err, asked, w.dialled)
	}
	// Where the second connection is refused, or fails too, the next server is asked.
	w = world(t, map[string]peer{first: {"EHLO": "250-mx\r\n250 STARTTLS", "STARTTLS": "-"}, second: {}})
	road := mailout.Road{Names: w.zone, Carrier: carrier{}, Dial: func(ctx context.Context, address string) (net.Conn, error) {
		if slices.Contains(w.dialled, address) {
			return nil, errRefused
		}
		return w.dial(ctx, address)
	}}
	result, err = road.Try(t.Context(), envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { return nil })
	if err != nil || result.Outcome != smtptalk.Delivered || !slices.Equal(w.dialled, []string{first, second}) {
		t.Errorf("behind a server that takes one connection the result is %+v, %v, and %q were dialled", result, err, w.dialled)
	}
	w = world(t, map[string]peer{first: {"EHLO": "250-mx\r\n250 STARTTLS", "STARTTLS": "-", "MAIL": "-"}, second: {}})
	if result, asked, err = w.try("tom@customer.example", nil); err != nil || result.Outcome != smtptalk.Delivered || asked != 1 || !slices.Equal(w.dialled, []string{first, first, second}) {
		t.Errorf("the result is %+v, %v, asked %d times, and %q were dialled", result, err, asked, w.dialled)
	}
}

// AN ERROR IS THAT NOBODY HAS THE EMAIL. Where whatever speaks with the other server dies, or
// says what can't be, it depends on whether it had the last bytes by then: if so somebody
// may have the email, and saying otherwise would send it for ever. One yes is for one copy.
func TestWhatIsLostBehindTheLastBytesIsUnsure(t *testing.T) {
	t.Parallel()
	died := errors.New("the process died")
	reads := func(d smtptalk.Delivery) { _, _ = io.Copy(io.Discard, d.Message) }
	unsure := smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}
	unencrypted := smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepEncrypt, EncryptionFailed: true}
	for name, c := range map[string]struct {
		deliver func(d smtptalk.Delivery) (smtptalk.Result, error)
		want    smtptalk.Result
		err     bool
	}{
		"it dies before the text": {func(smtptalk.Delivery) (smtptalk.Result, error) { return smtptalk.Result{}, died }, smtptalk.Result{}, true},
		"it dies in the text": {func(d smtptalk.Delivery) (smtptalk.Result, error) {
			_, _ = d.Message.Read(make([]byte, 10))
			return smtptalk.Result{}, died
		}, smtptalk.Result{}, true},
		"it dies behind the text": {func(d smtptalk.Delivery) (smtptalk.Result, error) { reads(d); return smtptalk.Result{}, died }, unsure, false},
		"it says delivered without the text": {func(smtptalk.Delivery) (smtptalk.Result, error) {
			return smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250}, nil
		}, smtptalk.Result{}, true},
		"it says unsure without the text": {func(smtptalk.Delivery) (smtptalk.Result, error) { return unsure, nil }, smtptalk.Result{}, true},
		"it says nothing":                 {func(d smtptalk.Delivery) (smtptalk.Result, error) { reads(d); return smtptalk.Result{}, nil }, smtptalk.Result{}, true},
		"it says unsure":                  {func(d smtptalk.Delivery) (smtptalk.Result, error) { reads(d); return unsure, nil }, unsure, false},
		"it says greeted": {func(d smtptalk.Delivery) (smtptalk.Result, error) {
			return smtptalk.Result{Outcome: smtptalk.Greeted, Step: smtptalk.StepHello, Code: 250}, nil
		}, smtptalk.Result{}, true},
		"it says a no that is a yes": {func(d smtptalk.Delivery) (smtptalk.Result, error) {
			return smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 250}, nil
		}, smtptalk.Result{}, true},
		"it wants to begin again without encryption": {func(d smtptalk.Delivery) (smtptalk.Result, error) { reads(d); return unencrypted, nil }, unencrypted, false},
	} {
		w := world(t, map[string]peer{first: {}, second: {}})
		road := mailout.Road{Names: w.zone, Dial: w.dial, Carrier: carrier{func(_ context.Context, _ *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
			return c.deliver(d)
		}}}
		asked := 0
		result, err := road.Try(t.Context(), envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { asked++; return nil })
		if result != c.want || (err != nil) != c.err {
			t.Errorf("%s: %+v, %v, want %+v", name, result, err, c.want)
		}
		if len(w.dialled) != 1 || asked > 1 {
			t.Errorf("%s: there were %d connections, and the last bytes were asked for %d times", name, len(w.dialled), asked)
		}
	}
	// An email that can't be sent as it is written is never there, also where that shows at its
	// last byte. To send it once more would come to the same.
	w := world(t, map[string]peer{first: {}, second: {}})
	road := mailout.Road{Names: w.zone, Carrier: carrier{}, Dial: w.dial}
	result, err := road.Try(t.Context(), envelope("tom@customer.example"), []byte("Subject: x\r\n\r\nno end"), func(context.Context) error { return nil })
	if !errors.Is(err, smtptalk.ErrUnfit) || result != (smtptalk.Result{}) || len(w.arrived) > 0 {
		t.Errorf("of an email whose last line has no end there is %+v, %v, and %q arrived", result, err, w.arrived)
	}
}

// A TALK THAT IS OVER ASKS NOTHING MORE. A carrier hands the text on in pieces, and one of
// them may still be on its way when it comes back.
func TestATalkThatIsOverAsksNothing(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {}, second: {}})
	var left io.Reader
	road := mailout.Road{Names: w.zone, Dial: w.dial, Carrier: carrier{func(_ context.Context, _ *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
		left = d.Message
		return smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Code: 550}, nil
	}}}
	asked := 0
	if _, err := road.Try(t.Context(), envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { asked++; return nil }); err != nil {
		t.Fatal(err)
	}
	if text, err := io.ReadAll(left); err == nil || len(text) > 0 || asked > 0 {
		t.Errorf("behind the talk there are %q, %v, asked %d times", text, err, asked)
	}
}

// ONE DOMAIN HAS ONE EMAIL ON ITS WAY AT A TIME, and does not hold up those to others. An
// email that waits for its turn goes when its caller has no more time for it.
func TestOneDomainHasOneEmailOnItsWay(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {}, second: {}, third: {}})
	began, goOn := make(chan string, 8), make(chan struct{})
	road := mailout.Road{Names: w.zone, Dial: w.dial, Carrier: carrier{func(_ context.Context, _ *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error) {
		began <- d.To.String()
		if d.To.Domain() == "customer.example" {
			<-goOn
		}
		_, _ = io.Copy(io.Discard, d.Message)
		return smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250}, nil
	}}}
	yes := func(context.Context) error { return nil }
	var all sync.WaitGroup
	send := func(ctx context.Context, to string) chan error {
		done := make(chan error, 1)
		all.Go(func() {
			result, err := road.Try(ctx, envelope(to), []byte(signedText), yes)
			if err == nil && result.Outcome != smtptalk.Delivered {
				err = errors.New(string(result.Outcome))
			}
			done <- err
		})
		return done
	}
	one := send(t.Context(), "one@customer.example")
	if to := <-began; to != "one@customer.example" {
		t.Fatalf("%s goes first", to)
	}
	ctx, cancel := context.WithCancel(t.Context())
	two, impatient := send(t.Context(), "two@Customer.Example"), send(ctx, "three@customer.example")
	if err := <-send(t.Context(), "four@elsewhere.example"); err != nil { // while the others wait
		t.Errorf("an email to another domain: %v", err)
	}
	cancel()
	if err := <-impatient; !errors.Is(err, context.Canceled) {
		t.Errorf("an email whose time is over: %v", err)
	}
	if to := <-began; to != "four@elsewhere.example" || len(began) > 0 {
		t.Errorf("%s went while another to its domain was on its way", to)
	}
	close(goOn)
	if err := errors.Join(<-one, <-two); err != nil {
		t.Error(err)
	}
	all.Wait()
	if to := <-began; to != "two@customer.example" {
		t.Errorf("%s goes next", to)
	}
}

// A CONNECTION THAT CAN'T BE HANDED ON is an error of whoever built the road, and no email
// waits five days for it.
func TestAConnectionThatIsNotTCPIsAnError(t *testing.T) {
	t.Parallel()
	w := world(t, nil)
	road := mailout.Road{Names: w.zone, Carrier: carrier{}, Dial: func(context.Context, string) (net.Conn, error) {
		near, far := net.Pipe()
		t.Cleanup(func() { far.Close() })
		return near, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if result, err := road.Try(ctx, envelope("tom@customer.example"), []byte(signedText), func(context.Context) error { return nil }); err == nil || result != (smtptalk.Result{}) {
		t.Errorf("the result is %+v, %v", result, err)
	}
}

// What an agent's email is, composed and signed, goes this way as it is.
func TestAnEmailGoesTheWholeWay(t *testing.T) {
	t.Parallel()
	w := world(t, map[string]peer{first: {}})
	m := letter(email.KindAnswer)
	signed := sign(t, compose(t, house, m, "Plan B costs €49 a month.\n.\n..and that is all."), time.Now())
	road := mailout.Road{Names: w.zone, Carrier: carrier{}, Dial: w.dial}
	result, err := road.Try(t.Context(), mailout.Envelope("mx.agents.example.com", m), signed, func(context.Context) error { return nil })
	if err != nil || result.Outcome != smtptalk.Delivered || len(w.arrived) != 1 {
		t.Fatalf("the result is %+v, %v, and %d emails arrived", result, err, len(w.arrived))
	}
	arrived := strings.TrimPrefix(w.arrived[0], first+" ")
	if arrived != string(signed) {
		t.Errorf("what arrived is not what left:\n%s", arrived)
	}
	if result := proof(t, listed, []byte(arrived)); result.Both != "yes" {
		t.Errorf("the receiver finds %+v", result)
	}
}
