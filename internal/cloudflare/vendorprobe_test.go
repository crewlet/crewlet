package cloudflare_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	checks "github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/cloudflare"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// probeFake is the atlas's account with a name two A records answer for, and
// a TXT record whose words are shaped like a typed value.
func probeFake() *fakeCloudflare {
	f := atlasFake()
	f.records[zoneExampleID] = append(f.records[zoneExampleID],
		map[string]any{"id": "rec-verify", "type": "TXT", "name": "verify.example.com", "content": txtCanary},
		map[string]any{"id": "rec-lb1", "type": "A", "name": "lb.example.com", "content": "203.0.113.1", "proxied": false},
		map[string]any{"id": "rec-lb2", "type": "A", "name": "lb.example.com", "content": "203.0.113.2", "proxied": false})
	return f
}

func cloudflareProber(t *testing.T, f *fakeCloudflare) *cloudflare.Prober {
	t.Helper()
	in := atlasInput(t, f)
	p, err := cloudflare.NewProber(in.Config, in.Env, in.HTTP)
	if err != nil {
		t.Fatalf("NewProber: %v", err)
	}
	return p
}

// declaredTyped fails a test whose observation holds a field the probe does
// not declare or a value that is not typed.
func declaredTyped(t *testing.T, probe string, values map[string]string) {
	t.Helper()
	p, ok := cloudflare.Probes().Lookup(string(integration.KindCloudflare), probe)
	if !ok {
		t.Fatalf("Cloudflare declares no probe %s", probe)
	}
	for field, value := range values {
		if !checks.Typed(value) || !slices.Contains(p.Fields, field) {
			t.Errorf("%s answered %s = %q, not a declared typed value", probe, field, value)
		}
	}
}

// EVERY CLOUDFLARE PROBE IS DECLARED WHOLE, under the integration's own kind.
func TestEveryCloudflareProbeIsDeclaredWhole(t *testing.T) {
	t.Parallel()
	if len(cloudflare.Probes()) == 0 {
		t.Fatal("Cloudflare declares no probe")
	}
	for _, p := range cloudflare.Probes() {
		if err := p.Check(); err != nil {
			t.Errorf("%s: %v", p.Name, err)
		}
		if p.Integration != string(integration.KindCloudflare) {
			t.Errorf("%s names integration %q", p.Name, p.Integration)
		}
	}
}

// THE DNS PROBE SAYS WHETHER A RECORD EXISTS, and for an address or a name
// what it points at and whether it is proxied: content only where one record
// answers, proxied only where every record agrees, both only for A, AAAA and
// CNAME.
//
// Mutation: read the content of every type, and the MX record answers its
// mail host.
func TestTheDNSProbeSaysWhetherARecordExistsAndWhereItPoints(t *testing.T) {
	t.Parallel()
	f := probeFake()
	p := cloudflareProber(t, f)
	for _, tc := range []struct {
		name, kind string
		want       map[string]string
		said       string
	}{
		{"api.example.com", "A", map[string]string{"exists": "true", "content": "9.9.9.9", "proxied": "true"},
			"The A record api.example.com points at 9.9.9.9, proxied by Cloudflare."},
		{"api.example.com", "AAAA", map[string]string{"exists": "true", "content": "2620:fe::fe", "proxied": "true"},
			"The AAAA record api.example.com points at 2620:fe::fe, proxied by Cloudflare."},
		{"docs.example.com", "CNAME", map[string]string{"exists": "true", "content": "acme.pages.dev", "proxied": "false"},
			"The CNAME record docs.example.com points at acme.pages.dev, not proxied."},
		{"lb.example.com", "A", map[string]string{"exists": "true", "proxied": "false"},
			"There are 2 A records named lb.example.com, not proxied."},
		{"example.com", "MX", map[string]string{"exists": "true"}, "The MX record example.com exists."},
		{"_dmarc.example.com", "TXT", map[string]string{"exists": "true"}, "The TXT record _dmarc.example.com exists."},
		{"nope.example.com", "A", map[string]string{"exists": "false"},
			"Cloudflare holds no A record named nope.example.com."},
	} {
		obs, err := p.Run(t.Context(), cloudflare.ProbeDNSRecord,
			map[string]string{"zone": zoneExampleName, "name": tc.name, "type": tc.kind})
		if err != nil {
			t.Fatalf("%s %s: %v", tc.kind, tc.name, err)
		}
		if !maps.Equal(obs.Values, tc.want) || obs.Said != tc.said {
			t.Errorf("%s %s = %v %q, want %v %q", tc.kind, tc.name, obs.Values, obs.Said, tc.want, tc.said)
		}
		declaredTyped(t, cloudflare.ProbeDNSRecord, obs.Values)
	}
	obs, err := p.Run(t.Context(), cloudflare.ProbeDNSRecord,
		map[string]string{"zone": "example.invalid", "name": "www.example.invalid", "type": "A"})
	if err != nil || len(obs.Values) != 0 || obs.Said != "Cloudflare shows no zone example.invalid in the account." {
		t.Errorf("a zone the account lacks = %v %q, %v", obs.Values, obs.Said, err)
	}
	f.onlyCloudflare(t)
}

// THE ZONE PROBE ANSWERS THE ZONE'S STATUS, and nothing for a zone the
// account lacks; a zone on its way to active is pending. Mutation: settle a
// pending or initializing zone, or mark an active one pending, and this fails.
func TestTheZoneProbeAnswersTheZonesStatus(t *testing.T) {
	t.Parallel()
	f := probeFake()
	f.zones[1].Status = "pending"
	f.zones[2].Status = "initializing"
	p := cloudflareProber(t, f)
	for zone, want := range map[string]map[string]string{
		zoneExampleName:   {"status": "active"},
		zoneOtherName:     {"status": "pending"},
		"example.net":     {"status": "initializing"},
		"example.invalid": {},
	} {
		obs, err := p.Run(t.Context(), cloudflare.ProbeZoneStatus, map[string]string{"zone": zone})
		if err != nil {
			t.Fatalf("%s: %v", zone, err)
		}
		if !maps.Equal(obs.Values, want) {
			t.Errorf("%s = %v, want %v", zone, obs.Values, want)
		}
		if pending := want["status"] == "pending" || want["status"] == "initializing"; obs.Pending != pending {
			t.Errorf("%s pending = %v, want %v", zone, obs.Pending, pending)
		}
		if status, ok := want["status"]; ok && obs.Said != "The zone "+zone+" is "+status+"." {
			t.Errorf("%s said %q", zone, obs.Said)
		}
		declaredTyped(t, cloudflare.ProbeZoneStatus, obs.Values)
	}
}

// A RECORD'S WORDS NEVER REACH A CHECK: a TXT record's content, even one
// shaped like a typed value, a record's comment and its tags are in no value
// and no sentence.
//
// Mutation: decode every record's content and answer it for every type, and
// the TXT record's words are the observation's content.
func TestARecordsWordsNeverReachTheObservation(t *testing.T) {
	t.Parallel()
	f := probeFake()
	p := cloudflareProber(t, f)
	for _, rec := range f.records[zoneExampleID] {
		name, kind := rec["name"].(string), rec["type"].(string)
		obs, err := p.Run(t.Context(), cloudflare.ProbeDNSRecord,
			map[string]string{"zone": zoneExampleName, "name": name, "type": kind})
		if err != nil {
			t.Fatalf("%s %s: %v", kind, name, err)
		}
		for _, said := range append(slices.Collect(maps.Values(obs.Values)), obs.Said) {
			if strings.Contains(said, txtCanary) || strings.Contains(said, "DMARC") ||
				strings.Contains(said, "the api") || strings.Contains(said, "env:prod") {
				t.Errorf("%s %s: a record's words reached the observation: %q", kind, name, said)
			}
		}
	}
}

// THE DNS PROBE HOLDS A NAME TO A LOWERCASE HOST NAME'S SHAPE, a wildcard
// and the underscore labels of TXT and SRV records included.
func TestTheDNSProbeHoldsANameToAHostNamesShape(t *testing.T) {
	t.Parallel()
	p, _ := cloudflare.Probes().Lookup(string(integration.KindCloudflare), cloudflare.ProbeDNSRecord)
	name := p.Params[slices.IndexFunc(p.Params, func(q checks.ProbeParam) bool { return q.Name == "name" })].Pattern
	for value, want := range map[string]bool{
		"example.com": true, "api.example.com": true, "*.example.com": true, "_dmarc.example.com": true,
		"_sip._tcp.example.com": true, "xn--bcher-kva.example": true,
		"": false, "example": false, "Api.example.com": false, "a..example.com": false, "-a.example.com": false,
		"a.example.com.": false, "api.*.example.com": false, "a.example.com/x": false, "a example.com": false,
	} {
		if name.MatchString(value) != want {
			t.Errorf("name %q matches %v, want %v", value, !want, want)
		}
	}
}

// A PROBE HOLDS ONLY WHERE THE PROVISIONER TOKEN IS ACTIVE AND ITS OWN POLICY
// ALLOWS EVERY GROUP THE PROBE READS UNDER; where Cloudflare will not show
// that policy, the groups the connect check holds the token to answer.
//
// Mutation: answer true without reading the policy, and a token without DNS
// Read holds the DNS probe.
func TestACloudflareProbeHoldsOnlyWhereTheTokenAllowsItsRead(t *testing.T) {
	t.Parallel()
	f := probeFake()
	p := cloudflareProber(t, f)
	holds := func(probe string) bool {
		t.Helper()
		held, err := p.Holds(t.Context(), probe)
		if err != nil {
			t.Fatalf("Holds %s: %v", probe, err)
		}
		return held
	}
	if !holds(cloudflare.ProbeDNSRecord) || !holds(cloudflare.ProbeZoneStatus) {
		t.Fatal("a token holding every group does not hold the probes")
	}
	f.set(func(f *fakeCloudflare) {
		groups := slices.DeleteFunc(slices.Clone(f.provisionerOwn[0].PermissionGroups),
			func(g cloudflare.GroupRef) bool { return g.ID == groupID("DNS Read") })
		f.provisionerOwn = []cloudflare.Policy{{Effect: "allow", PermissionGroups: groups,
			Resources: f.provisionerOwn[0].Resources}}
	})
	if holds(cloudflare.ProbeDNSRecord) || !holds(cloudflare.ProbeZoneStatus) {
		t.Error("a token without DNS Read: the DNS probe holds, or the zone probe does not")
	}
	f.set(func(f *fakeCloudflare) { f.refuse["get"] = http.StatusForbidden })
	if !holds(cloudflare.ProbeDNSRecord) {
		t.Error("a token whose policy is not shown does not hold what the connect check holds it to")
	}
	for _, group := range []string{"Zone Read", "DNS Read"} {
		if !slices.Contains(cloudflare.ProvisionerGroups(), group) {
			t.Errorf("the connect check does not hold the token to %s", group)
		}
	}
	f.set(func(f *fakeCloudflare) { f.provisionerStatus = cloudflare.StatusDisabled })
	if holds(cloudflare.ProbeZoneStatus) {
		t.Error("a disabled token holds the zone probe")
	}
}

// A PROBE OR A TARGET CLOUDFLARE DOES NOT DECLARE IS REFUSED, before any
// call: a name outside its zone above all.
func TestAnUndeclaredCloudflareProbeIsRefused(t *testing.T) {
	t.Parallel()
	f := probeFake()
	p := cloudflareProber(t, f)
	if _, err := p.Holds(t.Context(), "load_balancer"); !errors.Is(err, checks.ErrInvalid) {
		t.Errorf("Holds of an unknown probe = %v", err)
	}
	if _, err := p.Run(t.Context(), "load_balancer", map[string]string{"zone": zoneExampleName}); !errors.Is(err, checks.ErrInvalid) {
		t.Errorf("Run of an unknown probe = %v", err)
	}
	for _, name := range []string{"api.example.org", "evilexample.com"} {
		_, err := p.Run(t.Context(), cloudflare.ProbeDNSRecord,
			map[string]string{"zone": zoneExampleName, "name": name, "type": "A"})
		if !errors.Is(err, checks.ErrInvalid) {
			t.Errorf("a name outside the zone, %s = %v", name, err)
		}
	}
	f.set(func(f *fakeCloudflare) {
		if len(f.requests) > 0 {
			t.Errorf("a refused probe called Cloudflare: %v", f.requests)
		}
	})
}

// A RATE LIMIT CLOUDFLARE KEEPS ANSWERING REACHES THE CALLER AS THE 429 IT
// IS, so a watch backs off.
func TestACloudflareRateLimitReachesTheCaller(t *testing.T) {
	t.Parallel()
	f := probeFake()
	f.limited["dns"] = 10
	_, err := cloudflareProber(t, f).Run(t.Context(), cloudflare.ProbeDNSRecord,
		map[string]string{"zone": zoneExampleName, "name": "api.example.com", "type": "A"})
	if api, ok := errors.AsType[*cloudflare.APIError](err); !ok || api.Status != http.StatusTooManyRequests {
		t.Fatalf("a lasting rate limit = %v, want the 429", err)
	}
}

// A COMPANY THAT DOES NOT CONNECT CLOUDFLARE HAS NO CLOUDFLARE PROBER.
func TestNoCloudflareBlockIsNoProber(t *testing.T) {
	t.Parallel()
	_, err := cloudflare.NewProber(&config.Company{Name: "Acme"}, config.NewResolver(config.MapSource{}), nil)
	if !errors.Is(err, integration.ErrNotConfigured) {
		t.Fatalf("NewProber with no block = %v", err)
	}
}
