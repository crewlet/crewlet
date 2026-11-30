package datadog_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/datadog"
	"github.com/crewlet/crewlet/internal/integration"
)

// probeOrg is the atlas's organization with a monitor that has no data.
func probeOrg() *inventory {
	f := acme()
	f.monitors = append(f.monitors, map[string]any{"id": 458, "name": "Checkout latency", "overall_state": "No Data",
		"message": canaryMessage, "query": canaryQuery})
	return f
}

func datadogProber(t *testing.T, f *inventory) *datadog.Prober {
	t.Helper()
	in := f.input(t)
	p, err := datadog.NewProber(in.Config, in.Env, in.HTTP)
	if err != nil {
		t.Fatalf("NewProber: %v", err)
	}
	return p
}

// EVERY DATADOG PROBE IS DECLARED WHOLE, under the integration's own kind.
func TestEveryDatadogProbeIsDeclaredWhole(t *testing.T) {
	t.Parallel()
	if len(datadog.Probes()) == 0 {
		t.Fatal("Datadog declares no probe")
	}
	for _, p := range datadog.Probes() {
		if err := p.Check(); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
		if p.Integration != string(integration.KindDatadog) {
			t.Errorf("%s names integration %q", p.Name, p.Integration)
		}
	}
}

// THE MONITOR PROBE ANSWERS A MONITOR'S STATE IN THE ATLAS'S TYPED WORDS,
// Datadog's "No Data" included, and nothing for a monitor Datadog lacks.
//
// Mutation: answer Datadog's own state, and "No Data" is words a check
// cannot show.
func TestTheMonitorProbeAnswersTheMonitorsState(t *testing.T) {
	t.Parallel()
	p := datadogProber(t, probeOrg())
	for _, tc := range []struct {
		id   string
		want map[string]string
		said string
	}{
		{"456", map[string]string{"state": "alert"}, "The state of monitor 456 is alert."},
		{"457", map[string]string{"state": "ok"}, "The state of monitor 457 is ok."},
		{"900", map[string]string{"state": "warn"}, "The state of monitor 900 is warn."},
		{"458", map[string]string{"state": "no_data"}, "The state of monitor 458 is no_data."},
		{"999", map[string]string{}, "Datadog holds no monitor 999."},
	} {
		obs, err := p.Run(t.Context(), datadog.ProbeMonitor, map[string]string{"monitor": tc.id})
		if err != nil {
			t.Fatalf("monitor %s: %v", tc.id, err)
		}
		if !maps.Equal(obs.Values, tc.want) || obs.Said != tc.said {
			t.Errorf("monitor %s = %v %q, want %v %q", tc.id, obs.Values, obs.Said, tc.want, tc.said)
		}
		for field, value := range obs.Values {
			if !check.Typed(value) || !slices.Contains(datadog.Probes()[0].Fields, field) {
				t.Errorf("monitor %s answered %s = %q, not a declared typed value", tc.id, field, value)
			}
		}
	}
}

// A MONITOR'S WORDS NEVER REACH A CHECK: its name, query, message and tags
// are in no value and no sentence.
//
// Mutation: say the monitor by its name, and the sentence carries it.
func TestAMonitorsWordsNeverReachTheObservation(t *testing.T) {
	t.Parallel()
	f := probeOrg()
	p := datadogProber(t, f)
	for _, m := range f.monitors {
		id := strconv.Itoa(m["id"].(int))
		obs, err := p.Run(t.Context(), datadog.ProbeMonitor, map[string]string{"monitor": id})
		if err != nil {
			t.Fatalf("monitor %s: %v", id, err)
		}
		words := []string{canaryQuery, canaryMessage, canaryPerson, m["name"].(string), "service:", "team:"}
		for _, said := range append(slices.Collect(maps.Values(obs.Values)), obs.Said) {
			for _, w := range words {
				if strings.Contains(said, w) {
					t.Errorf("monitor %s: %q reached the observation: %q", id, w, said)
				}
			}
		}
	}
}

// THE MONITOR PROBE HOLDS ONLY WHERE THE KEYS MAY LIST THE MONITORS.
//
// Mutation: answer true without the listing, and keys without monitors_read
// hold the probe.
func TestTheMonitorProbeHoldsOnlyWhereTheKeysMayListMonitors(t *testing.T) {
	t.Parallel()
	f := probeOrg()
	p := datadogProber(t, f)
	if held, err := p.Holds(t.Context(), datadog.ProbeMonitor); !held || err != nil {
		t.Fatalf("keys that list the monitors do not hold the probe: %v %v", held, err)
	}
	f.mu.Lock()
	f.refuse[monitorsPath] = http.StatusForbidden
	f.mu.Unlock()
	if held, err := p.Holds(t.Context(), datadog.ProbeMonitor); held || err != nil {
		t.Errorf("keys without monitors_read hold the probe: %v %v", held, err)
	}
	f.mu.Lock()
	f.refuse[orgPath] = http.StatusForbidden
	f.mu.Unlock()
	if held, err := p.Holds(t.Context(), datadog.ProbeMonitor); held || err == nil {
		t.Errorf("refused keys read as a missing permission: %v %v", held, err)
	}
}

// A PROBE OR A TARGET DATADOG DOES NOT DECLARE IS REFUSED, before any call.
func TestAnUndeclaredDatadogProbeIsRefused(t *testing.T) {
	t.Parallel()
	f := probeOrg()
	p := datadogProber(t, f)
	if _, err := p.Holds(t.Context(), "slo"); !errors.Is(err, check.ErrInvalid) {
		t.Errorf("Holds of an unknown probe = %v", err)
	}
	if _, err := p.Run(t.Context(), "slo", map[string]string{"monitor": "456"}); !errors.Is(err, check.ErrInvalid) {
		t.Errorf("Run of an unknown probe = %v", err)
	}
	for _, id := range []string{"", "abc", "-4", "0", "456/downtimes"} {
		if _, err := p.Run(t.Context(), datadog.ProbeMonitor, map[string]string{"monitor": id}); !errors.Is(err, check.ErrInvalid) {
			t.Errorf("monitor %q = %v", id, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) > 0 {
		t.Errorf("a refused probe called Datadog: %v", f.calls)
	}
}

// A RATE LIMIT LONGER THAN A CALL WAITS REACHES THE CALLER AS THE 429 IT IS,
// so a watch backs off.
func TestADatadogRateLimitReachesTheCaller(t *testing.T) {
	t.Parallel()
	f := probeOrg()
	f.limitFirst, f.limitReset = monitorsPath+"/456", "600"
	_, err := datadogProber(t, f).Run(t.Context(), datadog.ProbeMonitor, map[string]string{"monitor": "456"})
	if api, ok := errors.AsType[*datadog.APIError](err); !ok || api.Status != http.StatusTooManyRequests {
		t.Fatalf("a long rate limit = %v, want the 429", err)
	}
}

// A COMPANY THAT DOES NOT CONNECT DATADOG HAS NO DATADOG PROBER.
func TestNoDatadogBlockIsNoProber(t *testing.T) {
	t.Parallel()
	_, err := datadog.NewProber(&config.Company{Name: "Acme"}, config.NewResolver(config.MapSource{}), nil)
	if !errors.Is(err, integration.ErrNotConfigured) {
		t.Fatalf("NewProber with no block = %v", err)
	}
}
