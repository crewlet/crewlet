package harness

import (
	"context"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/webgate"
)

// callGate is the proxy one call runs behind; its zero value is a call that needs
// none.
type callGate struct{ gate *webgate.Gate }

// openGate opens the proxy of a call whose web fetch one holds
// ([harnessprofile.Profile.FetchesThroughProxy]), admitting beside the public
// internet what the entry itself names ([Provider.reach]).
func (p *Provider) openGate(ctx context.Context, seat string, checkout *Checkout) (callGate, error) {
	if !p.profile.FetchesThroughProxy() {
		return callGate{}, nil
	}
	cfg := p.reach(childEnv(p.profile, checkout, p.callEnv(), p.auth), loginTexts(&p.profile, checkout.Home))
	told := func(event string) func(string, error) {
		return func(address string, why error) {
			// THE HOST AND PORT ALONE: a query may hold what a prompt put there.
			log.WarnContext(ctx, event, "provider", p.key, "agent", p.harness, "seat", seat,
				"address", address, "reason", why)
		}
	}
	cfg.Refused, cfg.Failed = told("harness_web_refused"), told("harness_web_failed")
	gate, err := webgate.Open(ctx, cfg)
	if err != nil {
		return callGate{}, err
	}
	return callGate{gate: gate}, nil
}

// reach is what a call may reach beside the public internet: every address in its
// environment (a model gateway's, a telemetry collector's), in the arguments and
// files of its profile, where an entry's overrides put one, and in logins, the
// text of its credential files, where some harnesses keep their API's; and the
// services and metadata header of the cloud it signs in on.
func (p *Provider) reach(env map[string]string, logins []string) webgate.Config {
	cfg := webgate.Config{Env: env, Hosts: p.profile.RouteHosts(env)}
	for name, value := range env {
		if !webgate.IsProxyVariable(name) {
			cfg.Addresses = append(cfg.Addresses, addressesIn(value)...)
		}
	}
	for _, text := range slices.Concat(profileTexts(&p.profile), logins) {
		cfg.Addresses = append(cfg.Addresses, addressesIn(text)...)
	}
	slices.Sort(cfg.Addresses)
	cfg.Addresses = slices.Compact(cfg.Addresses)
	for _, header := range p.profile.MetadataHeaders(env) {
		name, value, _ := strings.Cut(header, ": ")
		cfg.Metadata = append(cfg.Metadata, webgate.Header{Name: name, Value: value})
	}
	return cfg
}

// profileTexts is every argument and file of p a call is given.
func profileTexts(p *harnessprofile.Profile) []string {
	texts := slices.Clone(p.CompleteArgs)
	files := slices.Clone(p.SeedFiles)
	if p.MCP != nil {
		texts = slices.Concat(texts, p.MCP.CompleteArgs, p.MCP.Args)
		files = append(files, p.MCP.Seed...)
	}
	for _, f := range files {
		texts = append(texts, f.Content)
	}
	return texts
}

// loginTexts is the text of each credential file of p in home. One that cannot be
// read is left out: the harness, which reads it next, says why its call failed.
func loginTexts(p *harnessprofile.Profile, home string) []string {
	var texts []string
	for _, rel := range p.CredentialPaths {
		at, err := harnessprofile.UnderRoot(home, rel)
		if err != nil {
			continue
		}
		if raw, err := os.ReadFile(at); err == nil { //nolint:gosec // a path of the profile's under the seat's home
			// JSON may write a slash escaped.
			texts = append(texts, strings.ReplaceAll(string(raw), `\/`, "/"))
		}
	}
	return texts
}

// writtenAddress is an absolute address inside a longer text.
var writtenAddress = regexp.MustCompile("(?i)\\b(?:https?|wss?)://[^\\s\"'`<>\\\\,;|{}]+")

// addressesIn is the host and port of each absolute address text holds.
func addressesIn(text string) []string {
	var out []string
	for _, written := range writtenAddress.FindAllString(text, -1) {
		if u, err := url.Parse(written); err == nil && u.Hostname() != "" {
			out = append(out, webgate.AddressOf(u))
		}
	}
	return out
}

// environ is env rendered for the call, pointed at its proxy where it has one.
func (g callGate) environ(env map[string]string) []string {
	if g.gate != nil {
		g.gate.Point(env)
	}
	return hostbox.Environ(env)
}

// close ends the proxy with every connection through it.
func (g callGate) close() {
	if g.gate != nil {
		g.gate.Close()
	}
}
