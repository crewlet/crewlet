package googlecloud

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/integration"
)

// probeAPIEnabled is the probe a check may name (internal/check); probe.go
// is the connect form's Test, not a check.
const probeAPIEnabled = "api_enabled"

// servicesGet is what api_enabled reads with: Service Usage Viewer holds it,
// which setup grants the provisioner on each project it prepares.
const servicesGet = "serviceusage.services.get"

// serviceName is a Google API's service name, such as compute.googleapis.com.
var serviceName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}(\.[a-z][a-z0-9-]{0,62})*\.googleapis\.com$`)
})

// Probes are the reads a check may make at Google Cloud.
//
//nolint:gochecknoglobals // an immutable list, not state
var Probes = sync.OnceValue(func() check.Probes {
	return check.Probes{{
		Integration: string(integration.KindGoogleCloud), Name: probeAPIEnabled,
		Params: []check.ProbeParam{{Name: "project", Bound: true}, {Name: "service", Pattern: serviceName()}},
		Fields: []string{"state"}, Credential: "The provisioner, the company's Google identity",
		Permission: servicesGet, Calls: 1,
		Said: "Whether an API, such as androidpublisher.googleapis.com, is enabled on one of the company's projects.",
	}}
})

// Prober runs Google Cloud's probes as the provisioner, on the company's
// projects.
type Prober struct {
	client   *Client
	projects []string
}

// NewProber reads through client on projects, the company's projects a
// target may name.
func NewProber(client *Client, projects []string) *Prober {
	return &Prober{client: client, projects: slices.Clone(projects)}
}

// Holds reports whether the provisioner holds the probe's read on every one
// of the projects, as Google answers testIamPermissions: a project lacking it
// offers the probe on none, so no target reaches a project it cannot read.
func (p *Prober) Holds(ctx context.Context, probe string) (bool, error) {
	if _, ok := Probes().Lookup(string(integration.KindGoogleCloud), probe); !ok {
		return false, unknownProbe(probe)
	}
	if p.client == nil || len(p.projects) == 0 {
		return false, nil
	}
	for _, project := range p.projects {
		held, err := p.client.TestProjectPermissions(ctx, project, []string{servicesGet})
		switch {
		case err != nil && !googleauth.IsStage(err) && googleauth.Status(err) == http.StatusForbidden:
			return false, nil
		case err != nil:
			return false, err
		case !slices.Contains(held, servicesGet):
			return false, nil
		}
	}
	return true, nil
}

// Run reads once. A rate limit Google holds the read to is answered as the
// client met it, so a watch backs off.
func (p *Prober) Run(ctx context.Context, probe string, target map[string]string) (check.Observation, error) {
	if probe != probeAPIEnabled {
		return check.Observation{}, unknownProbe(probe)
	}
	project, service := target["project"], target["service"]
	switch {
	case !config.GoogleCloudProjectID(project) || !slices.Contains(p.projects, project):
		return check.Observation{}, fmt.Errorf("%w: project %q is not one of the company's projects",
			check.ErrNotBound, project)
	case !serviceName().MatchString(service):
		return check.Observation{}, fmt.Errorf("%w: service %q is not a Google API's service name",
			check.ErrInvalid, service)
	case p.client == nil:
		return check.Observation{}, fmt.Errorf("%w: Google Cloud is not connected", check.ErrNotBound)
	}
	state, err := p.client.Service(ctx, project, service)
	if err != nil {
		return check.Observation{}, err
	}
	if !state.Valid() {
		return check.Observation{Said: fmt.Sprintf("Google Cloud answered no state for %s on %s.", service,
			project)}, nil
	}
	return check.Observation{Values: map[string]string{"state": string(state)},
		Said: fmt.Sprintf("%s is %s on %s.", service, strings.ToLower(string(state)), project)}, nil
}

func unknownProbe(probe string) error {
	return fmt.Errorf("%w: Google Cloud declares no probe %q", check.ErrInvalid, probe)
}
