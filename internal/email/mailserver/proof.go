package mailserver

import (
	"context"
	"net"
	"net/netip"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// mostReceived is how many Received lines an email may have, each of which a server wrote
// that it came through: 100, as RFC 5321 section 6.3 has it. One with more goes round in a
// circle.
const mostReceived = 100

// Prove finds out who wrote an email, which came as e says, and what proves it
// ([mailproof.Check]). The email is the whole file, wherever that was read to. An error that
// is no [Broken] is nobody's no: the email may be proven the next time.
//
// CTX HAS TO HAVE AN END. Nothing else ends a process that somebody got into and that neither
// computes nor asks, and it has one of the two places meanwhile.
func (s *Server) Prove(ctx context.Context, e mailproof.Envelope, email *os.File) (mailproof.Result, error) {
	return s.prove(ctx, e, email, s.names)
}

// prove has names answer what the proof asks.
func (s *Server) prove(ctx context.Context, e mailproof.Envelope, email *os.File, names mailproof.Resolver) (mailproof.Result, error) {
	p := proof{dns: s.questions(e.Client)}
	p.dns.names = names
	err := s.open(ctx, order{Job: JobProof, Envelope: e}, email, &p.at, p.hear)
	switch {
	case err != nil:
		return mailproof.Result{}, err
	case p.said.Received > mostReceived:
		return mailproof.Result{}, &Broken{Job: JobProof, Why: WhyLoops}
	}
	return *p.said.Result, nil
}

// proof is the engine's side of one.
type proof struct {
	dns  *questions
	at   place
	said proving // last
}

// hear answers what the process asks, until it has a result.
func (p *proof) hear(ctx context.Context, ch *walled.Channel) error {
	for {
		if err := ch.Receive(ctx, &p.said); err != nil {
			return err
		}
		if p.said.Ask == nil {
			return p.said.proves()
		}
		// Meanwhile the process waits for that, and computes nothing.
		var a answer
		err := p.at.rest(ctx, func() (err error) { a, err = p.dns.answer(ctx, p.said); return err })
		if err == nil {
			err = ch.Send(ctx, a)
		}
		if err != nil {
			return err
		}
	}
}

// proves is a lie unless p has a result that there can be.
func (p proving) proves() error {
	switch {
	case p.Result == nil || !p.Result.Valid():
		return lie("it gave a proof that there cannot be")
	case p.Received < 0 || p.Received > mailtext.MaxHeader/len("Received:\r\n"):
		return lie("it counted more lines than an email can have")
	}
	return nil
}

// How long the DNS may take over a proof, whose writer chose whose servers are asked.
const (
	// anAnswer is the time for one question: two DNS servers of this machine's can be asked,
	// one after the other ([aServer]). It is half of all the time there is, so one domain
	// whose servers are silent leaves time for the questions behind it.
	anAnswer = 5 * time.Second
	// allAnswers is the time for all of them together, beyond which nobody has said. RFC
	// 7208 section 4.6.4 would have SPF alone take 20 seconds. But whoever brought the email
	// waits meanwhile, and there is more to do with it than this.
	allAnswers = 10 * time.Second
)

// questions asks the DNS for the process of one proof, and holds it to what a proof asks.
// THE PROCESS IS NOT TO LOOK AROUND: neither whoever wrote an SPF record nor whoever got into
// the process learns from here what is in the company's own network.
type questions struct {
	names   mailproof.Resolver
	metrics *metrics.Recorder
	client  netip.Addr
	asked   int
	left    time.Duration
}

func (s *Server) questions(client netip.Addr) *questions {
	return &questions{names: s.names, metrics: s.metrics, client: client.Unmap(), left: allAnswers}
}

// answer answers what a process asks. An error is what no proof asks.
func (q *questions) answer(ctx context.Context, said proving) (answer, error) {
	if q.asked++; q.asked > mailproof.MaxQuestions {
		return answer{}, lie("it asked more than " + strconv.Itoa(mailproof.MaxQuestions) + " questions")
	}
	if said.Result != nil || said.Received != 0 {
		return answer{}, lie("it asked and answered at once")
	}
	name := said.Ask.Name
	ctx, cancel := context.WithTimeout(ctx, min(anAnswer, q.left))
	defer cancel()
	began := time.Now()
	var a answer
	var err error
	switch said.Ask.Kind {
	case kindPTR:
		if at, bad := netip.ParseAddr(name); bad != nil || at != q.client {
			return answer{}, lie("it asked for the names of an address that is not the client's")
		}
		a.Text, err = q.names.LookupAddr(ctx, name)
	case kindTXT, kindMX, kindIP4, kindIP6:
		if !isAsked(name) {
			return answer{}, lie("it asked for what is no name")
		}
		switch said.Ask.Kind {
		case kindTXT:
			a.Text, err = q.names.LookupTXT(ctx, name)
		case kindMX:
			var records []*net.MX
			records, err = q.names.LookupMX(ctx, name)
			for _, r := range records {
				a.Hosts = append(a.Hosts, host{Name: r.Host, First: r.Pref})
			}
		case kindIP4, kindIP6:
			var records []netip.Addr
			records, err = q.names.LookupNetIP(ctx, string(said.Ask.Kind), name)
			for _, ip := range records {
				if may, is := shown(ip); is {
					a.IPs = append(a.IPs, may)
				}
			}
		}
	default:
		return answer{}, lie("it asked for a kind of record that there is not")
	}
	q.left -= time.Since(began)
	how := "records"
	switch {
	case isSilence(err), a.long():
		a, how = answer{Silent: true}, "silence"
	case len(a.Text)+len(a.Hosts)+len(a.IPs) == 0:
		how = "none"
	}
	q.metrics.Add(metrics.EmailDNSQuestions, 1, metrics.Attrs{"kind": string(said.Ask.Kind), "outcome": how})
	return a, nil
}

// maxNames is how long the names of one answer may be together: as long as a DNS message, in
// which a name is written out once however often it stands there. So a stranger's could
// be written out to more than a process is sent at once ([walled.MaxMessage]).
const maxNames = 64 << 10

// long is whether the names in an answer are too long to hand on.
func (a answer) long() bool {
	n := 0
	for _, text := range a.Text {
		n += len(text)
	}
	for _, h := range a.Hosts {
		n += len(h.Name)
	}
	return n > maxNames
}

// isAsked is whether name is as mailproof asks for one: in lower case, with a dot behind each
// part, and no longer than a name can be (253 characters by RFC 1035, and that last dot).
func isAsked(name string) bool {
	return len(name) <= 254 && strings.HasSuffix(name, ".") && !strings.Contains("."+name, "..") &&
		!strings.ContainsFunc(name, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("-_.", r)
		})
}

// shown is an address of an answer, unless it is one from inside a network. The client is on
// the internet, so no such address could prove it. BUT THIS MACHINE'S OWN ARE SHOWN: a list
// that an SPF record asks with `exists` says yes by any address, and most take one from
// 127.0.0.0/8 for that, as RFC 7208 does in its appendix. Cisco's and Salesforce's do, and all
// mail that is proven by those would else be nobody's.
func shown(ip netip.Addr) (netip.Addr, bool) {
	ip = ip.Unmap()
	return ip, ip.IsLoopback() || httpx.Public(ip)
}

// prove is a proof inside its process.
func prove(ctx context.Context, ch *walled.Channel, do order) {
	email, err := whole(ctx, ch, do.Size)
	if err != nil {
		return
	}
	r, err := mailproof.Check(ctx, asks(func(ctx context.Context, q question) (a answer, err error) {
		// Others work on their emails while this one waits ([place.rest]), so what this took to
		// compute goes back to the machine first: up to 250 MiB, of an email of 25 MB.
		debug.FreeOSMemory()
		if err = ch.Send(ctx, proving{Ask: &q}); err == nil {
			err = ch.Receive(ctx, &a)
		}
		return a, err
	}), do.Envelope, email)
	if err != nil {
		return // the engine has no more time for it
	}
	header, _, _ := mailtext.ReadHeader(email) // one that is broken is in the result
	_ = ch.Send(ctx, proving{Result: &r, Received: len(header.All("Received"))})
}

// asks is the DNS inside the process of a proof: a question to the engine, and its answer.
type asks func(context.Context, question) (answer, error)

func (a asks) of(ctx context.Context, what kind, name string) (answer, error) {
	said, err := a(ctx, question{Kind: what, Name: name})
	switch {
	case err != nil || said.Silent:
		return answer{}, &net.DNSError{Err: "nobody said", IsTemporary: true}
	case len(said.Text)+len(said.Hosts)+len(said.IPs) == 0:
		return answer{}, errNone
	}
	return said, nil
}

func (a asks) LookupTXT(ctx context.Context, name string) ([]string, error) {
	said, err := a.of(ctx, kindTXT, name)
	return said.Text, err
}

func (a asks) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	said, err := a.of(ctx, kindPTR, addr)
	return said.Text, err
}

func (a asks) LookupMX(ctx context.Context, name string) (records []*net.MX, err error) {
	said, err := a.of(ctx, kindMX, name)
	for _, h := range said.Hosts {
		records = append(records, &net.MX{Host: h.Name, Pref: h.First})
	}
	return records, err
}

func (a asks) LookupNetIP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	said, err := a.of(ctx, kind(network), name)
	return said.IPs, err
}
