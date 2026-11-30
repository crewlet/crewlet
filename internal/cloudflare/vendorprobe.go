package cloudflare

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
)

// The probes' names.
const (
	ProbeDNSRecord  = "dns_record"
	ProbeZoneStatus = "zone_status"
)

// The zone statuses on the way to active.
const (
	zoneInitializing = "initializing"
	zonePending      = "pending"
)

// dnsRead is the permission group a zone's records are read under, which
// the Read level grants.
const dnsRead = "DNS Read"

// The patterns the DNS probe's unbound parameters are held to: a lowercase
// name of letters, digits, - and _, optionally a wildcard (that it is under
// the zone is held when it runs), and the record types the probe reads.
var (
	recordNamePattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(\*\.)?([a-z0-9_]([a-z0-9_-]*[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	})
	recordTypePattern = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(A|AAAA|CNAME|TXT|MX|NS|CAA|SRV)$`)
	})
)

// Probes are Cloudflare's vendor probes ([check.Probe]), read with the
// provisioner token the atlas reads the account with. Built at first use: a
// pattern compiled at init is paid by every push's hook (cmd/crewlet's
// hookinit_test.go).
var Probes = sync.OnceValue(func() check.Probes {
	return check.Probes{
		{
			Integration: string(integration.KindCloudflare),
			Name:        ProbeDNSRecord,
			Params: []check.ProbeParam{
				{Name: "zone", Bound: true},
				{Name: "name", Pattern: recordNamePattern()},
				{Name: "type", Pattern: recordTypePattern()},
			},
			Fields:     []string{"exists", "content", "proxied"},
			Credential: "the provisioner's account API token",
			Permission: "Zone: Read and DNS: Read",
			Calls:      2,
			Said: "Whether a zone holds a DNS record of one name and type, and for an A, AAAA or CNAME " +
				"record what it points at and whether Cloudflare proxies it.",
		},
		{
			Integration: string(integration.KindCloudflare),
			Name:        ProbeZoneStatus,
			Params:      []check.ProbeParam{{Name: "zone", Bound: true}},
			Fields:      []string{"status"},
			Credential:  "the provisioner's account API token",
			Permission:  "Zone: Read",
			Calls:       1,
			Said:        "A zone's status at Cloudflare: initializing, pending, active or moved.",
		},
	}
})

// probeGroups is the permission groups probe reads under, by Cloudflare's
// API names.
func probeGroups(probe string) ([]string, bool) {
	switch probe {
	case ProbeDNSRecord:
		return []string{zoneRead.name, dnsRead}, true
	case ProbeZoneStatus:
		return []string{zoneRead.name}, true
	}
	return nil, false
}

// Prober runs Cloudflare's probes with the provisioner token.
type Prober struct {
	client *Client
}

// NewProber is Cloudflare's prober over the company's provisioner token, or
// [integration.ErrNotConfigured] where the company does not connect
// Cloudflare. A nil hc takes the client's own.
func NewProber(company *config.Company, env *config.Resolver, hc *http.Client) (*Prober, error) {
	client, err := companyClient(company, env, hc)
	if err != nil {
		return nil, err
	}
	return &Prober{client: client}, nil
}

// Holds reports whether the provisioner token is active and its own policy
// allows every group probe reads under.
func (p *Prober) Holds(ctx context.Context, probe string) (bool, error) {
	groups, ok := probeGroups(probe)
	if !ok {
		return false, unknownProbe(probe)
	}
	status, err := p.client.Verify(ctx)
	if err != nil {
		return false, fmt.Errorf("cloudflare: verify the provisioner token: %w", err)
	}
	if status.Status != StatusActive {
		return false, nil
	}
	own, shown, err := p.client.Token(ctx, status.ID)
	if Status(err) == http.StatusForbidden || (err == nil && !shown) {
		// NOT SHOWN: the connect check holds the provisioner token to every
		// provisioner group, Zone Read and DNS Read among them.
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("cloudflare: read the provisioner token's own permissions: %w", err)
	}
	catalogue, err := p.client.PermissionGroups(ctx)
	if err != nil {
		return false, fmt.Errorf("cloudflare: read the account's permission groups: %w", err)
	}
	return len(newCatalogue(p.client.AccountID(), catalogue, nil, nil).unheldOf(own.Policies, groups)) == 0, nil
}

// Run reads target once.
func (p *Prober) Run(ctx context.Context, probe string, target map[string]string) (check.Observation, error) {
	switch probe {
	case ProbeDNSRecord:
		return p.dnsRecord(ctx, target)
	case ProbeZoneStatus:
		return p.zoneStatus(ctx, target)
	}
	return check.Observation{}, unknownProbe(probe)
}

func (p *Prober) zoneStatus(ctx context.Context, target map[string]string) (check.Observation, error) {
	name := config.CloudflareZoneKey(target["zone"])
	if name == "" {
		return check.Observation{}, fmt.Errorf("%w: cloudflare.zone_status reads a zone", check.ErrInvalid)
	}
	zone, found, err := p.client.ZoneNamed(ctx, name)
	if err != nil {
		return check.Observation{}, fmt.Errorf("cloudflare: read the zone %s: %w", name, err)
	}
	if !found {
		return noZone(name), nil
	}
	values := map[string]string{}
	typed(values, "status", zone.Status)
	said := "The zone " + name + " has no status Crewlet can show."
	if status, ok := values["status"]; ok {
		said = "The zone " + name + " is " + status + "."
	}
	// ON ITS WAY TO ACTIVE: Cloudflare is still waiting on the nameservers.
	return check.Observation{Values: values, Said: said,
		Pending: zone.Status == zoneInitializing || zone.Status == zonePending}, nil
}

func (p *Prober) dnsRecord(ctx context.Context, target map[string]string) (check.Observation, error) {
	zoneName := config.CloudflareZoneKey(target["zone"])
	name, recordType := target["name"], target["type"]
	if zoneName == "" || recordType == "" || (name != zoneName && !strings.HasSuffix(name, "."+zoneName)) {
		return check.Observation{}, fmt.Errorf("%w: cloudflare.dns_record reads a name under its zone %s",
			check.ErrInvalid, zoneName)
	}
	zone, found, err := p.client.ZoneNamed(ctx, zoneName)
	if err != nil {
		return check.Observation{}, fmt.Errorf("cloudflare: read the zone %s: %w", zoneName, err)
	}
	if !found {
		return noZone(zoneName), nil
	}
	records, err := p.client.DNSRecordsNamed(ctx, zone.ID, name, recordType)
	if err != nil {
		return check.Observation{}, fmt.Errorf("cloudflare: read the %s records of %s: %w", recordType, name, err)
	}
	values := map[string]string{"exists": strconv.FormatBool(len(records) > 0)}
	if len(records) == 0 {
		return check.Observation{Values: values,
			Said: "Cloudflare holds no " + recordType + " record named " + name + "."}, nil
	}
	said := "The " + recordType + " record " + name + " exists"
	if len(records) > 1 {
		said = "There are " + strconv.Itoa(len(records)) + " " + recordType + " records named " + name
	}
	// AN ADDRESS OR A NAME ONLY: every other type's content, a TXT record's
	// above all, is somebody's words, and the client never decodes it.
	if slices.Contains([]string{RecordA, RecordAAAA, RecordCNAME}, recordType) {
		if len(records) == 1 {
			typed(values, "content", records[0].Content)
		}
		if !slices.ContainsFunc(records, func(r DNSRecord) bool { return r.Proxied != records[0].Proxied }) {
			values["proxied"] = strconv.FormatBool(records[0].Proxied)
		}
	}
	if content, ok := values["content"]; ok {
		said = "The " + recordType + " record " + name + " points at " + content
	}
	switch values["proxied"] {
	case "true":
		said += ", proxied by Cloudflare"
	case "false":
		said += ", not proxied"
	}
	return check.Observation{Values: values, Said: said + "."}, nil
}

// noZone is the reading of a zone the token sees no zone of that name for.
func noZone(name string) check.Observation {
	return check.Observation{Values: map[string]string{}, Said: "Cloudflare shows no zone " + name + " in the account."}
}

// typed sets field to value where it is a typed value, and leaves it absent
// where it is not, as a field the run found nothing for.
func typed(values map[string]string, field, value string) {
	if check.Typed(value) {
		values[field] = value
	}
}

func unknownProbe(probe string) error {
	return fmt.Errorf("%w: Cloudflare offers no probe %q", check.ErrInvalid, probe)
}
