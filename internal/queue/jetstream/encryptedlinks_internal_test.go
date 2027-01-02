package jetstream

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// NOBODY ON THE WAY BETWEEN TWO NODES READS A LINK OR ANSWERS IT, on the route port as on the leaf port. What a node sends to
// an address it dials is TLS from the first byte, and it goes no further with whoever holds that address and another
// company's keys, be they under the same id: no credential reaches them. And a listener says nothing to a caller that
// begins with anything else, where a broker without TLS greets everybody.
//
// Mutants: a route, or a leaf link, or either listener without TLS; a leaf listener that greets first; whatever answers believed.
func TestNobodyOnTheWayReadsOrAnswersALink(t *testing.T) {
	t.Parallel()
	impostor := fleetAuthOf(t, runtoken.OneKey(testRing.ActiveID, "another company's material under our key's id"))
	for name, link := range map[string]struct {
		protocol string
		// dials has a node dial the address given, and listens gives the address of a member that takes such links.
		dials   func(t *testing.T, address string)
		listens func(t *testing.T) string
	}{
		"route": {
			protocol: routeProtocol,
			dials: func(t *testing.T, address string) {
				startedBeside(t, "dials", address, StartServer, (*Server).Shutdown)
			},
			listens: func(t *testing.T) string { return loneMember(t).embedded.ns.ClusterAddr().String() },
		},
		"leaf": {
			protocol: leafProtocol,
			dials: func(t *testing.T, address string) {
				startTestServer(t, testTimings(Config{ServerName: "dials", LeafURLs: []string{"nats-leaf://" + address},
					FleetAuth: testFleetAuth()}))
			},
			listens: func(t *testing.T) string {
				member := startTestServer(t, testTimings(Config{ServerName: "listens", LeafHost: "127.0.0.1", LeafPort: AnyPort,
					StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes, FleetAuth: testFleetAuth()}))
				return fmt.Sprintf("127.0.0.1:%d", member.LeafPort())
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			between, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer between.Close()
			link.dials(t, between.Addr().String())
			conn, err := between.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			heard := &overheard{Conn: conn}
			answered := tls.Server(heard, impostor.identity.Link(link.protocol, nil))
			if err := answered.Handshake(); err == nil {
				said := make([]byte, 1<<10)
				n, _ := answered.Read(said)
				t.Errorf("a node took another company's for one of its own, and told it %q", said[:n])
			}
			// The type of a TLS record that holds a handshake, and the version that each begins with (RFC 8446, 5.1).
			if first := heard.said.Bytes(); !bytes.HasPrefix(first, []byte{22, 3}) {
				t.Errorf("a node that dials began with %q, want the hello of TLS", first[:min(len(first), 40)])
			}

			stranger, err := net.Dial("tcp", link.listens(t))
			if err != nil {
				t.Fatal(err)
			}
			defer stranger.Close()
			if _, err := io.WriteString(stranger, "CONNECT {}\r\nPING\r\n"); err != nil {
				t.Fatal(err)
			}
			if told, err := io.ReadAll(stranger); bytes.Contains(told, []byte("INFO")) {
				t.Errorf("a stranger was told %q, %v; want none of what the broker says of itself", told, err)
			}
		})
	}
}

// overheard keeps what the other end of a connection said.
type overheard struct {
	net.Conn
	said bytes.Buffer
}

func (o *overheard) Read(p []byte) (int, error) {
	n, err := o.Conn.Read(p)
	o.said.Write(p[:n])
	return n, err
}
