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
// Mutations: forget which servers were named and the second reconnect logs
// again; keep one flag for all and the second server is never named.
func TestAReconnectToARefusedReleaseIsNamedOncePerServer(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	watch := newReconnectWatch(slog.New(slog.NewTextHandler(&logged, nil)), false)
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
}

// announcing relays connections to srv, its INFO lines naming version, and
// answers the relay's host and port: nats-server's own version is a constant.
func announcing(t *testing.T, srv *externaltest.Server, version string) string {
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
	was := []byte(`"version":"` + server.VERSION + `"`)
	is := []byte(`"version":"` + version + `"`)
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
					if bytes.HasPrefix(line, []byte("INFO ")) {
						line = bytes.Replace(line, was, is, 1)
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
