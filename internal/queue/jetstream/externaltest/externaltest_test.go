package externaltest_test

import (
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// A RESTART CHANGES THE LIMIT AND NOTHING ELSE A RUNNING CLIENT DEPENDS ON.
//
// The suites stage a server that CHANGED under a running node: the same client
// on the same address with the same streams, only max_payload moved, and
// Restart returns only once the client reads the new limit, which it refuses
// messages against. A fresh store would drop the node's streams; returning when
// the server is up would leave a case a client holding the old limit.
//
// Mutation: a new store turns the stream row red; returning without waiting
// for the client turns the limit row red; keeping the last limit where the
// restart states none turns the last red.
func TestARestartChangesTheLimitAndKeepsTheStreams(t *testing.T) {
	t.Parallel()
	const before, after = 8 << 20, 2 << 20
	srv := externaltest.Start(t, before)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	if got := nc.MaxPayload(); got != before {
		t.Fatalf("the server announces a max_payload of %d, want %d", got, before)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "KEPT", Subjects: []string{"kept.>"}, Storage: jetstream.FileStorage,
	}); err != nil {
		t.Fatalf("create a stream: %v", err)
	}

	srv.Restart(after, nc)
	if got := nc.MaxPayload(); got != after {
		t.Errorf("after a restart announcing %d the client reads %d", after, got)
	}
	if _, err := js.Stream(t.Context(), "KEPT"); err != nil {
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Errorf("a stream provisioned before the restart is gone after it")
		} else {
			t.Errorf("look the stream up after the restart: %v", err)
		}
	}

	srv.Restart(0, nc)
	if got := nc.MaxPayload(); got != server.MAX_PAYLOAD_SIZE {
		t.Errorf("a restart with no limit of its own reads %d, want nats-server's "+
			"default %d", got, server.MAX_PAYLOAD_SIZE)
	}
}

// A RESTART WAITS FOR A CLIENT THAT HEARS LATE THAT ITS SERVER IS GONE.
//
// Until its read loop meets the closed socket a client says it is connected, at
// the limit it last read. A Restart to the same limit that asked it only that
// came back on the old connection, and the case's next request was lost with
// it. Staged by a socket that holds the close back until the restarted server,
// up only once the old one is gone, answers another client with its account's
// limit, the last thing Restart states before it waits. The late client then
// dials at the library's own two seconds, long after one that heard at once.
//
// Mutation: wait until a client says it is connected and reads the limit, and
// the first row goes red; wait for the first client alone, and the second does.
func TestARestartWaitsForAClientThatHearsLateItsServerIsGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside bool
	}{
		{"the only client", false},
		{"beside one that hears at once", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := externaltest.Start(t, 0)
			gone := make(chan struct{})
			hear := sync.OnceFunc(func() { close(gone) })
			late := client(t, srv, nats.SetCustomDialer(dialFunc(func(network, address string) (net.Conn, error) {
				conn, err := (&net.Dialer{}).DialContext(t.Context(), network, address)
				if err != nil {
					return nil, err
				}
				return &lateConn{Conn: conn, gone: gone}, nil
			})))
			t.Cleanup(hear)
			clients := []*nats.Conn{late}
			if tc.beside {
				clients = []*nats.Conn{client(t, srv, nats.ReconnectWait(20*time.Millisecond)), late}
			}

			url := srv.URL()
			var up sync.WaitGroup
			t.Cleanup(up.Wait)
			srv.RestartAfter(0, func(string) {
				up.Go(func() {
					defer hear()
					awaitLimited(t, url)
				})
			}, clients[0], clients[1:]...)
			for i, nc := range clients {
				if nc.Stats().Reconnects == 0 {
					t.Errorf("the restart came back with client %d of %d still on the "+
						"connection the old server closed", i+1, len(clients))
				}
			}
		})
	}
}

// client is a client of srv.
func client(t *testing.T, srv *externaltest.Server, opts ...nats.Option) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(srv.URL(), append(opts, nats.Token(externaltest.Token))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// awaitLimited returns once the server at url, down as it is called, answers
// that its account is limited, or the case is over.
func awaitLimited(t *testing.T, url string) {
	nc, err := nats.Connect(url, nats.Token(externaltest.Token), nats.RetryOnFailedConnect(true),
		nats.ReconnectWait(20*time.Millisecond), nats.MaxReconnects(-1))
	if err != nil {
		t.Errorf("connect to the restarted server: %v", err)
		return
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Errorf("jetstream: %v", err)
		return
	}
	for t.Context().Err() == nil {
		info, err := js.AccountInfo(t.Context())
		if err == nil && info.Limits.MaxStore == brokertest.StoreMaxBytes {
			return
		}
	}
}

// dialFunc is a nats.CustomDialer that is a function.
type dialFunc func(network, address string) (net.Conn, error)

func (d dialFunc) Dial(network, address string) (net.Conn, error) { return d(network, address) }

// lateConn tells its reader the socket failed only once gone is closed.
type lateConn struct {
	net.Conn
	gone <-chan struct{}
}

func (c *lateConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		<-c.gone
	}
	return n, err
}

// A RELOAD CHANGES THE RUNNING SERVER AND LEAVES ITS CLIENTS WHERE THEY ARE.
//
// The suites stage an operator's LIVE reload, unlike a restart: a connected
// client is not reconnected and learns nothing (nats-server sends no INFO for a
// reloaded max_payload), while a new connection reads the new figure. A Reload
// that restarted would hand a case a reconnected client, and the close for good
// the case stages would never happen. The client finishes its handshake first,
// since that INFO carries a reload landing before it.
//
// Mutation: Reload as stop and start turns the reconnect row red; building the
// set from scratch is refused as unreloadable; dropping the round trip turns
// the limit row red whenever the reload beats the INFO.
func TestAReloadChangesTheServerAndNotItsClients(t *testing.T) {
	t.Parallel()
	const before, after = 8 << 20, 2 << 20
	srv := externaltest.Start(t, before)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	// Finished before the reload, which otherwise can reach the client in
	// the INFO ending its handshake.
	if err := nc.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("finish the handshake: %v", err)
	}

	srv.Reload(after)

	if err := nc.FlushTimeout(5 * time.Second); err != nil {
		t.Fatalf("a round trip after the reload: %v", err)
	}
	if nc.Reconnects != 0 {
		t.Errorf("the client reconnected %d time(s) across a reload: it was a "+
			"restart, and the client has read the new limit", nc.Reconnects)
	}
	if got := nc.MaxPayload(); got != before {
		t.Errorf("the connected client reads %d after a reload to %d, want the "+
			"%d it was told when it connected", got, after, before)
	}
	fresh, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatalf("connect after the reload: %v", err)
	}
	t.Cleanup(fresh.Close)
	if got := fresh.MaxPayload(); got != after {
		t.Errorf("a connection opened after the reload reads %d, want the "+
			"reloaded %d", got, after)
	}
}

// A RESTART AS ANOTHER CONFIGURATION IS THAT CONFIGURATION, ON THE SAME ADDRESS.
//
// What the suites that use it stage is a server that stopped admitting a
// running client — its credentials rotated — so the restarted server has to be
// at the address the client is reconnecting to, and has to be the new
// configuration rather than the one Start was given, or the client is simply
// admitted again and the case stages nothing.
//
// Mutation: restart from Start's configuration and the old credential is
// admitted; restart on a fresh port and the new one finds nobody.
func TestARestartAsAnotherConfigurationIsThatConfiguration(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, 8<<20, func(o *server.Options) { o.Authorization = "before" })
	url := srv.URL()

	srv.RestartAs(func(o *server.Options) { o.Authorization = "after" })

	if srv.URL() != url {
		t.Fatalf("the restarted server is at %s, not %s where its clients reconnect",
			srv.URL(), url)
	}
	if nc, err := nats.Connect(url, nats.Token("before")); err == nil {
		nc.Close()
		t.Error("the restarted server admits the credential it was rotated away from")
	}
	nc, err := nats.Connect(url, nats.Token("after"))
	if err != nil {
		t.Fatalf("the restarted server refuses the credential it was configured with: %v", err)
	}
	nc.Close()
}

// A SERVER AUTHENTICATES UNLESS A CASE SAYS IT DOES NOT.
//
// The engine refuses an external server that authenticates nobody, so a
// fixture that started one by default would hand every suite a broker its dial
// refuses: the default is [externaltest.Token], and an anonymous server is
// what a case asks for by name, with [externaltest.Anonymous].
//
// Mutation: drop the default Authorization and the default server admits a
// client presenting nothing; apply the default after the configures and the
// Anonymous server still requires the token.
func TestAServerRequiresTheFixtureTokenUnlessStartedAnonymous(t *testing.T) {
	t.Parallel()
	byDefault := externaltest.Start(t, 0)
	if nc, err := nats.Connect(byDefault.URL()); err == nil {
		nc.Close()
		t.Error("a server started with no configure admits a client presenting nothing")
	}
	nc, err := nats.Connect(byDefault.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatalf("a server started with no configure refuses externaltest.Token: %v", err)
	}
	if !nc.AuthRequired() {
		t.Error("a server started with no configure announces auth_required false")
	}
	nc.Close()

	anonymous := externaltest.Start(t, 0, externaltest.Anonymous)
	nc, err = nats.Connect(anonymous.URL())
	if err != nil {
		t.Fatalf("a server started Anonymous refuses a client presenting nothing: %v", err)
	}
	if nc.AuthRequired() {
		t.Error("a server started Anonymous announces auth_required")
	}
	nc.Close()
}

// A SERVER WHOSE STREAMS RESERVE ITS ACCOUNT'S WHOLE LIMIT STILL RESTARTS
// LIMITED.
//
// A restarted server recovers its streams before its account's limit is stated
// again, and nats-server weighs the limit on top of what they reserve. So a
// cap that admitted the limit on a fresh server refused it once the suite had
// spent it, and the restart failed on the harness rather than on the case.
// Then the account reads back the same limit, as a node would read it.
//
// Mutation: lower the server's cap to twice the limit and the restart is
// refused; leave the restarted server unlimited and the account reads -1.
func TestAServerSpentToItsLimitRestartsLimited(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, 0)
	nc, err := nats.Connect(srv.URL(), nats.Token(externaltest.Token))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "SPENT", Subjects: []string{"spent.>"}, Storage: jetstream.FileStorage,
		MaxBytes: brokertest.StoreMaxBytes,
	}); err != nil {
		t.Fatalf("reserve the account's whole limit: %v", err)
	}

	srv.Restart(0, nc)
	info, err := js.AccountInfo(t.Context())
	if err != nil {
		t.Fatalf("account info after the restart: %v", err)
	}
	if got := info.Limits.MaxStore; got != brokertest.StoreMaxBytes {
		t.Errorf("after a restart the account's file-store limit reads %d, want %d",
			got, brokertest.StoreMaxBytes)
	}
}
