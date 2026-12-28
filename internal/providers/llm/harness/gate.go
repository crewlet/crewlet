package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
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
// internet what the entry itself names ([Provider.reach]), or of a run in a box, which
// has no other way out, admitting that alone.
func (p *Provider) openGate(ctx context.Context, seat string, checkout *Checkout) (callGate, error) {
	if p.box == nil && !p.profile.FetchesThroughProxy() {
		return callGate{}, nil
	}
	cfg, unread := p.reach(childEnv(p.profile, checkout, p.callEnv(), p.auth), loginTexts(&p.profile, checkout.Home))
	for _, at := range unread {
		if _, told := p.toldUnread.LoadOrStore(at, true); !told {
			// WHERE IT STANDS, never what stands there, which may hold a key.
			log.WarnContext(ctx, "harness_address_unread", "provider", p.key, "agent", p.harness, "at", at,
				"detail", "an address there names no host, so no call is let through to it: write it out, or take it away")
		}
	}
	told := func(event string) func(string, error) {
		return func(address string, why error) {
			// THE HOST AND PORT ALONE: a query may hold what a prompt put there.
			log.WarnContext(ctx, event, "provider", p.key, "agent", p.harness, "seat", seat,
				"address", address, "reason", why)
		}
	}
	cfg.Refused, cfg.Failed = told("harness_web_refused"), told("harness_web_failed")
	if p.box != nil {
		cfg.Env = wayOut(cfg.Env)
	}
	gate, err := webgate.Open(ctx, cfg)
	if err != nil {
		return callGate{}, err
	}
	return callGate{gate: gate}, nil
}

// wayOut is env, a run's in a box, over this machine's: its calls leave from here, through
// whatever proxy that has.
func wayOut(env map[string]string) map[string]string {
	way := hostbox.Inherit()
	maps.Copy(way, env)
	return way
}

// reach is what a call may reach beside the public internet: every address in its
// environment (a model gateway's, a telemetry collector's) and in the machine's
// own settings; in the arguments and files of its profile, where an entry's
// overrides put one, and in logins, the text of its credential files, where some
// harnesses keep their API's; and the services and metadata header of the cloud it
// signs in on. unread is where an address stands that names no host, as a
// placeholder does.
//
// THE ENVIRONMENT'S ADDRESSES AND THE SETTINGS' BOTH, whichever the harness calls
// by: Claude Code puts its settings' variables over its environment's, Qwen Code
// its environment's over its settings' (both measured). A cloud's switch is read as
// Claude Code reads it, the one harness behind the proxy that has any.
func (p *Provider) reach(env map[string]string, logins []placed) (cfg webgate.Config, unread []string) {
	var hosts map[string]hostVariable
	var texts []placed
	if p.box == nil {
		hosts, texts = hostSettings(p.profile.HostSettings)
	}
	over := maps.Clone(env)
	if over == nil {
		over = map[string]string{}
	}
	for _, v := range hosts {
		over[v.name] = v.value
	}
	cfg = webgate.Config{Env: env, Hosts: p.profile.RouteHosts(over)}
	if p.box != nil {
		// A BOX REACHES ITS MODEL'S ROUTE and what its entry names: no metadata
		// address, and nothing of this machine's settings, which its harness never reads.
		cfg.Closed, cfg.Hosts = true, p.profile.ModelHosts(over, p.model)
	}
	admit := func(at string, addresses []string) {
		for _, address := range addresses {
			if webgate.IsAddress(address) {
				cfg.Addresses = append(cfg.Addresses, address)
			} else {
				unread = append(unread, at)
			}
		}
	}
	for name, value := range env {
		admit(name, addressesOf(name, value))
	}
	for _, v := range hosts {
		admit(v.at, addressesOf(v.name, v.value))
	}
	for _, text := range slices.Concat(profileTexts(&p.profile), logins, texts) {
		admit(text.at, addressesIn(text.text))
	}
	slices.Sort(cfg.Addresses)
	cfg.Addresses = slices.Compact(cfg.Addresses)
	slices.Sort(unread)
	unread = slices.Compact(unread)
	if p.box != nil {
		return cfg, unread
	}
	for _, header := range p.profile.MetadataHeaders(over) {
		name, value, _ := strings.Cut(header, ": ")
		cfg.Metadata = append(cfg.Metadata, webgate.Header{Name: name, Value: value})
	}
	return cfg, unread
}

// placed is a text an address may stand in, and where it stands.
type placed struct{ at, text string }

// hostVariable is a variable a settings file sets, and the file.
type hostVariable struct{ name, value, at string }

// hostSettings is what the machine's settings files say of a call: the variables
// their `env` sets by name, a later file's over an earlier one's, and the text of
// each where the harness names an address outside that
// ([harnessprofile.HostSettings]). A file that cannot be read or parsed says
// nothing here: the harness reads it next, and says so itself.
func hostSettings(s *harnessprofile.HostSettings) (env map[string]hostVariable, texts []placed) {
	if s == nil {
		return nil, nil
	}
	env = map[string]hostVariable{}
	for _, pattern := range s.Files {
		files, _ := filepath.Glob(pattern) // in name order; its one error is a pattern Load refuses
		for _, file := range files {
			raw, err := os.ReadFile(file) //nolint:gosec // a path of the profile's, the machine's administrator's own file
			if err != nil {
				continue
			}
			if s.Whole {
				texts = append(texts, placed{file, unslashed(raw)})
			}
			var set struct {
				Env map[string]any `json:"env"`
			}
			if json.Unmarshal(raw, &set) != nil {
				continue
			}
			for name, value := range set.Env {
				env[name] = hostVariable{name, fmt.Sprint(value), file}
			}
		}
	}
	return env, texts
}

// profileTexts is every argument and file of p a call is given.
func profileTexts(p *harnessprofile.Profile) []placed {
	args := slices.Clone(p.CompleteArgs)
	files := slices.Clone(p.SeedFiles)
	if p.MCP != nil {
		args = slices.Concat(args, p.MCP.CompleteArgs, p.MCP.Args)
		files = append(files, p.MCP.Seed...)
	}
	var texts []placed
	for _, arg := range args {
		texts = append(texts, placed{"the profile's arguments", arg})
	}
	for _, f := range files {
		texts = append(texts, placed{"the profile's file " + f.Path, f.Content})
	}
	return texts
}

// loginTexts is the text of each credential file of p in home. One that cannot be
// read is left out: the harness, which reads it next, says why its call failed.
func loginTexts(p *harnessprofile.Profile, home string) []placed {
	var texts []placed
	for _, rel := range p.CredentialPaths {
		at, err := harnessprofile.UnderRoot(home, rel)
		if err != nil {
			continue
		}
		if raw, err := os.ReadFile(at); err == nil { //nolint:gosec // a path of the profile's under the seat's home
			texts = append(texts, placed{at, unslashed(raw)})
		}
	}
	return texts
}

// unslashed is raw with each slash as it reads: JSON may write one escaped.
func unslashed(raw []byte) string { return strings.ReplaceAll(string(raw), `\/`, "/") }

// bareAddresses are the variables whose value is an address with no scheme: where
// Google's client asks for a machine's metadata, in plain HTTP.
var bareAddresses = []string{"GCE_METADATA_HOST", "GCE_METADATA_IP"}

// addressesOf is the addresses the variable name names in value: value's own where
// it is one address, whatever its password holds, else each it lists. A proxy
// variable's is the operator's route, no address of the entry's.
func addressesOf(name, value string) []string {
	value = strings.TrimSpace(value)
	if webgate.IsProxyVariable(name) || value == "" {
		return nil
	}
	scheme, rest, found := strings.Cut(value, "://")
	if strings.Contains(rest, "://") {
		return addressesIn(value)
	}
	if !found && slices.Contains(bareAddresses, name) {
		scheme, rest, found = "http", value, true
	}
	if i := strings.IndexAny(rest, `/\?#`); i >= 0 {
		rest = rest[:i]
	}
	rest = rest[strings.LastIndex(rest, "@")+1:]
	u := &url.URL{Scheme: strings.ToLower(scheme), Host: rest}
	if found && slices.Contains([]string{"http", "https", "ws", "wss"}, u.Scheme) && oneHost.MatchString(rest) {
		return []string{webgate.AddressOf(u)}
	}
	return addressesIn(value)
}

// oneHost is a host, a bracketed address among them, and its port if it has one.
var oneHost = regexp.MustCompile(`^(\[[^\]]+\]|[^\s:\[\]"'` + "`" + `<>,;|{}]+)(:[0-9]+)?$`)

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
