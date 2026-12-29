package jetstream

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
)

// AN EXTERNAL SERVER THAT DELETES A STREAM IT CANNOT OPEN IS REFUSED, by the
// release it announces and each line's own floor (see releaseFloors), and one
// whose release cannot be read is refused as that.
//
// Mutations: keep one floor, 2.14.10, and 2.15.0 to 2.15.2 are admitted; keep
// 2.15.3 alone and 2.14.10 is refused; order a candidate with its release and
// 2.15.3-RC.1 is admitted; refuse every suffix and 2.16.0-dev is; compare the
// text and 2.9.25 is newer than 2.14; admit what does not parse and the last
// rows are; raise a floor past the embedded server and its row is refused;
// move a floor without releasesNeeded and the refusal names the old one.
func TestAnExternalServerOfAReleaseThatDeletesStreamsIsRefused(t *testing.T) {
	t.Parallel()
	const named = "the NATS server at nats://nats-1.example.com:4222"
	const deletes, unreadable = "deletes its copy of a whole stream", "cannot read as one"
	for _, floor := range releaseFloors {
		if says := fmt.Sprintf("%d.%d.%d", floor.major, floor.minor, floor.patch); !strings.Contains(releasesNeeded, says) {
			t.Errorf("the refusal's %q does not name the floor %s", releasesNeeded, says)
		}
	}
	for _, tc := range []struct {
		version string
		says    string // empty where the server is admitted
	}{
		{"1.4.1", deletes},
		{"2.9.25", deletes},
		{"2.13.99", deletes},
		{"2.14.9", deletes},
		{"2.14.10-RC.1", deletes},
		{"2.14.10", ""},
		{"2.14.11-RC.1", ""},
		{"2.14.11", ""},
		{"2.15.0", deletes},
		{"2.15.2", deletes},
		{"2.15.3-RC.1", deletes},
		{"2.15.3-RC.1+build.7", deletes},
		{"2.15.3", ""},
		{"2.15.3+build.7", ""},
		{"2.15.4-RC.1", ""},
		{"2.16.0-dev", ""},
		{"3.0.0-RC.1", ""},
		{"3.0.0", ""},
		{server.VERSION, ""}, // what this build embeds
		{"", unreadable},
		{"2.15", unreadable},
		{"latest", unreadable},
		{"2.15.3 (patched)", unreadable},
		{"2.15.99999999999999999999", unreadable},
	} {
		t.Run(tc.version, func(t *testing.T) {
			t.Parallel()
			err := runsASupportedRelease(named, tc.version)
			if tc.says == "" {
				if err != nil {
					t.Fatalf("refused a release that keeps its streams: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrBrokerRelease) {
				t.Fatalf("err = %v, want ErrBrokerRelease", err)
			}
			for _, says := range []string{named, tc.version, tc.says, releasesNeeded} {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal does not say %q: %v", says, err)
				}
			}
		})
	}
}

// EVERY DIAL OF AN EXTERNAL SERVER READS ITS RELEASE: the queue's own, which a
// boot opens, and the lease connection's. The server is this build's own behind
// a relay that announces another release, and the relay announcing the real one
// is let through, so the refusal is the release's and not the relay's.
//
// Mutation: drop requiresASupportedRelease from heldToItsInfo and both dials
// open on the old release.
func TestADialReadsTheReleaseOfTheServerItReached(t *testing.T) {
	t.Parallel()
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	old := announcing(t, srv, "2.15.2")

	err := refusedOpening(t, Config{URL: "nats://" + old, Token: externaltest.Token})
	if !errors.Is(err, ErrBrokerRelease) {
		t.Fatalf("err = %v, want ErrBrokerRelease", err)
	}
	for _, says := range []string{"nats://" + old, "runs 2.15.2", releasesNeeded} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("the refusal does not say %q: %v", says, err)
		}
	}

	nc, err := dialLeases(Config{URL: "nats://" + old, Token: externaltest.Token}, watched{})
	if err == nil {
		nc.Close()
	}
	if !errors.Is(err, ErrBrokerRelease) {
		t.Errorf("the lease connection's dial: err = %v, want ErrBrokerRelease", err)
	}

	newQueueWith(t, Config{URL: "nats://" + announcing(t, srv, server.VERSION),
		Token: externaltest.Token})
}

// A RECONNECT TO A SERVER OF A REFUSED RELEASE IS NAMED, ONCE FOR EACH SERVER:
// it cannot be refused any more, and a link that flaps would repeat the line.
//
// A link that dropped before the client was asked for the version is no server
// whose version cannot be read, and says nothing.
//
// Mutations: forget which servers were named and the second reconnect logs
// again; keep one flag for all and the second server is never named; judge an
// empty version and the dropped link is named.
func TestAReconnectToARefusedReleaseIsNamedOncePerServer(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	watch := newReconnectWatch(slog.New(slog.NewTextHandler(&logged, nil)))
	reconnect := func(version string) (line string, again func() string) {
		t.Helper()
		srv := externaltest.Start(t, queue.MaxPayloadBytes)
		nc, err := nats.Connect("nats://"+announcing(t, srv, version),
			nats.Token(externaltest.Token), nats.Name("crewlet"))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(nc.Close)
		said := func() string {
			logged.Reset()
			watch.reconnected(nc)
			return logged.String()
		}
		return said(), said
	}

	line, again := reconnect("2.14.9")
	for _, says := range []string{"level=ERROR", "msg=jetstream_server_release_unsupported",
		"version=2.14.9", "connection=crewlet"} {
		if !strings.Contains(line, says) {
			t.Errorf("the line does not say %q: %q", says, line)
		}
	}
	if line = again(); line != "" {
		t.Errorf("a second reconnect to the same server logged again: %q", line)
	}
	if line, _ = reconnect("2.14.9"); !strings.Contains(line, "jetstream_server_release_unsupported") {
		t.Errorf("a second server of a refused release was not named: %q", line)
	}
	if line, _ = reconnect(server.VERSION); line != "" {
		t.Errorf("a reconnect to a supported server logged %q", line)
	}
	if line, _ = reconnect(""); line != "" {
		t.Errorf("a link that dropped before its version was read logged %q", line)
	}
}

// THE SERVER THAT HOLDS THE STREAMS IS JUDGED TOO, by the version it stamps on
// each stream it describes: the connection's own server may be a leaf node in
// front of the cluster, or one of several. It is logged and not refused, once
// for each server and version, and an embedded broker is never judged.
//
// Mutations: drop nameHolder from observeStream and nothing is logged; forget
// which were named and every stream logs a line; read a missing stamp as a
// supported release and a server before 2.11 passes; drop the URL condition
// and the embedded row logs.
func TestAStreamsLeaderOfARefusedReleaseIsNamedOnce(t *testing.T) {
	t.Parallel()
	const event = "jetstream_server_release_unsupported"
	srv := externaltest.Start(t, queue.MaxPayloadBytes)
	q := newQueueWith(t, Config{URL: "nats://" + srv.HostPort(), Token: externaltest.Token})
	var logged bytes.Buffer
	q.log = slog.New(slog.NewTextHandler(&logged, nil))
	// Each start looks every stream up again; what was named is kept.
	start := func(q *Queue) string {
		t.Helper()
		logged.Reset()
		q.mu.Lock()
		clear(q.streams)
		q.mu.Unlock()
		if err := q.ensureStreams(t.Context()); err != nil {
			t.Fatalf("ensure the streams: %v", err)
		}
		return logged.String()
	}
	if line := start(q); strings.Contains(line, event) {
		t.Fatalf("a supported server that holds the streams was named: %q", line)
	}

	// The same server through a relay that stamps an old version of the same
	// length on every stream, its own INFO left as it is.
	old := "1." + strings.Repeat("0", len(server.VERSION)-4) + ".0"
	behind := newQueueWith(t, Config{Token: externaltest.Token,
		URL: "nats://" + relaying(t, srv, serverVersionKey, server.VERSION, old)})
	behind.log = q.log
	behind.holders.Clear()
	line := start(behind)
	if got := strings.Count(line, event); got != 1 {
		t.Errorf("%d lines for one server that holds every stream, want 1: %q", got, line)
	}
	for _, says := range []string{"level=ERROR", "version=" + old, "which leads the stream", releasesNeeded} {
		if !strings.Contains(line, says) {
			t.Errorf("the line does not say %q: %q", says, line)
		}
	}
	if line = start(behind); strings.Contains(line, event) {
		t.Errorf("a server already named was named again: %q", line)
	}

	// Two leaders, one that stamps nothing: only a cluster shows both.
	led := func(by string, stamps map[string]string) jsapi.Settings {
		return jsapi.Settings{Leader: by, Config: jetstream.StreamConfig{Metadata: stamps}}
	}
	for _, tc := range []struct {
		q     *Queue
		by    string
		stamp map[string]string
		says  string
	}{
		{q, "nats-1", map[string]string{serverVersionKey: "2.14.9"}, "server=nats-1"},
		{q, "nats-1", map[string]string{serverVersionKey: "2.14.9"}, ""},
		{q, "nats-2", map[string]string{serverVersionKey: "2.14.9"}, "server=nats-2"},
		{q, "nats-3", map[string]string{serverVersionKey: "2.14.10"}, ""},
		{q, "nats-3", nil, "none before 2.11 does"},
		{q, "", map[string]string{serverVersionKey: "2.14.9"}, ""}, // a member's word, which leads nothing
		{&Queue{log: q.log}, "crewlet-0", nil, ""},
	} {
		logged.Reset()
		tc.q.nameHolder("events", led(tc.by, tc.stamp))
		if line := logged.String(); (tc.says == "") != (line == "") || !strings.Contains(line, tc.says) {
			t.Errorf("a stream led by %s, stamped %v, logged %q, want %q", tc.by, tc.stamp, line, tc.says)
		}
	}
}

// announcing is a relay of srv whose INFO lines name version: nats-server's
// own version is a constant.
func announcing(t *testing.T, srv *externaltest.Server, version string) string {
	t.Helper()
	return relaying(t, srv, "version", server.VERSION, version)
}

// relaying relays connections to srv, the JSON field `field` of what srv says
// reading `to` where it was `from`, and answers the relay's host and port.
// Outside an INFO line the two must be of one length, which a message states.
func relaying(t *testing.T, srv *externaltest.Server, field, from, to string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		mu     sync.Mutex
		open   []net.Conn
		closed bool
		relays sync.WaitGroup
	)
	keep := func(c net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			_ = c.Close()
			return false
		}
		open = append(open, c)
		return true
	}
	t.Cleanup(func() {
		_ = l.Close()
		mu.Lock()
		closed = true
		for _, c := range open {
			_ = c.Close()
		}
		mu.Unlock()
		relays.Wait()
	})
	was := []byte(`"` + field + `":"` + from + `"`)
	is := []byte(`"` + field + `":"` + to + `"`)
	relays.Go(func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", srv.HostPort())
			if err != nil {
				_ = client.Close()
				continue
			}
			if !keep(client) || !keep(upstream) {
				_, _ = client.Close(), upstream.Close()
				return
			}
			relays.Go(func() {
				_, _ = io.Copy(upstream, client)
				_ = upstream.Close()
			})
			relays.Go(func() {
				defer func() { _ = client.Close() }()
				for from := bufio.NewReader(upstream); ; {
					line, err := from.ReadBytes('\n')
					if len(is) == len(was) || bytes.HasPrefix(line, []byte("INFO ")) {
						line = bytes.ReplaceAll(line, was, is)
					}
					if _, werr := client.Write(line); err != nil || werr != nil {
						return
					}
				}
			})
		}
	})
	return l.Addr().String()
}
