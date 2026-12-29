package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/check/reads"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// queueCheck gives the desk a check of a queue among those its settings name.
const queueCheck = `
checks:
  queue:
    about: What a queue is doing.
    needs: Read queues
    args: {queue: {from: {setting: tags}}}
    get: "{company.url}/api/queues/{args.queue}"
    fields: {state: state}
`

// A CONNECTION'S CHECKS ARE OFFERED to a plan and to a watch, sent with the company's
// key as it is now, and go the moment the connection does. Two connections to one module have the checks each its own.
//
// A RUN ASKS NO VENDOR WHAT ITS KEY HOLDS: it has each connection's checks, a dead key's
// too, whose own read says so. Mutation: build a run's reads as a binding's.
func TestAModulesChecksAreTheConnections(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "sk-1" {
			w.WriteHeader(http.StatusUnauthorized)
		}
		fmt.Fprint(w, `{"team": {"name": "Acme"}, "state": "open"}`)
	}))
	defer srv.Close()
	one := fmt.Sprintf(`  desk: {settings: {url: %q, key: "${DESK_KEY}", tags: [vip]}}`+"\n", srv.URL)
	two := fmt.Sprintf(`  desk_eu: {module: desk, settings: {url: %q, key: old, tags: [late]}}`+"\n", srv.URL)
	e := connectedEngine(t, "integrations:\n"+one)
	for _, c := range []struct {
		name, integrations string
		offered, run       []string
		reads              bool
	}{
		// THE SECOND ONE'S KEY IS DEAD, so its check is offered to nobody.
		{"two connections", "integrations:\n" + one + two, []string{"desk.queue"}, []string{"desk.queue", "desk_eu.queue"}, true},
		{"none", "", nil, nil, false},
	} {
		runs(t, e, c.integrations, moduletest.Desk+queueCheck)
		held, err := e.checkReads()(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		names := func(probes check.Probes) []string {
			var out []string
			for _, p := range probes {
				out = append(out, p.Integration+"."+p.Name)
			}
			slices.Sort(out)
			return out
		}
		if offered := names(held.Bounds.Probes); !slices.Equal(offered, c.offered) {
			t.Errorf("%s: offers %q, want %q", c.name, offered, c.offered)
		}
		run, err := e.checkReads()(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if has := names(run.Bounds.Probes); !slices.Equal(has, c.run) {
			t.Errorf("%s: a run has %q, want %q", c.name, has, c.run)
		}
		spec := check.Spec{Kind: check.KindVendorProbe, Integration: "desk", Probe: "queue",
			Target: map[string]string{"queue": "vip"}, Cond: check.Condition{Op: check.OpEquals, Value: "open"}}
		if err := spec.Validate(held.Bounds); (err == nil) != c.reads {
			t.Errorf("%s: the check is held to %v", c.name, err)
		}
		got, err := check.Evaluate(t.Context(), spec, check.Env{Probes: run.Probes, Probers: run.Probers}, nil)
		if (got.Outcome == check.OutcomePassed) != c.reads {
			t.Errorf("%s: came to %+v, %v", c.name, got, err)
		}
		spec.Target["queue"] = "late"
		if err := spec.Validate(held.Bounds); err == nil {
			t.Errorf("%s: one connection's check reads another's queue", c.name)
		}
	}
}

// onAtlas is what the atlas holds, by the voice it is in.
type onAtlas map[string][]atlas.Claim

func (o onAtlas) LiveOf(_ context.Context, src atlas.Source, _ statelog.Freshness) (atlasdomain.Live, error) {
	return atlasdomain.Live{Claims: o[src.Name], Complete: true}, nil
}

// WHAT A CONNECTION HAS ON THE ATLAS IS ITS OWN: the entries it claims are there, by
// what the vendor calls them, and never one it only named or another's. The names among
// them are the company's where its module says so, and not once it is disconnected.
//
// Mutation: read every voice's claims for each connection, and one's check may name
// the other's.
func TestWhatAConnectionHasOnTheAtlas(t *testing.T) {
	const parts = `
program: {protocol: 1}
atlas:
  parts:
    sites:
      by: program
      label: Sites
      needs: Read sites
      holds: [{kind: domain}, {kind: hostname}, {kind: service}, {kind: monitor}]
  owns: domain
`
	exists := func(kind atlas.Kind, key string, denied bool) atlas.Claim {
		return atlas.Claim{Subject: atlas.Ref{Kind: kind, Key: key}, Facet: atlas.Facet{Kind: atlas.FacetExists}, Denied: denied}
	}
	named := atlas.Claim{Subject: atlas.Ref{Kind: atlas.KindDomain, Key: "named.example"},
		Facet: atlas.Facet{Kind: atlas.FacetFact, Fact: atlas.FactName}}
	held := onAtlas{
		"desk": {exists(atlas.KindDomain, "acme.example", false), exists(atlas.KindHostname, "www.other.example", false),
			exists(atlas.KindMonitor, "desk/monitor/17", false), exists(atlas.KindDomain, "gone.example", true), named},
		"desk_eu": {exists(atlas.KindService, "shop", false)},
		"aws":     {exists(atlas.KindDomain, "theirs.example", false)},
	}
	const one, two = "  desk: {settings: {url: \"https://a.example.com\", key: k}}\n",
		"  desk_eu: {module: desk, settings: {url: \"https://b.example.com\", key: k}}\n"
	e := connectedEngine(t, "integrations:\n"+one)
	for name, c := range map[string]struct {
		integrations string
		want         reads.AtlasValues
	}{
		"two connections": {"integrations:\n" + one + two, reads.AtlasValues{Domains: []string{"acme.example"},
			Connections: map[string]connection.OnAtlas{
				"desk":    {atlas.KindDomain: {"acme.example"}, atlas.KindHostname: {"www.other.example"}, atlas.KindMonitor: {"17"}},
				"desk_eu": {atlas.KindService: {"shop"}},
			}}},
		"none": {"", reads.AtlasValues{}},
	} {
		runs(t, e, c.integrations, moduletest.Desk+parts)
		var got reads.AtlasValues
		if err := e.connectionTargets(t.Context(), held, &got); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: has %+v, %v, want %+v", name, got, err, c.want)
		}
	}
}

// A MODULE'S VENDOR THAT ASKS TO WAIT is waited for, told by what its answer came to and
// never by its words.
func TestAWatchWaitsForAModulesVendor(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[module.Outcome]bool{module.Busy: true, module.Down: false, module.Refused: false} {
		if got := watchRateLimited(fmt.Errorf("check: %w", &call.Error{Outcome: outcome})); got != want {
			t.Errorf("%s is a rate limit: %v", outcome, got)
		}
	}
	if watchRateLimited(errors.New("desk: 429 Too Many Requests")) {
		t.Error("an error that only says 429 is a rate limit")
	}
}
