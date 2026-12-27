package mailserver

import (
	"context"
	"net"
	"net/netip"
	"os"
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
func (s *Server) Prove(ctx context.Context, e mailproof.Envelope, email *os.File) (mailproof.Result, error) {
	var r mailproof.Result
	q := s.questions(e.Client)
	err := s.open(ctx, order{Job: JobProof, Envelope: e}, email, func(ctx context.Context, ch *walled.Channel) error {
		for {
			var said proving
			if err := ch.Receive(ctx, &said); err != nil {
				return err
			}
			if said.Ask == nil {
				var err error
				r, err = said.proof()
				return err
			}
			a, err := q.answer(ctx, said)
			if err == nil {
				err = ch.Send(ctx, a)
			}
			if err != nil {
				return err
			}
		}
	})
	if err != nil {
		return mailproof.Result{}, err
	}
	return r, nil
}

// proof is the result that a process gives, held to what one can be.
func (p proving) proof() (mailproof.Result, error) {
	switch {
	case p.Result == nil || !p.Result.Valid():
		return mailproof.Result{}, lie("it gave a proof that there cannot be")
	case p.Received < 0 || p.Received > mailtext.MaxHeader/len("Received:\r\n"):
		return mailproof.Result{}, lie("it counted more lines than an email can have")
	case p.Received > mostReceived:
		return mailproof.Result{}, &Broken{Job: JobProof, Why: WhyLoops}
	}
	return *p.Result, nil
}

// How long the DNS may take over a proof. A process that waits for it holds one of [atOnce]
// places, and whoever wrote the email chose whose servers are asked.
const (
	// anAnswer is the time for one question: what Go gives a DNS server before it asks the
	// next, where /etc/resolv.conf does not say (resolv.conf(5), timeout). So one server
	// that is silent leaves time for the questions behind it.
	anAnswer = 5 * time.Second
	// allAnswers is the time for all of them together, beyond which nobody has said. RFC
	// 7208 section 4.6.4 would have SPF alone take 20 seconds, but two emails with silent
	// DNS servers would keep every other one waiting for as long.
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
	return &questions{names: s.names, metrics: s.metrics, client: client.Unmap().WithZone(""), left: allAnswers}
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
	case kindTXT, kindMX, kindIP:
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
		case kindIP:
			var records []net.IPAddr
			records, err = q.names.LookupIPAddr(ctx, name)
			for _, r := range records {
				if ip, is := shown(r); is {
					a.IPs = append(a.IPs, ip)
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
// part.
func isAsked(name string) bool {
	return len(name) <= 254 && strings.HasSuffix(name, ".") && !strings.Contains("."+name, "..") &&
		!strings.ContainsFunc(name, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("-_.", r)
		})
}

// shown is an address of an answer, unless it is one from inside a network. The client is on
// the internet, so no such address could prove it. BUT THIS MACHINE'S OWN ARE SHOWN: what an
// SPF record's `exists` is made of answers with one, 127.0.0.2 by RFC 7208's own examples,
// and says yes by that. Salesforce's do, and its mail would else be nobody's.
func shown(record net.IPAddr) (netip.Addr, bool) {
	ip, ok := netip.AddrFromSlice(record.IP)
	ip = ip.Unmap()
	return ip, ok && (ip.IsLoopback() || httpx.Public(ip))
}

// prove is a proof inside its process.
func prove(ctx context.Context, ch *walled.Channel, do order) {
	email, err := whole(ctx, ch, do.Size)
	if err != nil {
		return
	}
	r, err := mailproof.Check(ctx, asks{ch}, do.Envelope, email)
	if err != nil {
		return // the engine has no more time for it
	}
	header, _, _ := mailtext.ReadHeader(email) // one that is broken is in the result
	_ = ch.Send(ctx, proving{Result: &r, Received: len(header.All("Received"))})
}

// asks is the DNS inside the process of a proof, where the engine answers for it.
type asks struct{ ch *walled.Channel }

func (a asks) ask(ctx context.Context, what kind, name string) (answer, error) {
	var said answer
	err := a.ch.Send(ctx, proving{Ask: &question{Kind: what, Name: name}})
	if err == nil {
		err = a.ch.Receive(ctx, &said)
	}
	switch {
	case err != nil || said.Silent:
		return answer{}, &net.DNSError{Err: "nobody said", IsTemporary: true}
	case len(said.Text)+len(said.Hosts)+len(said.IPs) == 0:
		return answer{}, errNone
	}
	return said, nil
}

func (a asks) LookupTXT(ctx context.Context, name string) ([]string, error) {
	said, err := a.ask(ctx, kindTXT, name)
	return said.Text, err
}

func (a asks) LookupAddr(ctx context.Context, addr string) ([]string, error) {
	said, err := a.ask(ctx, kindPTR, addr)
	return said.Text, err
}

func (a asks) LookupMX(ctx context.Context, name string) (records []*net.MX, err error) {
	said, err := a.ask(ctx, kindMX, name)
	for _, h := range said.Hosts {
		records = append(records, &net.MX{Host: h.Name, Pref: h.First})
	}
	return records, err
}

func (a asks) LookupIPAddr(ctx context.Context, name string) (records []net.IPAddr, err error) {
	said, err := a.ask(ctx, kindIP, name)
	for _, ip := range said.IPs {
		records = append(records, net.IPAddr{IP: ip.AsSlice()})
	}
	return records, err
}
