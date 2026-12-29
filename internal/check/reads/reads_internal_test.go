package reads

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// fakeProber answers Holds from a table, counting each ask.
type fakeProber struct {
	holds map[string]bool
	err   error

	mu    sync.Mutex
	asked int
}

func (f *fakeProber) Holds(_ context.Context, probe string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return f.holds[probe], f.err
}

func (f *fakeProber) Run(context.Context, string, map[string]string) (check.Observation, error) {
	return check.Observation{}, errors.New("a registration runs no probe")
}

// ONLY A PROBE ITS PROBER HOLDS IS OFFERED: one whose credential lacks the
// read, one of an integration with no prober, and every probe of an
// integration whose answer failed are left out, the failed one asked once.
func TestOnlyAProbeItsProberHoldsIsOffered(t *testing.T) {
	t.Parallel()
	hub := &fakeProber{holds: map[string]bool{"workflow_run": true, "checks": false, "deployment": true}}
	cloud := &fakeProber{holds: map[string]bool{"api_enabled": true}, err: errors.New("cloud: 503")}
	got := held(t.Context(), map[string]check.Prober{"hub": hub, "cloud": cloud}, declared(map[string]connection.Checks{
		"hub": {Probes: check.Probes{
			{Integration: "hub", Name: "workflow_run"}, {Integration: "hub", Name: "checks"}, {Integration: "hub", Name: "deployment"},
		}},
		"cloud": {Probes: check.Probes{{Integration: "cloud", Name: "api_enabled"}, {Integration: "cloud", Name: "quota"}}},
	}))
	var offered []string
	for _, p := range got {
		offered = append(offered, p.Integration+"."+p.Name)
	}
	if want := []string{"hub.workflow_run", "hub.deployment"}; !slices.Equal(offered, want) {
		t.Errorf("offered %v, want %v", offered, want)
	}
	if cloud.asked != 1 {
		t.Errorf("a prober whose answer failed was asked %d times, want once", cloud.asked)
	}
}

// A BINDING IS OFFERED WHAT A PROBER HOLDS, AND A RUN ASKS NONE: the run's check
// was validated when it was bound, so it reads with every probe that something
// runs, its credential's answer unasked. Neither has a probe that nothing runs.
func TestABindingAsksWhatIsHeldAndARunAsksNone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		read  func(context.Context, *config.Company, Deps) (Reads, error)
		want  []string
		asked int
	}{
		{name: "a binding", read: For, want: []string{"hub.checks"}, asked: 2},
		{name: "a run", read: ForRuns, want: []string{"hub.checks", "hub.deployment"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			hub := &fakeProber{holds: map[string]bool{"checks": true}}
			r, err := c.read(t.Context(), nil, Deps{Connections: func(map[string]connection.OnAtlas) map[string]connection.Checks {
				return map[string]connection.Checks{
					"hub": {Prober: hub, Probes: check.Probes{
						{Integration: "hub", Name: "checks"}, {Integration: "hub", Name: "deployment"},
					}},
					"idle": {Probes: check.Probes{{Integration: "idle", Name: "state"}}},
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			for of, probes := range map[string]check.Probes{"offers": r.Probes, "is bound to": r.Bounds.Probes} {
				var got []string
				for _, p := range probes {
					got = append(got, p.Integration+"."+p.Name)
				}
				if !slices.Equal(got, c.want) {
					t.Errorf("%s %s %v, want %v", c.name, of, got, c.want)
				}
			}
			if hub.asked != c.asked {
				t.Errorf("%s asked the prober %d times, want %d", c.name, hub.asked, c.asked)
			}
		})
	}
}

// AN ATLAS THAT CAN'T BE READ IS NOT ONE THAT HOLDS NOTHING: a check bound or
// run without the company's targets would be refused as not the company's.
func TestAFailedAtlasReadIsSaid(t *testing.T) {
	t.Parallel()
	down := errors.New("the store is closed")
	d := Deps{Atlas: func(context.Context) (AtlasValues, error) { return AtlasValues{}, down }}
	for name, read := range map[string]func(context.Context, *config.Company, Deps) (Reads, error){"For": For, "ForRuns": ForRuns} {
		if _, err := read(t.Context(), nil, d); !errors.Is(err, down) {
			t.Errorf("%s with an atlas that fails = %v, want its error", name, err)
		}
	}
}
