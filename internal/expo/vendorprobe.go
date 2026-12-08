package expo

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// ProbeBuild is the probe reading a project's latest EAS build.
const ProbeBuild = "build"

// The patterns the build probe's unbound parameters are held to.
var (
	platformPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^(ios|android)$`) })
	profilePattern  = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	})
)

// Probes are Expo's vendor probes ([check.Probe]), read as the atlas's own
// Viewer robot. Built at first use: a pattern compiled at init is paid by
// every push's hook (cmd/crewlet's hookinit_test.go).
var Probes = sync.OnceValue(func() check.Probes {
	return check.Probes{{
		Integration: string(integration.KindExpo),
		Name:        ProbeBuild,
		Params: []check.ProbeParam{
			{Name: "project", Bound: true},
			{Name: "platform", Pattern: platformPattern()},
			{Name: "profile", Pattern: profilePattern(), Optional: true},
		},
		Fields:     []string{"status", "app_version", "build_version", "updated_at"},
		Credential: "the atlas robot's access token",
		Permission: "the Viewer role on the account",
		// The robot is proven a Viewer and no agent's before the read, as before
		// every atlas read: two calls, then the build.
		Calls: 3,
		Said: "The latest EAS build of one of the account's projects on iOS or Android, of one build profile " +
			"where named: its status (NEW, IN_QUEUE, IN_PROGRESS, PENDING_CANCEL, FINISHED, ERRORED or CANCELED), " +
			"app version, build version and when it last changed.",
	}}
})

// Prober runs Expo's probes with the token the atlas reads the account with.
type Prober struct {
	client  *Client
	account string
	company *config.Company
	env     *config.Resolver
}

// NewProber is Expo's prober over the company's atlas token, or
// [integration.ErrNotConfigured] where the company gave the atlas none. A nil
// hc takes the client's own.
func NewProber(company *config.Company, env *config.Resolver, hc *http.Client) (*Prober, error) {
	token, account, err := atlasToken(company, env)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(ClientOptions{Token: token, HTTP: hc})
	if err != nil {
		return nil, err
	}
	return &Prober{client: client, account: account, company: company, env: env}, nil
}

// Holds reports whether the atlas's robot is still a Viewer of the account
// and no agent's: the role its builds are read under, as the atlas reads them.
func (p *Prober) Holds(ctx context.Context, probe string) (bool, error) {
	if probe != ProbeBuild {
		return false, unknownProbe(probe)
	}
	err := proveAtlas(ctx, p.client, p.company, p.env, p.account)
	if _, refused := IsRefusal(err); refused {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("expo: prove the atlas's robot: %w", err)
	}
	return true, nil
}

// Run reads the latest build of target's project on its platform, of its
// profile where named.
func (p *Prober) Run(ctx context.Context, probe string, target map[string]string) (check.Observation, error) {
	if probe != ProbeBuild {
		return check.Observation{}, unknownProbe(probe)
	}
	slug, profile := target["project"], target["profile"]
	platform, label, ok := platformOf(target["platform"])
	if slug == "" || !ok {
		return check.Observation{}, fmt.Errorf("%w: expo.build reads a project on ios or android", check.ErrInvalid)
	}
	if err := proveAtlas(ctx, p.client, p.company, p.env, p.account); err != nil {
		return check.Observation{}, fmt.Errorf("expo: prove the atlas's robot: %w", err)
	}
	build, found, err := p.client.LatestBuild(ctx, p.account, slug, platform, profile)
	if Status(err) == http.StatusNotFound {
		return check.Observation{Values: map[string]string{},
			Said: "Expo holds no project " + slug + " on the account."}, nil
	}
	if err != nil {
		return check.Observation{}, fmt.Errorf("expo: read the latest build of %s: %w", slug, err)
	}
	of := label + " build of " + slug
	if profile != "" {
		of += " on profile " + profile
	}
	if !found {
		return check.Observation{Values: map[string]string{}, Said: "Expo holds no " + of + "."}, nil
	}
	// THE FILTER IS EXPO'S TO APPLY, so a build of another platform or
	// profile is a wrong answer, never a reading.
	if build.Platform != platform || (profile != "" && build.Profile != profile) {
		return check.Observation{}, fmt.Errorf("expo: asked for the latest %s, Expo answered another", of)
	}
	values := map[string]string{}
	typed(values, "status", build.Status)
	typed(values, "app_version", build.AppVersion)
	typed(values, "build_version", build.BuildVersion)
	if !build.UpdatedAt.IsZero() {
		typed(values, "updated_at", build.UpdatedAt.UTC().Format(time.RFC3339))
	}
	said := "The latest " + of + " has no status Crewlet can show."
	if status, ok := values["status"]; ok {
		said = "The latest " + of + " is " + strings.ToLower(strings.ReplaceAll(status, "_", " ")) + "."
	}
	result, _ := buildResult(build.Status)
	return check.Observation{Values: values, Said: said,
		Pending: result == atlas.ResultQueued || result == atlas.ResultRunning}, nil
}

// platformOf is a probe's platform as Expo's AppPlatform spells it, and as a
// person reads it.
func platformOf(platform string) (string, string, bool) {
	switch platform {
	case "ios":
		return PlatformIOS, "iOS", true
	case "android":
		return PlatformAndroid, "Android", true
	}
	return "", "", false
}

// typed sets field to value where it is a typed value, and leaves it absent
// where it is not, as a field the run found nothing for.
func typed(values map[string]string, field, value string) {
	if check.Typed(value) {
		values[field] = value
	}
}

func unknownProbe(probe string) error {
	return fmt.Errorf("%w: Expo offers no probe %q", check.ErrInvalid, probe)
}
