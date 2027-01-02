package api_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/fleetlink"
	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// nodeOf is what node, one of the company's, proves itself with.
func nodeOf(t *testing.T, node string) *nodetls.Identity {
	t.Helper()
	id, err := nodetls.New(runtoken.OneKey("k1", "the company's"), node)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// anotherNode dials the API of app as another node of the company does.
func anotherNode(t *testing.T, app http.Handler) (net.Conn, error) {
	t.Helper()
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)
	link, err := fleetlink.Dialer{Client: srv.Client(), Identity: nodeOf(t, "agents-1")}.
		Dial(t.Context(), srv.URL, func(c net.Conn) net.Conn { return c })
	if err == nil {
		t.Cleanup(func() { _ = link.Close() })
	}
	return link, err
}

// greeting is what these cases' broker says first.
const greeting = "INFO {}\r\n"

// greets stands in for a node's broker: it speaks first, and then says what it hears.
func greets(context.Context) (net.Conn, error) {
	near, far := net.Pipe()
	go func() {
		if _, err := io.WriteString(far, greeting); err == nil {
			_, _ = io.Copy(far, far)
		}
	}()
	return near, nil
}

// ANOTHER NODE OF THE COMPANY REACHES THIS ONE'S BROKER THROUGH THE WHOLE API, with the company's keys and no sign-in,
// and while the node drains, when its broker still serves the others. Somebody without the keys reaches no broker.
//
// Mutants: the route behind the guard; refused during a drain; the connection handed to no broker.
func TestTheAPITakesTheLinkOfAnotherNode(t *testing.T) {
	t.Parallel()
	for name, draining := range map[string]bool{"while it serves": false, "while it drains": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := listenerOptions(t, true, draining)
			asked := make(chan struct{}, 2)
			opts.FleetLinks = fleetlink.NewServer(nodeOf(t, "node-0"), func(ctx context.Context) (net.Conn, error) {
				asked <- struct{}{}
				return greets(ctx)
			})
			app := newApp(t, opts)
			if rec := sendTo(t, app, http.MethodGet, fleetlink.Path); rec.Code != http.StatusUnauthorized ||
				!strings.Contains(rec.Body.String(), `"`+string(httpjson.CodeLinkOtherKeys)+`"`) {
				t.Errorf("somebody without the keys was answered %d %s, want %d %s", rec.Code, rec.Body,
					http.StatusUnauthorized, httpjson.CodeLinkOtherKeys)
			}
			link, err := anotherNode(t, app)
			if err != nil {
				t.Fatalf("another node of the company was given no link: %v", err)
			}
			said := "CONNECT {}\r\n"
			if _, err := io.WriteString(link, said); err != nil {
				t.Fatal(err)
			}
			heard := make([]byte, len(greeting)+len(said))
			if _, err := io.ReadFull(link, heard); err != nil || string(heard) != greeting+said {
				t.Errorf("over the link came %q, %v; want the broker's %q", heard, err, greeting+said)
			}
			if len(asked) != 1 {
				t.Errorf("the broker was asked for %d connections, want the node's alone", len(asked))
			}
		})
	}
}

// A NODE THAT STARTS TAKES THE OTHERS' LINKS AS SOON AS ITS BROKER RUNS, however long the rest of its start takes: they
// are parted from the fleet only while the broker is away. Before that, and once the node is told to stop, they are
// told so.
//
// Mutants: taken by the node that serves alone; taken though it stops.
func TestAStartingNodeTakesLinksOnceItsBrokerRuns(t *testing.T) {
	t.Parallel()
	boot := bootFor(t, closedPosture())
	refused := func(why httpjson.Code) {
		t.Helper()
		if _, err := anotherNode(t, boot.Handler()); err == nil || !strings.Contains(err.Error(), why.Message()) {
			t.Errorf("another node's dial ends with %v, want it told %q", err, why.Message())
		}
	}
	refused(httpjson.CodeStarting)
	boot.TakesLinks(fleetlink.NewServer(nodeOf(t, "core-1"), greets))
	if _, err := anotherNode(t, boot.Handler()); err != nil {
		t.Errorf("a node whose broker runs took no link: %v", err)
	}
	boot.Stopping()
	refused(httpjson.CodeDraining)
}

// WHERE THE COMPANY'S NODES SHARE A NATS SERVER OF ITS OWN none takes a link, and the node that asked for one says
// what its file has to name instead.
//
// Mutant: the route left out there, which reads as an address that is no Crewlet's.
func TestAnAPIWithoutABrokerOfItsOwnSaysWhereToGo(t *testing.T) {
	t.Parallel()
	app := newApp(t, listenerOptions(t, false, false))
	rec := sendTo(t, app, http.MethodGet, fleetlink.Path)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+string(httpjson.CodeLinkNotTaken)+`"`) {
		t.Errorf("it answers %d %s, want %d %s", rec.Code, rec.Body, http.StatusConflict, httpjson.CodeLinkNotTaken)
	}
	if _, err := anotherNode(t, app); err == nil || !strings.Contains(err.Error(), "stream.type nats") {
		t.Errorf("the node that asked is told %v, want what to put in its file", err)
	}
}
