// Package reach tells whether servers that are to keep a company's data together reach one another: each one each
// other one, at the port that their brokers will use, and at which address.
//
// ALL OF THEM TRY AT ONCE. Each listens at the port for a few seconds and dials the others meanwhile, before any of them
// has a broker there ([Try]). A look from one server alone would say nothing of the other ways, and a firewall often lets
// one pass and not the other.
//
// AN ADDRESS COUNTS ONLY IF THE RIGHT SERVER ANSWERS THERE. Who dials is shown a certificate of the company's
// (internal/nodetls) and told inside it which node that is: the address of a container bridge is the same on every machine,
// and leads each of them to itself.
//
// IT SAYS WHAT IT FOUND AND CHOOSES NOTHING. Which of its addresses a server is to be reached at is for whoever has
// every server's answer ([Common]).
package reach

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/nodetls"
)

// Protocol is what the two ends of a try name in the TLS hello, so that nothing else takes one for a link of its own.
const Protocol = "crewlet-reach/1"

const (
	// Window is how long a server listens and tries. The servers are asked at the same moment over links that they have
	// already, so they begin within a round trip of each other, and a packet that was lost is sent again after one and after
	// three seconds.
	Window = 5 * time.Second

	// again is the pause before an address is dialled anew where nobody listened yet.
	again = 200 * time.Millisecond

	// MaxAddresses is how many addresses of one server are tried: a machine with a bridge for each of many containers has
	// more, and those come last ([Addresses]).
	MaxAddresses = 16

	// nameMax bounds the line that tells which node answers.
	nameMax = 512

	// visitors is how many callers are answered at once. Strangers reach the port too, and are turned away by TLS.
	visitors = 64
)

// ErrTaken is a port that something else on the machine has.
var ErrTaken = errors.New("reach: the port is taken on this machine")

// Server is one of them, with where it may be reached: hosts without a port, the likelier first.
type Server struct {
	Node      string   `json:"node"`
	Addresses []string `json:"addresses"`
}

// Answer is what one server found of another.
type Answer struct {
	Node string `json:"node"`
	// At are the addresses where that one answered, in the order they were given.
	At []string `json:"at"`
	// Why is, where it answered at none, what the likeliest of them said.
	Why string `json:"why,omitempty"`
}

// Try has the node called own listen at port and dial each of others there, for as long as [Window], and is what it
// found of each of others, in their order. NEVER SOONER: whether the others have reached this one is theirs to say.
func Try(ctx context.Context, identity *nodetls.Identity, own string, port int, others []Server) ([]Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, Window)
	defer cancel()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort("", strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTaken, err)
	}
	t := trial{identity: identity, own: own, at: func(host string) string { return net.JoinHostPort(host, strconv.Itoa(port)) }}
	var answering sync.WaitGroup
	answering.Go(func() { t.answer(ctx, listener) })
	out := t.finds(ctx, others)
	<-ctx.Done()
	answering.Wait()
	return out, nil
}

// trial is one server's part of a try, and at where a host of another one is dialled.
type trial struct {
	identity *nodetls.Identity
	own      string
	at       func(host string) string
}

// finds is what it finds of each of others before ctx ends.
func (t trial) finds(ctx context.Context, others []Server) []Answer {
	out := make([]Answer, len(others))
	var all sync.WaitGroup
	for i, other := range others {
		addresses := other.Addresses[:min(len(other.Addresses), MaxAddresses)]
		whys := make([]error, len(addresses))
		out[i] = Answer{Node: other.Node, At: []string{}}
		all.Go(func() {
			var each sync.WaitGroup
			for at, address := range addresses {
				each.Go(func() { whys[at] = t.reaches(ctx, address, other.Node) })
			}
			each.Wait()
			for at, why := range whys {
				if why == nil {
					out[i].At = append(out[i].At, addresses[at])
				}
			}
			if len(out[i].At) == 0 {
				out[i].Why = likeliest(whys)
			}
		})
	}
	all.Wait()
	return out
}

// answer tells every caller that proves to be a node's which node this is, until ctx ends.
func (t trial) answer(ctx context.Context, listener net.Listener) {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	var callers sync.WaitGroup
	defer callers.Wait()
	free := make(chan struct{}, visitors)
	for {
		raw, err := listener.Accept()
		switch {
		case ctx.Err() != nil:
			if err == nil {
				_ = raw.Close()
			}
			return
		case err != nil:
			pause(ctx, again) // As of a process without a file to spare, which may have one soon.
			continue
		}
		select {
		case free <- struct{}{}:
		default:
			_ = raw.Close()
			continue
		}
		callers.Go(func() {
			defer func() { <-free }()
			defer context.AfterFunc(ctx, func() { _ = raw.Close() })()
			defer raw.Close()
			inside := tls.Server(raw, t.identity.Server(Protocol))
			if inside.HandshakeContext(ctx) == nil {
				_, _ = inside.Write([]byte(t.own + "\n"))
				_ = inside.CloseWrite()
			}
		})
	}
}

// reaches is nil once the node called name answers at host, and else what came of the last try before ctx ended, or what
// no other try can change.
func (t trial) reaches(ctx context.Context, host, name string) error {
	var last error
	for {
		err := t.once(ctx, t.at(host), name)
		var wrong *OtherNode
		if err == nil || errors.As(err, &wrong) {
			return err
		}
		if ctx.Err() == nil || last == nil {
			last = err // NOT THE ONE THAT THE END CUT SHORT, which says only that.
		}
		if !pause(ctx, again) {
			return last
		}
	}
}

// OtherNode is an address where another node of the company answers.
type OtherNode struct{ Address, Node string }

func (o *OtherNode) Error() string { return fmt.Sprintf("%s answers at %s", o.Node, o.Address) }

func (t trial) once(ctx context.Context, address, name string) error {
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	defer raw.Close()
	defer context.AfterFunc(ctx, func() { _ = raw.Close() })()
	inside := tls.Client(raw, t.identity.Client(Protocol))
	if err = inside.HandshakeContext(ctx); err != nil {
		return fmt.Errorf("what answers at %s is no server of this company's: %w", address, err)
	}
	line, err := bufio.NewReaderSize(inside, nameMax).ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("the server at %s didn't say which it is: %w", address, err)
	}
	if said := strings.TrimSuffix(string(line), "\n"); said != name {
		return &OtherNode{Address: address, Node: said}
	}
	return nil
}

// pause waits for d, and reports whether ctx still goes on.
func pause(ctx context.Context, d time.Duration) bool {
	wait := time.NewTimer(d)
	defer wait.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wait.C:
		return true
	}
}

// likeliest is what the first address said, or the first that wasn't answered by another node: a bridge's address says
// nothing of why the server isn't reached.
func likeliest(whys []error) string {
	said := ""
	for _, why := range whys {
		var wrong *OtherNode
		switch {
		case why == nil:
		case !errors.As(why, &wrong):
			return why.Error()
		case said == "":
			said = why.Error()
		}
	}
	return said
}

// Common is the first of a server's addresses at which every one of answers, each another server's of it, reached it, and ""
// for none.
func Common(addresses []string, answers []Answer) string {
	for _, address := range addresses {
		if len(answers) > 0 && !slices.ContainsFunc(answers, func(a Answer) bool { return !slices.Contains(a.At, address) }) {
			return address
		}
	}
	return ""
}

// Addresses are where this machine may be reached, the likelier first: of its private networks before the public ones, since
// servers that share one should keep to it, and IPv4 before IPv6. NONE THAT ONLY THE MACHINE ITSELF KNOWS: loopback, and what is
// good on one cable alone.
func Addresses() ([]string, error) {
	on, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("reach: read this machine's addresses: %w", err)
	}
	found := make([]netip.Addr, 0, len(on))
	for _, each := range on {
		if prefix, err := netip.ParsePrefix(each.String()); err == nil {
			found = append(found, prefix.Addr())
		}
	}
	return inOrder(found), nil
}

func inOrder(found []netip.Addr) []string {
	found = slices.DeleteFunc(slices.Clone(found), func(a netip.Addr) bool { return !a.Unmap().IsGlobalUnicast() })
	rank := func(a netip.Addr) int {
		at := 0
		if !a.Unmap().IsPrivate() {
			at = 2
		}
		if !a.Unmap().Is4() {
			at++
		}
		return at
	}
	slices.SortStableFunc(found, func(a, b netip.Addr) int { return rank(a) - rank(b) })
	out := make([]string, 0, len(found))
	for _, a := range found {
		if said := a.Unmap().String(); !slices.Contains(out, said) {
			out = append(out, said)
		}
	}
	return out
}
