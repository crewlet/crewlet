package boxrun

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// HOW OFTEN A BOX LOOKS at its network for as long as it stands. One found open looks again
// soon, since a cluster's network plugin closes a new pod within a second of its start.
const (
	lookAgain = 10 * time.Second
	lookSoon  = 250 * time.Millisecond
)

// answerWithin is how long whatever must not be reached has to answer. A plugin may drop a
// packet rather than refuse it, so a closed box's look takes all of it. It is long enough
// for two tries: a connection's first packet, lost, is sent again after one second.
const answerWithin = 1500 * time.Millisecond

// closesWithin is how long a box that is open at first has to be closed. A cluster that
// holds it to no policy never closes it.
const closesWithin = 30 * time.Second

// lookedWithin is how old the last look may be as a box is given its run: one of two that
// were due came.
const lookedWithin = 2*lookAgain + answerWithin

// metadata is where the clouds' machines answer with their own access.
const metadata = "169.254.169.254:80"

// watch says what a box finds open of its network, "" for nothing, where unreached must not
// answer: once it has looked, and again until ctx ends or nobody takes it.
type watch func(ctx context.Context, unreached []netip.AddrPort, say func(open string) error)

// watchNetwork is a box's [watch] over its own.
func watchNetwork(ctx context.Context, unreached []netip.AddrPort, say func(open string) error) {
	keepLooking(ctx, func() string { return openNetwork(ctx, unreached) }, say)
}

func keepLooking(ctx context.Context, look func() string, say func(open string) error) {
	for {
		open, rest := look(), lookAgain
		if open != "" {
			rest = lookSoon
		}
		if say(open) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(rest):
		}
	}
}

// openNetwork is what this box has of a network that is open.
//
// IT HAS NO NETWORK, OR ONE THAT NOTHING ANSWERS IN. No interface but the loopback is the
// first. A pod always has another, and what its policy does is seen only by trying: at
// unreached, and at what every pod would reach that has a network, its cluster's API and name
// servers and its machine's metadata service.
func openNetwork(ctx context.Context, unreached []netip.AddrPort) string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "its interfaces could not be read: " + err.Error()
	}
	open := openOf(interfaces)
	if open == "" || len(unreached) == 0 {
		return open
	}
	resolver, err := os.ReadFile("/etc/resolv.conf")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "its name servers could not be read: " + err.Error()
	}
	addresses, names := []string{metadata}, nameServers(string(resolver))
	for _, at := range unreached {
		addresses = append(addresses, at.String())
	}
	if host := os.Getenv("KUBERNETES_SERVICE_HOST"); host != "" {
		addresses = append(addresses, net.JoinHostPort(host, os.Getenv("KUBERNETES_SERVICE_PORT")))
	}
	return firstToAnswer(ctx, append(addresses, names...), names)
}

// openOf names each interface that is up beside the loopback. One that is down
// carries nothing, and a kernel puts a few of those into every new network.
func openOf(interfaces []net.Interface) string {
	var up []string
	for _, i := range interfaces {
		if i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0 {
			up = append(up, i.Name)
		}
	}
	if len(up) == 0 {
		return ""
	}
	return "up in it beside the loopback: " + strings.Join(up, ", ")
}

// nameServers are the addresses that resolver, a resolv.conf, has names asked of.
func nameServers(resolver string) []string {
	var at []string
	for line := range strings.Lines(resolver) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "nameserver" {
			at = append(at, net.JoinHostPort(f[1], "53"))
		}
	}
	return at
}

// firstToAnswer tries all of it at once, each of tcp for a connection and each of names for
// the answer to a name, and says which was the first to answer, "" where none did in time.
func firstToAnswer(ctx context.Context, tcp, names []string) string {
	ctx, cancel := context.WithTimeout(ctx, answerWithin)
	defer cancel()
	first := ""
	var once sync.Once
	var tries sync.WaitGroup
	try := func(network, at string, answers func(net.Conn) bool) {
		tries.Go(func() {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, at)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			// The end of the look reaches a server that says nothing.
			defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
			if answers(conn) {
				once.Do(func() { first = at + " answers in it (" + network + ")" })
				cancel()
			}
		})
	}
	for _, at := range tcp {
		try("tcp", at, func(net.Conn) bool { return true })
	}
	for _, at := range names {
		try("udp", at, func(conn net.Conn) bool {
			_, err := conn.Write(aQuestion())
			if err == nil {
				_, err = conn.Read(make([]byte, 1))
			}
			return err == nil
		})
	}
	tries.Wait()
	return first
}

// aQuestion asks a name server for the address of the API that every cluster has. ANY ANSWER
// WILL DO, one that knows no such name too.
func aQuestion() []byte {
	ask := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0} // one question, to be answered in full
	for label := range strings.SplitSeq("kubernetes.default.svc.cluster.local", ".") {
		ask = append(append(ask, byte(len(label))), label...)
	}
	return append(ask, 0, 0, 1, 0, 1) // its name's end, an address, of the internet
}
