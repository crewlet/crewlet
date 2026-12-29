package mailout

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/httpx"
)

// What one try may take of a domain with many mail servers, each what Postfix has by itself.
const (
	// maxAddresses is how many addresses are dialled (smtp_mx_address_limit), and of how
	// many hosts the DNS is asked for them.
	maxAddresses = 5
	// maxTalks is with how many servers a talk may come to the email (smtp_mx_session_limit,
	// which does not count one that ends before it either). RFC 5321 section 5.1 asks for two.
	maxTalks = 2
)

// Carrier speaks with another mail server over a connection that it is handed, and closes
// it at the end. It reads the email once the other server has agreed to take it, never
// before, and its result is what [smtptalk.Deliver] says.
type Carrier interface {
	Deliver(ctx context.Context, c *net.TCPConn, d smtptalk.Delivery) (smtptalk.Result, error)
}

// Road is the way to a receiver's own mail server. It is for several emails at once.
type Road struct {
	// Names answers what the DNS knows of the receiver's domain.
	Names mailproof.Resolver
	// Carrier speaks with the servers.
	Carrier Carrier
	// Dial connects to port 25 of a public IPv4 address. Nil is [httpx.DialOffHost], which
	// judges the address once more where the connection is made.
	Dial func(ctx context.Context, address string) (net.Conn, error)

	turns turns // by the domain that an email is on its way to
}

// Try takes a signed email to the receiver's mail server once, and says what became of it.
// d is its [Envelope]. Two emails to one domain go one after the other: a server that knows
// the sender little takes several connections at once for an attack.
//
// ahead is asked once, before the last bytes. Without its yes they never leave. An error,
// ahead's own among them, is that nobody has the email, and [smtptalk.ErrUnfit] that nobody
// ever will. Where the [Carrier] fails otherwise and had the last bytes by then, the result
// is [smtptalk.Unsure], and there is no error.
func (r *Road) Try(ctx context.Context, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error) {
	domain := d.To.Domain()
	done, err := r.turns.take(ctx, domain)
	if err != nil {
		return smtptalk.Result{}, err
	}
	defer done()
	hosts, result := r.hosts(ctx, domain)
	tried, talks := map[netip.Addr]bool{}, 0
	for i, host := range hosts {
		if i == maxAddresses {
			return unfinished(result), nil
		}
		addresses, known := r.addresses(ctx, "ip4", host)
		if known && result == noServer {
			result, known = r.itself(ctx, host, addresses)
		}
		if !known {
			result = better(result, noAnswer)
		}
		for _, address := range addresses {
			if address = address.Unmap(); !address.Is4() || !httpx.Public(address) || tried[address] {
				continue
			}
			if len(tried) == maxAddresses || talks == maxTalks {
				return unfinished(result), nil
			}
			tried[address] = true
			conn, err := r.dial(ctx, address.String())
			switch {
			case errors.Is(err, errNoTCP):
				return smtptalk.Result{}, err
			case errors.Is(err, httpx.ErrNotPublic): // it is this machine's own
				continue
			case err != nil:
				result = better(result, noConnection)
				continue
			}
			said, last, err := r.talk(ctx, conn, address.String(), d, message, func() error { return ahead(ctx) })
			if last || err != nil {
				return said, err
			}
			if !aboutUs(said) {
				talks++
			}
			result = better(result, said)
		}
	}
	return result, nil
}

// What a try comes to where no server said a word. The first three are for good: RFC 5321
// section 5.1 and RFC 7505 section 4.1 have a sender not try again. The codes are RFC 3463's.
var (
	takesNoEmail = smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Enhanced: "5.1.10", Text: "the domain says that it takes no email"}
	noServer     = smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Enhanced: "5.1.2", Text: "the domain has no mail server"}
	noWay        = smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepRcpt, Enhanced: "5.4.4", Text: "no mail server of the domain has a public IPv4 address"}
	noAnswer     = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting, Text: "no DNS server answered"}
	noConnection = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting, Text: "there was no connection"}
	notAll       = smtptalk.Result{Outcome: smtptalk.Later, Step: smtptalk.StepGreeting, Text: "the domain has more mail servers than one try asks"}
)

// better is what two servers of one domain come to, said being what is known so far. While
// one of them may still take the email the no of another one is not the last word, and an
// answer says more than silence.
func better(said, next smtptalk.Result) smtptalk.Result {
	if said.Outcome == smtptalk.Refused || said.Code == 0 && next.Outcome == smtptalk.Later {
		return next
	}
	return said
}

// unfinished is what a try comes to that left a server of the domain unasked. That one may take
// the email, so what the others said is no no for good.
func unfinished(result smtptalk.Result) smtptalk.Result {
	if result.Outcome == smtptalk.Refused && result.Code == 0 {
		return notAll
	}
	if result.Outcome == smtptalk.Refused {
		result.Outcome = smtptalk.Later
	}
	return result
}

// aboutUs is whether a server ended the talk before it knew anything of the email.
func aboutUs(said smtptalk.Result) bool {
	return slices.Contains([]smtptalk.Step{smtptalk.StepGreeting, smtptalk.StepHello, smtptalk.StepEncrypt}, said.Step)
}

// turns has one at a time of those who come for the same thing.
type turns struct {
	mu   sync.Mutex
	busy map[string]chan struct{} // what somebody has come for, until they are done
}

// take waits until nobody else is at what of. Whoever has the turn ends it with what it returns.
func (t *turns) take(ctx context.Context, of string) (done func(), err error) {
	for {
		t.mu.Lock()
		over, busy := t.busy[of]
		if !busy {
			over = make(chan struct{})
			if t.busy == nil {
				t.busy = map[string]chan struct{}{}
			}
			t.busy[of] = over
			t.mu.Unlock()
			return func() {
				t.mu.Lock()
				delete(t.busy, of)
				t.mu.Unlock()
				close(over)
			}, nil
		}
		t.mu.Unlock()
		select {
		case <-over:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// hosts are the mail servers of domain in the order to try them, and what the try comes to
// where none of them can be reached. A domain without an MX record is its own server.
func (r *Road) hosts(ctx context.Context, domain string) ([]string, smtptalk.Result) {
	records, err := r.Names.LookupMX(ctx, domain+".")
	if !answered(err) {
		return nil, noAnswer
	}
	if len(records) == 0 {
		return []string{domain}, noServer
	}
	if len(records) == 1 && strings.Trim(records[0].Host, ".") == "" {
		return nil, takesNoEmail
	}
	records = slices.Clone(records)
	// Stable, since a resolver shuffles the ones that are equal, as RFC 5321 wants it.
	slices.SortStableFunc(records, func(a, b *net.MX) int { return cmp.Compare(a.Pref, b.Pref) })
	var hosts []string
	for _, record := range records {
		// One label alone is a name inside somebody's network. An underscore is let pass, as
		// Postfix lets it: a server that has one takes email from everybody else.
		if host := strings.TrimSuffix(record.Host, "."); strings.Contains(host, ".") && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts, noWay
}

// itself is what a try comes to where a domain that has no MX record can't be reached, by the
// addresses it has of IPv4. IT IS GONE ONLY WHERE NOTHING IS THERE, no address of IPv6 either,
// since no agent writes first any more to an address whose domain is gone.
func (r *Road) itself(ctx context.Context, domain string, addresses []netip.Addr) (result smtptalk.Result, known bool) {
	if len(addresses) > 0 {
		return noWay, true
	}
	if addresses, known = r.addresses(ctx, "ip6", domain); len(addresses) > 0 {
		return noWay, true
	}
	return noServer, known
}

// addresses are what the DNS has for host of that network, "ip4" or "ip6", and whether it is
// known. For a mail server it is asked for those of IPv4 alone, so one that never answers the
// other question holds up no email.
func (r *Road) addresses(ctx context.Context, network, host string) (all []netip.Addr, known bool) {
	all, err := r.Names.LookupNetIP(ctx, network, host+".")
	return all, answered(err)
}

// answered is whether the DNS said what there is, which may be nothing: every error but that is
// that nobody said ([mailproof.Resolver]).
func answered(err error) bool {
	var said *net.DNSError
	return err == nil || errors.As(err, &said) && said.IsNotFound && !said.Temporary()
}

// errNoTCP is a [Road.Dial] whose connection can't be handed to another process.
var errNoTCP = errors.New("mailout: Road.Dial gave a connection that is not one of TCP")

// dial connects to the mail server at address.
func (r *Road) dial(ctx context.Context, address string) (*net.TCPConn, error) {
	dial := r.Dial
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			return httpx.DialOffHost(ctx, "tcp4", net.JoinHostPort(address, "25"))
		}
	}
	conn, err := dial(ctx, address)
	if err != nil {
		return nil, err
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		_ = conn.Close()
		return nil, errNoTCP
	}
	return tcp, nil
}

// talk has the email delivered over conn, and where the two servers can't agree on an
// encryption once more over a connection of its own that has none. last is whether this is
// the end of the try: no other server is asked once this one said something of the email or
// its receiver, or could have had it.
func (r *Road) talk(ctx context.Context, conn *net.TCPConn, address string, d smtptalk.Delivery, message []byte, ahead func() error) (result smtptalk.Result, last bool, err error) {
	result, asked, err := carry(message, ahead, func(email io.Reader) (smtptalk.Result, error) {
		d.Message = email
		return r.Carrier.Deliver(ctx, conn, d)
	})
	if err != nil {
		return smtptalk.Result{}, true, err
	}
	if result.EncryptionFailed && !d.Plain && !asked {
		if again, dialErr := r.dial(ctx, address); dialErr == nil {
			d.Plain = true
			return r.talk(ctx, again, address, d, message, ahead)
		}
	}
	return result, asked || result.Outcome == smtptalk.Refused && !aboutUs(result), nil
}

// carry has deliver take the email from behind a [gate], and holds what it says to what can have
// become of that. asked is whether ahead was, so that somebody may have the email.
func carry(message []byte, ahead func() error, deliver func(io.Reader) (smtptalk.Result, error)) (result smtptalk.Result, asked bool, err error) {
	g := newGate(message, ahead)
	result, err = deliver(g)
	asked, whole, refused := g.shut()
	switch {
	case refused != nil:
		return smtptalk.Result{}, asked, refused
	case err != nil && whole && !errors.Is(err, smtptalk.ErrUnfit):
		return smtptalk.Result{Outcome: smtptalk.Unsure, Step: smtptalk.StepMessage}, asked, nil
	case err != nil:
		return smtptalk.Result{}, asked, err
	case !result.Valid(), result.Outcome == smtptalk.Greeted, !whole && (result.Outcome == smtptalk.Delivered || result.Outcome == smtptalk.Unsure):
		return smtptalk.Result{}, asked, errors.New("mailout: the Carrier says what can't have become of an email that it was not given the end of")
	}
	return result, asked, nil
}
