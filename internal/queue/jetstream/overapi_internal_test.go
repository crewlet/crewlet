package jetstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// identityOf is node's, with the key given.
func identityOf(t *testing.T, node, key string) *nodetls.Identity {
	t.Helper()
	id, err := nodetls.New(runtoken.OneKey("k1", key), node)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// apiOf serves links to whoever has the key given, as the API of a member does that broker leads to, and gives the
// address of it.
func apiOf(t *testing.T, key string, broker func(context.Context) (net.Conn, error)) string {
	t.Helper()
	links := fleetlink.NewServer(identityOf(t, "member", key), broker)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
		links.Take(w, r, r.RemoteAddr)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A LEAF THAT KNOWS A MEMBER'S API ALONE JOINS THE FLEET: both of its links go over it, and each is made anew
// when it ends. The member says nowhere that its broker listens, for this alone, on the host's loopback.
//
// Mutants: the lease link dialled past the tunnel, which finds nobody at the address that stands for the API; the
// lease link counted in the meter; the listener advertised; the leaf told of it.
func TestALeafJoinsOverTheAPIOfAMember(t *testing.T) {
	t.Parallel()
	cfg := testTimings(Config{FleetAuth: testFleetAuth()})
	memberCfg := cfg
	memberCfg.ServerName, memberCfg.LeavesOverAPI = "member", true
	memberCfg.StoreDir, memberCfg.StoreMaxBytes = brokertest.TempDir(t), brokertest.StoreMaxBytes
	member := startTestServer(t, memberCfg)
	api := apiOf(t, "ours", member.DialLeafListener)

	leafCfg := cfg
	leafCfg.ServerName, leafCfg.LeafURLs, leafCfg.Identity = "leaf", []string{api}, identityOf(t, "leaf", "ours")
	leaf := startTestServer(t, leafCfg)
	for link, await := range map[string]func(context.Context) error{
		"data": leaf.AwaitLeafReady, "lease": leaf.AwaitLeaseLink,
	} {
		if err := await(t.Context()); err != nil {
			t.Fatalf("the %s link over the member's API: %v", link, err)
		}
	}
	if to := leaf.LeaseLinkTo(); to != "member" {
		t.Errorf("the lease link is to %q, want the member", to)
	}
	varz, err := member.embedded.ns.Varz(nil)
	if err != nil {
		t.Fatal(err)
	}
	if varz.LeafNode.Host != "127.0.0.1" {
		t.Errorf("the member's leaf listener is on %q, want the host's loopback", varz.LeafNode.Host)
	}
	if on := openListeners(member.embedded.ns, false, true); on != fmt.Sprintf("leaf 127.0.0.1:%d (this host only)",
		member.LeafPort()) {
		t.Errorf("the member's log says that it listens on %q", on)
	}

	up, err := leaf.Conn()
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	down, err := member.Conn()
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	if _, err := down.Subscribe("over.the.api", func(m *nats.Msg) { _ = m.Respond(m.Data) }); err != nil {
		t.Fatal(err)
	}
	if err := down.Flush(); err != nil {
		t.Fatal(err)
	}
	// RANDOM, for the meter below: nats-server compresses a link whose round trip takes over 10 ms, as on a busy
	// machine.
	said := incompressible(t, 200<<10)
	echoed := func() bool {
		m, err := up.Request("over.the.api", said, time.Second)
		return err == nil && bytes.Equal(m.Data, said)
	}
	until(t, "a request answered over the member's API", echoed)

	// THE METER READS THE DATA LINK, by what the member says that its broker has taken.
	meter := leaf.embedded.linkMeter()
	if held := meter.heldSockets(); held != 1 {
		t.Errorf("the meter counts %d connections, want the data link's alone", held)
	}
	until(t, "the meter to read what the member has taken and sent", func() bool {
		acked, read := meter.Carried()
		return acked >= uint64(len(said)) && read >= uint64(len(said))
	})

	opened := meter.Opened()
	leafz, err := member.embedded.ns.Leafz(nil)
	if err != nil || len(leafz.Leafs) != 2 {
		t.Fatalf("the member holds %+v, %v; want the leaf's two links", leafz, err)
	}
	for _, l := range leafz.Leafs {
		if err := member.embedded.ns.DisconnectClientByID(l.ID); err != nil {
			t.Fatal(err)
		}
	}
	until(t, "both links made anew", func() bool {
		return meter.Opened() > opened && leaf.LeaseLinkTo() == "member" && echoed()
	})
}

// WHAT A LEAF'S LIST NAMES IS WHAT ITS TUNNEL DIALS: a member by its leaf listener, or by its API. Nats-server is
// given neither the API's name to look up nor anybody else's listener, and its log has the address.
//
// Mutants: an API's address handed to it as it is; the same stand-in for two; discovery left on; the log left as it
// is.
func TestAListNamesMembersByTheirListenerOrTheirAPI(t *testing.T) {
	t.Parallel()
	both := Config{ServerName: "leaf", FleetAuth: testFleetAuth(), Identity: identityOf(t, "leaf", "ours"), LeafURLs: []string{
		"https://crewlet.example.com", " nats-leaf://member-1.example.com:7422 ", "http://10.0.0.7:8080/company",
	}}
	opts, _, err := embeddedOptions(both, authFor(t, both))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range opts.LeafNode.Remotes {
		var hosts []string
		for _, u := range r.URLs {
			hosts = append(hosts, u.Host)
		}
		want := []string{"192.0.2.1:1", "member-1.example.com:7422", "192.0.2.1:3"}
		if !slices.Equal(hosts, want) || !r.IgnoreDiscoveredServers {
			t.Errorf("the link in account %q dials %v, and others that it hears of: %v; want %v alone",
				r.LocalAccount, hosts, !r.IgnoreDiscoveredServers, want)
		}
	}
	tun, err := startTunnel(t.Context(), both, newDeath())
	if err != nil {
		t.Fatal(err)
	}
	defer tun.close()
	for member, api := range map[string]string{
		"192.0.2.1:1": "https://crewlet.example.com", "192.0.2.1:3": "http://10.0.0.7:8080/company",
		"member-1.example.com:7422": "",
	} {
		if got := tun.apis[member]; got != api {
			t.Errorf("the tunnel takes %s for the API at %q, want %q", member, got, api)
		}
	}

	var said bytes.Buffer
	l := newNATSLogger(both, newDeath(), nil)
	l.log = slog.New(slog.NewJSONHandler(&said, nil))
	l.Warnf("Error trying to connect as leafnode to remote server %q (attempt %v): %v", "192.0.2.1:3", 1, "refused")
	if line := decode(t, &said)["detail"]; line !=
		`Error trying to connect as leafnode to remote server "http://10.0.0.7:8080/company" (attempt 1): refused` {
		t.Errorf("the log says %q, want it to name the address", line)
	}

	direct := both
	direct.LeafURLs = both.LeafURLs[1:2]
	if opts, _, err = embeddedOptions(direct, authFor(t, direct)); err != nil {
		t.Fatal(err)
	}
	for _, r := range opts.LeafNode.Remotes {
		if r.IgnoreDiscoveredServers {
			t.Errorf("the link in account %q hears of no other member's listener", r.LocalAccount)
		}
	}
}

// A LEAF THAT HAS NOTHING TO PROVE ITSELF WITH DIALS NO API, and its start says so. One whose list names listeners
// alone needs nothing for them.
//
// Mutants: a list with an API taken all the same; a list without one refused too.
func TestALeafThatCannotProveItselfDialsNoAPI(t *testing.T) {
	t.Parallel()
	listener := "nats-leaf://member-1.example.com:7422"
	tun, err := startTunnel(t.Context(), Config{LeafURLs: []string{listener, "https://crewlet.example.com"}}, newDeath())
	if !errors.Is(err, ErrNoFleetKeys) {
		t.Errorf("a list that names an API started with %v, want %v", err, ErrNoFleetKeys)
	}
	if err == nil {
		tun.close()
	}
	if tun, err = startTunnel(t.Context(), Config{LeafURLs: []string{listener}}, newDeath()); err != nil {
		t.Fatalf("a list that names a listener alone was refused: %v", err)
	}
	tun.close()
}

// A MEMBER TAKES LEAVES OVER ITS API WITHOUT A LISTENER THAT ANYBODY ELSE REACHES: the file's own where it opens one,
// and otherwise one for this alone. Only a member that keeps what they write takes any.
//
// Mutants: the listener on every interface; the file's listener replaced; advertised.
func TestTheListenerForTheAPIIsThisHostsAlone(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cfg        Config
		host       string
		port       int
		advertises bool
		refused    string
	}{
		"none in the file": {
			cfg: Config{StoreDir: t.TempDir()}, host: "127.0.0.1", port: AnyPort,
		},
		"one in the file": {
			cfg:  Config{StoreDir: t.TempDir(), LeafHost: "10.0.0.5", LeafPort: 7422},
			host: "10.0.0.5", port: 7422, advertises: true,
		},
		"a member that keeps nothing": {refused: "needs a store directory"},
		"a leaf":                      {cfg: Config{LeafURLs: []string{"https://crewlet.example.com"}}, refused: "a leaf opens no leaf listener"},
	} {
		c.cfg.ServerName, c.cfg.FleetAuth, c.cfg.LeavesOverAPI = "a", testFleetAuth(), true
		opts, scratch, err := embeddedOptions(c.cfg, authFor(t, c.cfg))
		removeScratch(scratch)
		if c.refused != "" {
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Errorf("%s: %v; want a refusal that says %q", name, err, c.refused)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if l := opts.LeafNode; l.Host != c.host || l.Port != c.port || l.NoAdvertise == c.advertises {
			t.Errorf("%s: it listens on %q, port %d, advertised: %v; want %q, %d, %v", name, l.Host, l.Port,
				!l.NoAdvertise, c.host, c.port, c.advertises)
		}
	}
}

// WHAT COMES OVER A MEMBER'S API GOES TO THE LISTENER THAT ITS FILE OPENS, where it opens one, and a broker with none
// says so.
//
// Mutants: 127.0.0.1 dialled whatever the file names; a broker with none asked for a connection all the same.
func TestAMembersOwnListenerTakesWhatComesOverItsAPI(t *testing.T) {
	t.Parallel()
	one := "127.0.0.1"
	if runtime.GOOS == "linux" {
		one = "127.0.0.2" // all of 127/8 is this host's there
	}
	for name, c := range map[string]Config{
		"a listener on one address":     {LeafHost: one, LeafPort: AnyPort, LeavesOverAPI: true},
		"a listener on every interface": {LeafPort: AnyPort, LeavesOverAPI: true},
		"none":                          {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.ServerName, c.FleetAuth = "member", testFleetAuth()
			c.StoreDir, c.StoreMaxBytes = brokertest.TempDir(t), brokertest.StoreMaxBytes
			conn, err := startTestServer(t, testTimings(c)).DialLeafListener(t.Context())
			if c.LeafPort == 0 {
				if err == nil || !strings.Contains(err.Error(), "no broker that other nodes' leaves join") {
					t.Errorf("a broker without a leaf listener was asked for a connection to one: %v, want it to say so", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			// A leaf listener speaks first.
			greeting := make([]byte, len("INFO {"))
			if _, err := io.ReadFull(conn, greeting); err != nil || string(greeting) != "INFO {" {
				t.Errorf("it was greeted with %q, %v; want a broker's INFO", greeting, err)
			}
		})
	}
}

// EVERY MEMBER THAT TOOK NO LINK IS NAMED WITH WHY, in the line that the leaf's server logs for it and in what the node says
// when it gives up. One that is merely down says nothing of the keys that the next one found wrong, and whichever was asked
// last would hide the other.
//
// Mutants: the reason not kept; kept past a dial that the member took; one reason for both links; the last one's alone.
func TestALeafIsToldWhyAnAPITookNoLink(t *testing.T) {
	t.Parallel()
	api := apiOf(t, "a stranger's", func(context.Context) (net.Conn, error) {
		t.Error("a broker was asked for a connection")
		return nil, io.EOF
	})
	tun, err := startTunnel(t.Context(), Config{LeafURLs: []string{api}, Identity: identityOf(t, "leaf", "ours")},
		newDeath())
	if err != nil {
		t.Fatal(err)
	}
	defer tun.close()
	away := awayAt(t)
	otherKeys := fleetlink.ErrOtherKeys.Error()
	for account, link := range map[string]string{"": dataLink, LeaseAccount: leaseLink} {
		if why := tun.refusals(account); why != "" {
			t.Errorf("before its first dial the %s link was refused: %s", link, why)
		}
		_, _, status := connect(t, tun, "192.0.2.1:1", basic(link, tun.pass))
		if !strings.HasPrefix(status, "502") || !strings.Contains(status, api) || !strings.Contains(status, otherKeys) {
			t.Errorf("the %s link was answered %q, want a 502 naming %s and saying %q", link, status, api, otherKeys)
		}
		if _, _, status := connect(t, tun, away, basic(link, tun.pass)); !strings.HasPrefix(status, "502") {
			t.Errorf("a member that is down was reached with %q", status)
		}
		if why := tun.refusals(account); !strings.Contains(why, otherKeys) || !strings.Contains(why, away) {
			t.Errorf("the %s link was refused for %q, want what %s and %s said", link, why, api, away)
		}
	}
	if held := tun.meter.heldSockets(); held != 0 {
		t.Errorf("the meter still counts %d connections, want none", held)
	}
	back, err := net.Listen("tcp", away)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	if _, _, status := connect(t, tun, away, basic(dataLink, tun.pass)); !strings.HasPrefix(status, "200") {
		t.Fatalf("a member that is back was reached with %q", status)
	}
	if data, leases := tun.refusals(""), tun.refusals(LeaseAccount); strings.Contains(data, away) ||
		!strings.Contains(data, otherKeys) || !strings.Contains(leases, away) {
		t.Errorf("once the data link has reached %s again, it was refused for %q, and the lease link for %q; want the "+
			"first without it and the second with it", away, data, leases)
	}
}

// awayAt is an address of this host's at which nobody listens.
func awayAt(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// WHAT STANDS FOR AN API'S ADDRESS IS IN NO LINE OF THE LOG, whether the leaf's server quotes it or not, and the list's
// twelfth isn't taken for its first.
//
// Mutants: only the quoted one replaced; replaced in the list's order.
func TestTheLogNamesEachAPIByItsAddress(t *testing.T) {
	t.Parallel()
	cfg := Config{ServerName: "leaf"}
	for i := range 12 {
		cfg.LeafURLs = append(cfg.LeafURLs, fmt.Sprintf("https://crewlet-%d.example.com", i+1))
	}
	var said bytes.Buffer
	l := newNATSLogger(cfg, newDeath(), nil)
	l.log = slog.New(slog.NewJSONHandler(&said, nil))
	for place, want := range map[int]string{1: "https://crewlet-1.example.com", 12: "https://crewlet-12.example.com"} {
		said.Reset()
		l.Warnf("Leafnode connection closed: %s - Host: 192.0.2.1:%d", "Client Closed", place)
		if line := decode(t, &said)["detail"]; line != "Leafnode connection closed: Client Closed - Host: "+want {
			t.Errorf("of the list's place %d the log says %q, want %q", place, line, want)
		}
	}
}
