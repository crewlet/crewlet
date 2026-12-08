package datadog

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// ProbeMonitor is the probe reading one monitor's overall state.
const ProbeMonitor = "monitor"

// Probes are Datadog's vendor probes ([check.Probe]), read with the key pair
// the atlas reads the organization with, built at first use as every
// integration's are.
var Probes = sync.OnceValue(func() check.Probes {
	return check.Probes{{
		Integration: string(integration.KindDatadog),
		Name:        ProbeMonitor,
		Params:      []check.ProbeParam{{Name: "monitor", Bound: true}},
		Fields:      []string{"state"},
		Credential:  "the organization's application key, with its API key",
		Permission:  ListMonitors.Permission,
		Calls:       1,
		// THE ATLAS'S WORDS, since Datadog's "No Data" is no typed value.
		Said: "One of the organization's monitors by its numeric id: its overall state, as ok, warn, alert, " +
			"no_data or unknown (Datadog's Ignored, Skipped and Unknown).",
	}}
})

// Prober runs Datadog's probes with the organization's key pair.
type Prober struct {
	client *Client
	creds  Credentials
}

// NewProber is Datadog's prober over the company's key pair, or
// [integration.ErrNotConfigured] where the company does not connect Datadog.
// A nil hc takes the client's own.
func NewProber(company *config.Company, env *config.Resolver, hc *http.Client) (*Prober, error) {
	client, creds, _, err := companyClient(company, env, hc)
	if err != nil {
		return nil, err
	}
	return &Prober{client: client, creds: creds}, nil
}

// Holds reports whether the keys may list the organization's monitors, which
// Datadog answers by reading one row of them.
func (p *Prober) Holds(ctx context.Context, probe string) (bool, error) {
	if probe != ProbeMonitor {
		return false, unknownProbe(probe)
	}
	// THE KEYS FIRST: Datadog refuses a bad key with the status it refuses a
	// missing permission with (atlas.go).
	if _, err := p.client.VerifyCredentials(ctx, p.creds); err != nil {
		return false, fmt.Errorf("datadog: verify the organization's keys: %w", err)
	}
	err := p.client.CanList(ctx, p.creds, ListMonitors)
	if Status(err) == http.StatusForbidden {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("datadog: read one of the monitors: %w", err)
	}
	return true, nil
}

// Run reads target's monitor once.
func (p *Prober) Run(ctx context.Context, probe string, target map[string]string) (check.Observation, error) {
	if probe != ProbeMonitor {
		return check.Observation{}, unknownProbe(probe)
	}
	id, err := strconv.ParseInt(target["monitor"], 10, 64)
	if err != nil || id <= 0 {
		return check.Observation{}, fmt.Errorf("%w: datadog.monitor reads a monitor by its numeric id", check.ErrInvalid)
	}
	monitor, found, err := p.client.Monitor(ctx, p.creds, id)
	if err != nil {
		return check.Observation{}, fmt.Errorf("datadog: read monitor %d: %w", id, err)
	}
	name := "monitor " + strconv.FormatInt(id, 10)
	if !found {
		return check.Observation{Values: map[string]string{}, Said: "Datadog holds no " + name + "."}, nil
	}
	values := map[string]string{}
	if state := monitorState(monitor.State); check.Typed(state) {
		values["state"] = state
	}
	said := "Datadog reports no state for " + name + "."
	if state, ok := values["state"]; ok {
		said = "The state of " + name + " is " + state + "."
	}
	return check.Observation{Values: values, Said: said}, nil
}

func unknownProbe(probe string) error {
	return fmt.Errorf("%w: Datadog offers no probe %q", check.ErrInvalid, probe)
}
