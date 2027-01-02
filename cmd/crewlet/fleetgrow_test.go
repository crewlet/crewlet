package main

import (
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
)

// WHAT A GROWTH TAKES IS PRINTED, OR WHAT IS IN ITS WAY, and a command that finds anything there fails: a script goes on by that alone. The
// node is asked about the servers as they were named.
//
// Mutations: end well where something is in the way; say what it takes all the same; leave out a server, an address or the port, or a warning;
// ask about one node alone; begin where nobody confirmed it.
func TestWhatAGrowthTakesIsPrinted(t *testing.T) {
	t.Parallel()
	var answer engine.FleetGrowthSaid
	var asked url.Values
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/fleet/growth" {
			t.Errorf("the node was asked to %s %s", r.Method, r.URL)
		}
		asked = r.URL.Query()
		_ = json.NewEncoder(w).Encode(answer)
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)

	answer = engine.FleetGrowthSaid{Ready: true, Whys: []string{}, Warnings: []string{"The dashboard stays where it is."}, Port: 7000, Bytes: 5 << 30,
		StillSeconds: 390, Servers: []coord.FleetGrowthServer{{Node: "node-a", Address: "10.0.0.1"}, {Node: "node-b", Address: "fd00::2"},
			{Node: "node-c", Address: "c.example.com"}}}
	out, stderr, err := cli(t, "fleet", "grow", "node-b", "node-c", conf, "-port", "7000", "-address", "node-c=c.example.com",
		"-address", "node-b=fd00::2")
	const takes = "NODE REACHED AT\nnode-a 10.0.0.1:7000\nnode-b [fd00::2]:7000\nnode-c c.example.com:7000\n\n" +
		"Nothing is in the way.\n" +
		"Warning: The dashboard stays where it is.\n" +
		"Nothing was done yet: to begin, run this again with -confirm node-a.\n"
	if err != nil || fields(out) != takes {
		t.Errorf("it takes (%v)\n%s\nwant\n%s\n%s", err, out, takes, stderr)
	}
	if want := (url.Values{"with": {"node-b,node-c"}, "port": {"7000"}, "addresses": {"node-c=c.example.com,node-b=fd00::2"}}); !reflect.DeepEqual(asked, want) {
		t.Errorf("it asked %v, want %v", asked, want)
	}

	answer = engine.FleetGrowthSaid{Whys: []string{"node-b isn't running.", "node-c has 1 GiB free on its disk, and needs 5 GiB."}, Warnings: []string{"Unsaid."},
		Port: 6222, Servers: []coord.FleetGrowthServer{{Node: "node-a"}, {Node: "node-b"}, {Node: "node-c"}}}
	out, _, err = cli(t, "fleet", "grow", "node-b", "node-c", conf)
	if out != "- node-b isn't running.\n- node-c has 1 GiB free on its disk, and needs 5 GiB.\n" || err == nil ||
		err.Error() != "2 things are in the way" {
		t.Errorf("what is in the way is printed as (%v)\n%s", err, out)
	}
	if want := (url.Values{"with": {"node-b,node-c"}, "port": {"6222"}}); !reflect.DeepEqual(asked, want) {
		t.Errorf("it asked %v, want %v", asked, want)
	}
	if out, _, err := cli(t, "fleet", "grow", "node-b", "node-c", conf, "-json"); err == nil || !strings.Contains(out, `"ready": false`) {
		t.Errorf("a script is given %q (%v)", out, err)
	}

	asked = nil
	for _, args := range [][]string{{}, {"node-b"}, {"node-b", "node-c", "-address", "10.0.0.2"}, {"node-b", "node-c", "-address", "node-b=a,node-c=b"}} {
		if _, _, err := cli(t, append(append([]string{"fleet", "grow"}, args...), "-config", conf)...); err == nil || asked != nil {
			t.Errorf("fleet grow %q asks %v (%v)", args, asked, err)
		}
	}
}

// growsAs is a growth of node-a's company onto node-b and node-c at a step, with what it waits for or failed by.
func growsAs(step coord.FleetGrowthStep, waits, why string) *engine.FleetGrowthView {
	return &engine.FleetGrowthView{ID: "3f9a2c1e", Keeper: "node-a", Servers: []coord.FleetGrowthServer{{Node: "node-a"}, {Node: "node-b"}, {Node: "node-c"}},
		By: "ada", ByKind: iam.ActorHuman, At: time.Date(2026, 4, 1, 11, 59, 0, 0, time.Local), Step: step, Waits: waits, Why: why}
}

// growing is a node whose company grows: what it says of that, each answer of GET /fleet in turn and the last one kept, a func to refuse one.
type growing struct {
	refuse error
	again  bool
	stands []any // *engine.FleetGrowthView or func(http.ResponseWriter)
	asked  []string
}

func (f *growing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		f.asked = append(f.asked, r.Method+" "+r.URL.RequestURI())
		if f.refuse != nil {
			api.RenderFleetGrowthRefusal(f.refuse).Write(w)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		if r.Method == http.MethodDelete {
			_ = json.NewEncoder(w).Encode(growsAs(coord.FleetGrowthFailed, "", "called off by ada"))
			return
		}
		_ = json.NewEncoder(w).Encode(engine.FleetGrowthStarted{Growth: *growsAs(coord.FleetGrowthPrepares, "", ""), Again: f.again, StillSeconds: 90,
			Warnings: []string{"The dashboard stays where it is."}})
		return
	}
	now := f.stands[0]
	if len(f.stands) > 1 {
		f.stands = f.stands[1:]
	}
	if refuses, is := now.(func(http.ResponseWriter)); is {
		refuses(w)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"nodes": []any{}, "growth": now})
}

// A GROWTH BEGINS ONCE SOMEBODY NAMES THE SERVER THAT GOES DOWN FOR IT, with all that they asked for, and the command says how far it is and
// what to know of it. What the node refuses is an error that says why.
//
// Mutations: leave out the port, an address, -now or the name; begin with -now that nobody gave; leave out a warning, or that it was under
// way; end well where the node refuses.
func TestAGrowthBeginsOnceItIsConfirmed(t *testing.T) {
	t.Parallel()
	node := &growing{}
	server := httptest.NewServer(asEngine(node))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	out, stderr, err := cli(t, "fleet", "grow", "node-b", "node-c", conf, "-address", "node-b=10.0.0.2", "-confirm", "node-a")
	const begins = "node-b and node-c get ready to keep the company's data beside node-a, and the company works on meanwhile.\n" +
		"Warning: The dashboard stays where it is.\n"
	if err != nil || out != begins {
		t.Errorf("it begins (%v)\n%s\nwant\n%s\n%s", err, out, begins, stderr)
	}
	node.again = true
	if out, _, err = cli(t, "fleet", "grow", "node-b", "node-c", conf, "-port", "7000", "-confirm", "node-a", "-now"); err != nil ||
		!strings.Contains(out, "\nThat was under way already.\n") {
		t.Errorf("hurried it says (%v)\n%s", err, out)
	}
	want := []string{"POST /fleet/growth?addresses=node-b%3D10.0.0.2&confirm=node-a&port=6222&with=node-b%2Cnode-c",
		"POST /fleet/growth?confirm=node-a&now=true&port=7000&with=node-b%2Cnode-c"}
	if !slices.Equal(node.asked, want) {
		t.Errorf("the node was asked\n%q, want\n%q", node.asked, want)
	}
	node.refuse = &engine.FleetGrowthRefused{Whys: []string{"node-b isn't running."}}
	if out, _, err = cli(t, "fleet", "grow", "node-b", "node-c", conf, "-confirm", "node-a"); err == nil || out != "" ||
		!strings.Contains(err.Error(), "node-b isn't running.") {
		t.Errorf("one that is refused says %q (%v)", out, err)
	}
}

// A GROWTH IS FOLLOWED THROUGH THE TIME IN WHICH THE NODE THAT IS ASKED IS DOWN: what it says of itself then is passed on, each thing once,
// and only what became of the growth ends the command, which fails where nothing did.
//
// Mutations: give up at the first refusal; say one thing twice; end well where it failed; take another growth's end for this one's.
func TestAGrowthIsFollowedUntilItIsOver(t *testing.T) {
	t.Parallel()
	starting := func(detail string) any {
		return func(w http.ResponseWriter) {
			httpjson.UnavailableWith(w, httpjson.CodeStarting, 1, httpjson.Detail{"detail": detail})
		}
	}
	other := growsAs(coord.FleetGrowthDone, "", "")
	other.ID = "another"
	for name, tc := range map[string]struct {
		stands    []any
		out, fail string
	}{
		"it is done": {stands: []any{growsAs(coord.FleetGrowthPrepares, "node-b finishes its agents' work", ""), growsAs(coord.FleetGrowthMoves, "", ""),
			starting("the data moves"), starting("the data moves"), starting("it is nearly there"), growsAs(coord.FleetGrowthDone, "", "")},
			out: "node-b and node-c get ready to keep the company's data beside node-a, and the company works on meanwhile (waiting: node-b finishes " +
				"its agents' work).\nnode-a goes down for the company's data to move, and the company stands still until it has.\n" +
				"node-a: The data moves.\nnode-a: It is nearly there.\nnode-a, node-b and node-c keep the company's data.\n"},
		"nothing came of it": {stands: []any{growsAs(coord.FleetGrowthFailed, "", "node-c has no room")},
			out:  "node-a goes on keeping the company's data alone: node-c has no room.\n",
			fail: "the company's data didn't move: node-c has no room"},
		"another one began":   {stands: []any{other}, fail: "somebody began another growth meanwhile"},
		"nobody knows of one": {stands: []any{(*engine.FleetGrowthView)(nil)}, fail: "somebody began another growth meanwhile"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(asEngine(&growing{stands: tc.stands}))
			defer server.Close()
			client, err := nodeClientFor(tokenEnviron(cliFixtureToken), []string{"-api", server.URL}, "fleet grow", io.Discard, func(*flag.FlagSet) {})
			if err != nil {
				t.Fatal(err)
			}
			said := growNow{ID: "3f9a2c1e", Keeper: "node-a", Servers: []growServer{{Node: "node-a"}, {Node: "node-b"}, {Node: "node-c"}},
				Step: coord.FleetGrowthPrepares}
			var out strings.Builder
			err = followFleetGrowth(t.Context(), client, said, time.Millisecond, &out)
			if out.String() != tc.out || (err == nil) != (tc.fail == "") || err != nil && !strings.Contains(err.Error(), tc.fail) {
				t.Errorf("it said (%v)\n%s\nwant (%s)\n%s", err, out.String(), tc.fail, tc.out)
			}
		})
	}
}

// WHAT BECAME OF THE LAST GROWTH IS SAID, with who asked for it, and one that is under way can be called off.
//
// Mutations: call one off that was only asked about, or only ask where it is to be called off; fail where there never was one.
func TestTheLastFleetGrowthIsSaidAndCanBeCalledOff(t *testing.T) {
	t.Parallel()
	node := &growing{stands: []any{growsAs(coord.FleetGrowthDone, "", ""), (*engine.FleetGrowthView)(nil)}}
	server := httptest.NewServer(asEngine(node))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	for _, tc := range []struct {
		args []string
		out  string
	}{
		{nil, "node-a, node-b and node-c keep the company's data. ada asked for that on 2026-04-01 at 11:59.\n"},
		{nil, "Nobody has asked for the company's data to be kept on more servers.\n"},
		{[]string{"-json"}, "null\n"},
		{[]string{"-stop"}, "node-a goes on keeping the company's data alone: called off by ada. ada asked for that on 2026-04-01 at 11:59.\n"},
	} {
		if out, _, err := cli(t, append([]string{"fleet", "growth", conf}, tc.args...)...); err != nil || out != tc.out {
			t.Errorf("fleet growth %q says %q (%v), want %q", tc.args, out, err, tc.out)
		}
	}
	if want := []string{"DELETE /fleet/growth"}; !slices.Equal(node.asked, want) {
		t.Errorf("the node was asked %q, want %q", node.asked, want)
	}
	node.refuse = engine.ErrFleetNotGrowing
	if out, _, err := cli(t, "fleet", "growth", conf, "-stop"); err == nil || out != "" {
		t.Errorf("one that isn't under way is called off: %q (%v)", out, err)
	}
}
