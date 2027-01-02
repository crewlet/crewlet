package reach

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/runtoken"
)

func identityOf(t *testing.T, node, key string) *nodetls.Identity {
	t.Helper()
	id, err := nodetls.New(runtoken.Material{ActiveID: "k1", Keys: []runtoken.KeyMaterial{{ID: "k1", Material: key}}}, node)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

const companyKey = "a key of the company's, long enough"

// fleet is servers that listen on this machine, each under a host's name of its own.
type fleet struct {
	t     *testing.T
	hosts map[string]string
}

func newFleet(t *testing.T) *fleet { return &fleet{t: t, hosts: map[string]string{}} }

// closed is a host where nobody listens.
func (f *fleet) closed(host string) { _ = f.listens(host).Close() }

func (f *fleet) listens(host string) net.Listener {
	f.t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = l.Close() })
	f.hosts[host] = l.Addr().String()
	return l
}

// serves has node answer at host until the test ends.
func (f *fleet) serves(node, host, key string) {
	f.t.Helper()
	l := f.listens(host)
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() {
		defer close(over)
		trial{identity: identityOf(f.t, node, key), own: node}.answer(ctx, l)
	}()
	f.t.Cleanup(func() { cancel(); <-over })
}

// asks is what a server finds of others, which gives up once it has dialled tries times.
func (f *fleet) asks(tries int64, others ...Server) []Answer {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var dialled atomic.Int64
	t := trial{identity: identityOf(f.t, "asks", companyKey), own: "asks", at: func(host string) string {
		if dialled.Add(1) > tries {
			cancel()
		}
		return f.hosts[host]
	}}
	return t.finds(ctx, others)
}

// A SERVER IS REACHED WHERE IT ANSWERS, at each such address, in the order they were given.
//
// Mutation: take the addresses in the order they answer, or only the first of them.
func TestAServerIsReachedAtEachAddressWhereItAnswers(t *testing.T) {
	f := newFleet(t)
	f.serves("b", "b-private", companyKey)
	f.serves("b", "b-public", companyKey)
	f.serves("c", "c-private", companyKey)
	found := f.asks(100, Server{Node: "b", Addresses: []string{"b-private", "b-public"}}, Server{Node: "c", Addresses: []string{"c-private"}})
	if len(found) != 2 || found[0].Node != "b" || !slices.Equal(found[0].At, []string{"b-private", "b-public"}) ||
		found[1].Node != "c" || !slices.Equal(found[1].At, []string{"c-private"}) || found[0].Why != "" {
		t.Fatalf("found %+v", found)
	}
}

// ANOTHER SERVER AT THE ADDRESS IS NOT THE ONE THAT WAS MEANT: a bridge's address leads each machine to itself.
//
// Mutation: take whatever node answers.
func TestAnotherServersAnswerDoesNotCount(t *testing.T) {
	f := newFleet(t)
	f.serves("asks", "bridge", companyKey)
	f.serves("b", "b-private", companyKey)
	found := f.asks(100, Server{Node: "b", Addresses: []string{"bridge", "b-private"}}, Server{Node: "c", Addresses: []string{"bridge"}})
	if !slices.Equal(found[0].At, []string{"b-private"}) {
		t.Errorf("b was reached at %v, want only its own address", found[0].At)
	}
	if len(found[1].At) != 0 || !strings.HasPrefix(found[1].Why, "asks answers at ") {
		t.Errorf("c: %+v, want none and that another one answers there", found[1])
	}
}

// WHOEVER HAS NO KEY OF THE COMPANY'S IS NOBODY'S SERVER, on either end.
//
// Mutation: take a server by its word alone.
func TestAStrangerIsNoServer(t *testing.T) {
	f := newFleet(t)
	f.serves("b", "stranger", "another company's key, long enough")
	if found := f.asks(3, Server{Node: "b", Addresses: []string{"stranger"}}); len(found[0].At) != 0 ||
		!strings.Contains(found[0].Why, "is no server of this company's") {
		t.Errorf("a stranger that calls itself b: %+v", found[0])
	}

	f.serves("b", "b-private", companyKey)
	raw, err := net.Dial("tcp", f.hosts["b-private"])
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	inside := tls.Client(raw, identityOf(t, "stranger", "another company's key, long enough").Client(Protocol))
	if err = inside.Handshake(); err == nil {
		_, err = inside.Read(make([]byte, 1))
	}
	if err == nil {
		t.Error("a stranger was told which node answers")
	}
}

// NOBODY LISTENS AT FIRST: a server that is asked a moment later than the others is found all the same.
//
// Mutation: dial each address once.
func TestAServerThatBeginsLaterIsFound(t *testing.T) {
	f := newFleet(t)
	f.closed("late")
	closed := f.hosts["late"]
	f.serves("b", "b-private", companyKey)
	var dialled atomic.Int64
	late := trial{identity: identityOf(t, "asks", companyKey), own: "asks", at: func(string) string {
		if dialled.Add(1) < 3 {
			return closed
		}
		return f.hosts["b-private"]
	}}
	if found := late.finds(t.Context(), []Server{{Node: "b", Addresses: []string{"late"}}}); !slices.Equal(found[0].At, []string{"late"}) {
		t.Errorf("found %+v, want b once it listens", found[0])
	}
}

// WHERE NO ADDRESS ANSWERS, WHAT IS SAID IS THE LIKELIEST ONE'S, and not that a bridge leads elsewhere.
//
// Mutation: say what the first address said, whatever that is.
func TestWhyAServerIsNotReached(t *testing.T) {
	f := newFleet(t)
	f.serves("asks", "bridge", companyKey)
	f.closed("b-private")
	found := f.asks(6, Server{Node: "b", Addresses: []string{"bridge", "b-private"}})
	if len(found[0].At) != 0 || !strings.Contains(found[0].Why, "connection refused") {
		t.Errorf("found %+v, want that the connection was refused", found[0])
	}
}

// A PORT THAT SOMETHING ELSE HAS is said at once, since no broker could listen there either.
//
// Mutation: try the others all the same.
func TestATakenPort(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := netip.MustParseAddrPort(l.Addr().String()).Port()
	if _, err = Try(t.Context(), identityOf(t, "a", companyKey), "a", int(port), nil); !errors.Is(err, ErrTaken) {
		t.Errorf("Try on a taken port = %v, want ErrTaken", err)
	}
}

// THE ADDRESS THAT COUNTS IS ONE THAT ALL THE OTHERS REACH: one of them alone is not enough.
//
// Mutation: take the first address that anybody reached.
func TestTheAddressThatAllReach(t *testing.T) {
	addresses := []string{"10.0.0.2", "203.0.113.2"}
	one := Answer{Node: "b", At: []string{"10.0.0.2", "203.0.113.2"}}
	two := Answer{Node: "b", At: []string{"203.0.113.2"}}
	for _, c := range []struct {
		answers []Answer
		want    string
	}{
		{[]Answer{one, two}, "203.0.113.2"},
		{[]Answer{one, one}, "10.0.0.2"},
		{[]Answer{one, {Node: "b"}}, ""},
		{nil, ""},
	} {
		if got := Common(addresses, c.answers); got != c.want {
			t.Errorf("Common(%+v) = %q, want %q", c.answers, got, c.want)
		}
	}
}

// A MACHINE SAYS WHERE OTHERS MAY REACH IT, its private networks first, and no address that only it knows itself.
//
// Mutation: say all of them, or in the order the machine has them.
func TestTheAddressesOfAMachine(t *testing.T) {
	var all []netip.Addr
	for _, a := range []string{"127.0.0.1", "::1", "fe80::1", "2001:db8::2", "203.0.113.2", "fd00::2", "10.0.0.2", "::ffff:10.0.0.2", "169.254.1.1"} {
		all = append(all, netip.MustParseAddr(a))
	}
	if got, want := inOrder(all), []string{"10.0.0.2", "fd00::2", "203.0.113.2", "2001:db8::2"}; !slices.Equal(got, want) {
		t.Errorf("inOrder = %v, want %v", got, want)
	}
}
