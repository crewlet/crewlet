package jetstreamtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A PEER THAT IS AWAY IS SAID ONCE, AND IS NO ERROR OF THE NODE THAT DIALS IT. A member
// dials the one that stopped, and a leaf the members it knows, once a second for as long
// as they are away: of a connection's tries the first is a warning, and the next is
// nothing anybody reads.
//
// AGAINST A REAL SERVER, whose words and whose count of the tries both rest on. Its debug
// log has the tries it doesn't report, so the second is waited for and nothing is timed.
//
// NOT PARALLEL, as TestASurvivorRestartsBesideALostMember is not: this reads the process's log.
//
// Mutations: leave nats-server's ReconnectErrorReports at its default; leave the route's
// line an error; leave the leaf's one.
func TestAPeerThatIsAwayIsSaidOnceAndIsNoError(t *testing.T) {
	var said failedDials
	debug := slog.LevelDebug
	logging.SetFile(logging.FileSink{Writer: &said, Format: logging.FormatJSON, Level: &debug})
	t.Cleanup(func() { logging.SetFile(logging.FileSink{}) })

	const leaf = "leaf"
	c := startCluster(t, 2, js.Config{Debug: true}, true)
	srv, err := js.StartServer(t.Context(), js.Config{ServerName: leaf, LeafURLs: c.LeafURLs(),
		FleetAuth: fleetAuth(), Debug: true})
	if err != nil {
		t.Fatalf("start a leaf of the cluster: %v", err)
	}
	t.Cleanup(srv.Shutdown)

	// WHO DIALS WAS STARTED LAST, when all it knows was up. The member started first may be
	// at its second try to reach the other still, and that one is no connection it lost.
	for _, stops := range []struct {
		member int
		dials  string
	}{{0, c.Configs[1].ServerName}, {1, leaf}} {
		c.StopMember(stops.member)
		for _, dial := range said.untilTheSecond(t, stops.dials) {
			want := "WARN"
			if dial.try != "1" {
				want = "DEBUG"
			}
			if dial.level != want {
				t.Errorf("with member %d away %s says its try %s at %s, want %s", stops.member,
					stops.dials, dial.try, dial.level, want)
			}
		}
	}
}

// failedDials keeps the log's lines that say a server didn't reach a peer it dialled.
type failedDials struct {
	mu    sync.Mutex
	dials []failedDial
}

// failedDial is one of them: which server says it, of which try, and how loudly.
type failedDial struct{ server, try, level string }

// triedToConnect finds the try in nats-server's sentence, a route's and a leaf's alike.
var triedToConnect = regexp.MustCompile(`^Error trying to connect .*\(attempt ([0-9]+)\): `)

func (f *failedDials) Write(lines []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for read := json.NewDecoder(bytes.NewReader(lines)); ; {
		var line struct{ Level, Server, Detail string }
		if err := read.Decode(&line); errors.Is(err, io.EOF) {
			return len(lines), nil
		} else if err != nil {
			return 0, err
		}
		if tried := triedToConnect.FindStringSubmatch(line.Detail); tried != nil {
			f.dials = append(f.dials, failedDial{line.Server, tried[1], line.Level})
		}
	}
}

// untilTheSecond waits for a connection's second failed try and answers every line server
// has written of one by then.
func (f *failedDials) untilTheSecond(t *testing.T, server string) []failedDial {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var its []failedDial
		second := false
		f.mu.Lock()
		for _, dial := range f.dials {
			if dial.server == server {
				its = append(its, dial)
				second = second || dial.try == "2"
			}
		}
		f.mu.Unlock()
		if second {
			return its
		}
		if time.Until(deadline) <= 0 { //fixedwait:measure a poll's own deadline
			t.Fatalf("%s says nothing of a second try to reach a peer that is away: %+v", server, its)
		}
		time.Sleep(50 * time.Millisecond) //fixedwait:liveness
	}
}
