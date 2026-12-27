// Package outside is how Crewlet links a page at an integration's vendor: a
// closed set of roots, each an address prefix every value of which is the
// company's, that a page's path extends. An integration's setup steps link
// these pages, and Ask Crewlet offers them as a card a person opens in a new
// tab.
//
// # An outside page is the engine's, never the model's
//
// A link a model writes may come from words it read (a task, a page, a
// message), so the assistant never writes one (ADR-0061). A root here is
// built by the engine alone: its host is the vendor's, and every value its
// leading segments and declared query take is the company's own (its config,
// read by the engine, or a record the engine itself holds), held to a strict
// pattern and escaped. A value a tool argument, a task or a page names is
// only ever matched against those values, never written into an address.
//
// A model may extend a root with a path held to one grammar ([CheckPath]):
// unreserved characters, at most [MaxSegments] segments and [MaxPathBytes]
// bytes, no traversal and no credential shape. It never supplies a host, a
// bound segment, a query or a fragment, and each vendor refuses the tails
// that sign in, consent, install, download or leave the host ([Vendor.Deny]).
//
// # Places are shortcuts
//
// A [Place] is a root plus a declared tail, with the page's own words. A
// path that equals a place's tail is labelled with that place's words, so a
// declared page and a composed one read apart.
//
// # A module's pages
//
// An installed module's file names its vendor's pages ([module.Page]), and [Of]
// makes each connection to one a [Vendor] beside this build's own. The file is
// the vendor's table: it writes the addresses, a value is the company's, and
// [everywhere] is refused whatever it says.
//
// # A leaf
//
// Integration packages import this one for the URL constants their setup
// steps link, so it imports no integration package; the assistant reaches
// it without reaching any vendor's client.
package outside

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/words"
)

// Root is an address prefix every value of which is the company's, which a
// model may extend with a path.
type Root struct {
	// ID names the root within its vendor ("repo").
	ID string
	// Label is the root in the vendor's words, outermost first; a part may
	// hold one of the root's parameters ("{repo}").
	Label []string
	// URL is the host, the bound leading segments and a declared query, each
	// `{param}` filled from one of the company's values.
	URL string
	// Which is the parameter the company may hold several values of, which
	// one of them a caller picks; "" where each parameter has one value.
	Which string
	// Tail reports whether a path may follow: false for a root whose pages
	// need a query or fragment no path can carry.
	Tail bool
	// Deny are tails refused under this root alone, beside its vendor's.
	Deny []string
}

// Place is a shortcut: a declared tail under a root, with the page's words.
type Place struct {
	// ID names the place within its vendor ("users").
	ID string
	// Root is the root the place is under.
	Root string
	// Tail is the path under the root, "" for the root itself. Being
	// declared, it may carry a fixed query ("?to=/:account/api-tokens").
	Tail string
	// Label is the place in the vendor's own words, outermost first; a part
	// may hold one of its root's parameters.
	Label []string
}

// Param is the grammar a parameter's value is held to: a pattern, or a
// closed set where the value names a host.
type Param struct {
	Pattern *regexp.Regexp
	// Hosts, where set, is the closed set the value is one of, and the
	// parameter fills an address's host.
	Hosts []string
	// Host marks a parameter whose value, held to Pattern, is a host the
	// company configured (a self-hosted server); it fills an address's host
	// and joins the vendor's hosts for that company.
	Host bool
	// HostSuffix, for a Host parameter, follows the value in the host it
	// names ("us-east-1" opens "us-east-1.console.aws.amazon.com").
	HostSuffix string
	// Pair, where set, is the parameter this one's values stand beside,
	// index for index: the value taken is the one beside Pair's chosen value.
	Pair string
	// Atlas, where set, reads the value from an atlas entry the engine holds:
	// the entry's key is Atlas, the vendor's other values filled, then the
	// value up to any `#` ("expo.dev/{account_name}/").
	Atlas string
	// AtlasKind is the kind of atlas entry the value is read from.
	AtlasKind string
	// AtlasOwner prefixes the value with the key's segment before it, so an
	// entry under "github.com/{org}/" answers "acme/web".
	AtlasOwner bool
}

// Vendor is one integration's roots, shortcuts, the hosts they open, and
// where its values come from.
type Vendor struct {
	// Kind is the integration's kind ("google_play").
	Kind string
	// Names are what the vendor is called in prose, beside its home's label and
	// [consoleNames].
	Names []string
	// Hosts are every fixed host a root may open, and HostsOf those that hold
	// parameters ("app.{company.site}").
	Hosts   []string
	HostsOf []string
	// Params are the grammar and source of each bound value.
	Params map[string]Param
	// Roots are the vendor's roots, its home first: a home takes nothing but
	// [Vendor.Values]' defaults, so it can always be offered.
	Roots []Root
	// Places are labelled shortcuts, each a root plus a fixed tail.
	Places []Place
	// Deny are tail prefixes refused: sign-in, consent, install, download and
	// off-host redirects. A `*` segment matches any one segment.
	Deny []string
	// Values are the company's values of each parameter, read from c, each
	// passed through deref (a `${VAR}` resolved where the caller can). A nil
	// c answers only the defaults, such as Datadog's default site.
	Values func(c *config.Company, deref func(string) string) Values
}

// Values are a company's values of each parameter.
type Values map[string][]string

// Target is what a tool call names: a shortcut, or a root with a path.
type Target struct{ Place, Root, Which, Path string }

// Link is a page built for one company.
type Link struct {
	Kind string
	// Place is the shortcut the page is, "" for a composed page.
	Place string
	Root  string
	// Path is the tail as built, "" for the root itself.
	Path string
	// Declared is true for a shortcut, whose label is the vendor's words.
	Declared bool
	// Label is the page's words with its parameters filled.
	Label []string
	URL   string
	Host  string
	// Which is the value the caller picked, "" for none.
	Which string
}

// Errors a build answers.
var (
	ErrUnknown   = errors.New("outside: no such page")
	ErrNoValue   = errors.New("outside: the company holds no value for this page")
	ErrNotOne    = errors.New("outside: the value is not one the company holds")
	ErrRefused   = errors.New("outside: the address is not one of the vendor's")
	ErrAmbiguous = errors.New("outside: the company holds several values for this page")
	ErrPath      = errors.New("outside: the path is not one a link may carry")
)

// The tail grammar's bounds: every console address the integration docs link
// is at most 5 segments below its root, and a longer path only carries words.
const (
	MaxSegments  = 8
	MaxPathBytes = 160
)

// segment is one path segment: RFC 3986's unreserved set, so nothing needs
// escaping and no `%`, `@`, `:`, `;` or `\` can appear. It never starts with
// a dot; GitLab's `-` separator segment is one.
var segment = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,63}$`)
})

// CheckPath holds a model's path to the tail grammar.
func CheckPath(path string) error {
	if path == "" {
		return nil
	}
	if len(path) > MaxPathBytes {
		return fmt.Errorf("%w: %d bytes is more than %d", ErrPath, len(path), MaxPathBytes)
	}
	parts := strings.Split(path, "/")
	if len(parts) > MaxSegments {
		return fmt.Errorf("%w: %d segments is more than %d", ErrPath, len(parts), MaxSegments)
	}
	for _, s := range parts {
		switch {
		case s == "." || s == "..":
			return fmt.Errorf("%w: %q leaves the root", ErrPath, s)
		case !segment().MatchString(s):
			return fmt.Errorf("%w: %q is not letters, digits and . _ ~ - (no query, fragment or "+
				"escape)", ErrPath, s)
		case redact.Secrets(s) != s:
			return fmt.Errorf("%w: a segment is shaped like a credential", ErrPath)
		}
	}
	return nil
}

// Home is v's home root.
func (v Vendor) Home() Root { return v.Roots[0] }

// Root is the root of v named id.
func (v Vendor) Root(id string) (Root, bool) {
	i := slices.IndexFunc(v.Roots, func(r Root) bool { return r.ID == id })
	if i < 0 {
		return Root{}, false
	}
	return v.Roots[i], true
}

// Place is the shortcut of v named id.
func (v Vendor) Place(id string) (Place, bool) {
	i := slices.IndexFunc(v.Places, func(p Place) bool { return p.ID == id })
	if i < 0 {
		return Place{}, false
	}
	return v.Places[i], true
}

// RootIDs are v's root ids, in order.
func (v Vendor) RootIDs() []string {
	out := make([]string, 0, len(v.Roots))
	for _, r := range v.Roots {
		out = append(out, r.ID)
	}
	return out
}

// PlaceIDs are v's shortcut ids, in order.
func (v Vendor) PlaceIDs() []string {
	out := make([]string, 0, len(v.Places))
	for _, p := range v.Places {
		out = append(out, p.ID)
	}
	return out
}

// placeholder matches one `{param}` of a template, compiled at first use.
var placeholder = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{([a-z0-9_.]+)\}`) })

// ParamsOf are the parameters r's address and label take, in order, each once.
func ParamsOf(r Root) []string {
	var out []string
	for _, m := range placeholder().FindAllStringSubmatch(r.URL+" "+strings.Join(r.Label, " "), -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// Denied reports whether path falls under one of v's deny prefixes.
func (v Vendor) Denied(path string) bool { return deniedIn(v.Deny, splitPath(path), 0) }

// deniedIn reports whether a prefix of deny matches a run of segments that
// reaches at or past from, where the caller's path starts: a root's own
// segments never deny it, and a path cannot finish a refused run they begin.
func deniedIn(deny, segments []string, from int) bool {
	for _, d := range deny {
		prefix := strings.Split(d, "/")
		for start := 0; start+len(prefix) <= len(segments); start++ {
			if start+len(prefix) <= from {
				continue
			}
			match := true
			for i, p := range prefix {
				if p != "*" && !strings.EqualFold(p, segments[start+i]) {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
	}
	return false
}

// Resolve is the page t names, built from the company's values: a shortcut,
// or a root extended by a path held to the tail grammar and v's deny list.
// A path that equals a shortcut's tail is labelled with that shortcut's words.
func (v Vendor) Resolve(t Target, values Values) (Link, error) {
	var (
		place Place
		tail  = t.Path
	)
	switch {
	case t.Place != "":
		p, ok := v.Place(t.Place)
		if !ok {
			return Link{}, fmt.Errorf("%w: %s has no shortcut %q; its shortcuts are %s", ErrUnknown, v.Kind,
				t.Place, words.Or(v.PlaceIDs()))
		}
		place, tail = p, p.Tail
	default:
		root, ok := v.Root(t.Root)
		if !ok {
			return Link{}, fmt.Errorf("%w: %s has no root %q; its roots are %s", ErrUnknown, v.Kind,
				t.Root, words.Or(v.RootIDs()))
		}
		tail = strings.Trim(tail, "/")
		if tail != "" && !root.Tail {
			return Link{}, fmt.Errorf("%w: %s's %s takes no path; open it alone or name a shortcut", ErrPath,
				v.Kind, root.ID)
		}
		if err := CheckPath(tail); err != nil {
			return Link{}, err
		}
		if i := slices.IndexFunc(v.Places, func(p Place) bool {
			return p.Root == root.ID && strings.EqualFold(p.Tail, tail)
		}); i >= 0 {
			place = v.Places[i]
		}
	}
	rootID := t.Root
	if place.ID != "" {
		rootID = place.Root
	}
	root, _ := v.Root(rootID)
	chosen, err := v.choose(root, values, t.Which)
	if err != nil {
		return Link{}, err
	}
	address, err := v.fill(root.URL, tail, chosen)
	if err != nil {
		return Link{}, err
	}
	u, _ := url.Parse(address)
	if place.ID == "" && tail != "" {
		full := splitPath(strings.Trim(u.Path, "/"))
		if deniedIn(slices.Concat(v.Deny, root.Deny), full, len(full)-len(splitPath(tail))) {
			return Link{}, fmt.Errorf("%w: %s refuses %s pages (sign-in, consent, install, download or "+
				"leaving the site)", ErrPath, v.Kind, tail)
		}
	}
	link := Link{Kind: v.Kind, Root: root.ID, Path: tail, URL: address, Which: chosen[root.Which],
		Host: u.Host}
	if place.ID != "" {
		link.Place, link.Declared, link.Path = place.ID, true, place.Tail
		link.Label = fillLabel(place.Label, chosen)
	} else {
		link.Label = append(fillLabel(root.Label, chosen), splitPath(tail)...)
	}
	return link, nil
}

// splitPath is a path's segments, none for an empty one.
func splitPath(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, "/")
}

// fillLabel is label with each parameter filled with its chosen value.
func fillLabel(label []string, chosen map[string]string) []string {
	out := make([]string, len(label))
	for i, part := range label {
		out[i] = placeholder().ReplaceAllStringFunc(part, func(m string) string { return chosen[m[1:len(m)-1]] })
	}
	return out
}

// choose is each parameter r takes, picked from the company's values and
// held to its grammar.
func (v Vendor) choose(r Root, values Values, which string) (map[string]string, error) {
	chosen := map[string]string{}
	params := ParamsOf(r)
	// A PAIRED VALUE IS TAKEN LAST, beside the value its pair chose.
	slices.SortStableFunc(params, func(a, b string) int {
		return cmpBool(v.Params[a].Pair != "", v.Params[b].Pair != "")
	})
	for _, param := range params {
		have := values[param]
		if pair := v.Params[param].Pair; pair != "" {
			i := slices.Index(values[pair], chosen[pair])
			if i < 0 || i >= len(have) {
				return nil, fmt.Errorf("%w: %s %s takes %s beside %s", ErrNoValue, v.Kind, r.ID, said(param), said(pair))
			}
			have = have[i : i+1]
		}
		var value string
		switch {
		case param == r.Which && which != "":
			i := slices.IndexFunc(have, func(h string) bool { return strings.EqualFold(h, which) })
			if i < 0 {
				return nil, fmt.Errorf("%w: %q is not one of %s", ErrNotOne, which, words.Or(have))
			}
			value = have[i]
		case len(have) == 0:
			return nil, fmt.Errorf("%w: %s %s takes %s", ErrNoValue, v.Kind, r.ID, said(param))
		case len(have) > 1:
			return nil, fmt.Errorf("%w: %s %s takes one %s of %s", ErrAmbiguous, v.Kind, r.ID, said(param),
				words.Or(have))
		default:
			value = have[0]
		}
		if err := v.Params[param].check(value); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrRefused, said(param), err)
		}
		chosen[param] = value
	}
	return chosen, nil
}

// said is a parameter as a reader names it: a module's `company.account` is its
// account.
func said(param string) string { return param[strings.LastIndexByte(param, '.')+1:] }

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// check holds value to the parameter's grammar.
func (g Param) check(value string) error {
	switch {
	case len(g.Hosts) > 0:
		if !slices.Contains(g.Hosts, value) {
			return fmt.Errorf("%q is not one of %s", value, words.Or(g.Hosts))
		}
	case g.Pattern == nil:
		return errors.New("the parameter declares no grammar")
	case !g.Pattern.MatchString(value):
		return fmt.Errorf("%q is not of %s", value, g.Pattern)
	}
	return nil
}

// hostsFor are v's fixed hosts and every host the company's values fill.
func (v Vendor) hostsFor(values Values) []string {
	out := slices.Clone(v.Hosts)
	for name, g := range v.Params {
		if !g.Host {
			continue
		}
		for _, h := range values[name] {
			if g.check(h) == nil && !slices.Contains(out, h+g.HostSuffix) {
				out = append(out, h+g.HostSuffix)
			}
		}
	}
	for _, of := range v.HostsOf {
		filled := true
		host := placeholder().ReplaceAllStringFunc(of, func(m string) string {
			have := values[m[1:len(m)-1]]
			if len(have) != 1 || v.Params[m[1:len(m)-1]].check(have[0]) != nil {
				filled = false
				return ""
			}
			return inHost(have[0])
		})
		// A SERVER'S OWN PATH is no part of its host.
		if host, _, _ = strings.Cut(host, "/"); filled && hostName().MatchString(host) && !slices.Contains(out, host) {
			out = append(out, host)
		}
	}
	return out
}

// inHost is a value as it stands in front of an address: a host in small letters, as
// it is compared, and the path a server is under as it was written.
func inHost(value string) string {
	host, path, under := strings.Cut(value, "/")
	if under {
		path = "/" + path
	}
	return strings.ToLower(host) + path
}

// hostName is a host as an address has one, with a port where it needs one.
var hostName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+(?::[0-9]{1,5})?$`)
})

// fill is template extended by tail, each parameter's value escaped for
// where it stands, held to https and v's hosts. A tail may carry a declared
// query, which joins the root's.
func (v Vendor) fill(template, tail string, values map[string]string) (string, error) {
	scheme, rest, _ := strings.Cut(template, "://")
	host, after, _ := strings.Cut(rest, "/")
	path, query, _ := strings.Cut(after, "?")
	sub := func(s string, escape func(string) string) string {
		return placeholder().ReplaceAllStringFunc(s, func(m string) string {
			return escape(values[m[1:len(m)-1]])
		})
	}
	tailPath, tailQuery, _ := strings.Cut(tail, "?")
	built := sub(path, escapeSegments)
	if tailPath != "" {
		built = strings.TrimSuffix(built, "/")
		if built != "" {
			built += "/"
		}
		built += tailPath
	}
	front := sub(host, inHost)
	// A PART OF DOTS IS A STEP UP THE PATH, to a page nobody declared.
	if slices.ContainsFunc(strings.Split(front+"/"+built, "/"), func(s string) bool { return s == "." || s == ".." }) {
		return "", fmt.Errorf("%w: a part of its path is only dots", ErrRefused)
	}
	address := scheme + "://" + front
	if built != "" || strings.HasSuffix(strings.SplitN(rest, "?", 2)[0], "/") {
		address += "/" + built
	}
	q := sub(query, url.QueryEscape)
	if tailQuery != "" {
		q = strings.TrimPrefix(q+"&"+tailQuery, "&")
	}
	if q != "" {
		address += "?" + q
	}
	u, err := url.Parse(address)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w: %w", ErrRefused, err)
	case u.Scheme != "https" || u.User != nil || u.Fragment != "":
		return "", fmt.Errorf("%w: %s is not a plain https address", ErrRefused, address)
	case !slices.Contains(v.hostsFor(valuesOf(values)), u.Host):
		return "", fmt.Errorf("%w: %s is not one of %s", ErrRefused, u.Host, words.Or(v.hostsFor(valuesOf(values))))
	}
	return address, nil
}

// escapeSegments escapes each `/`-separated part of a bound value; only a
// value whose grammar admits `/` (an owner/name repository) has more than one.
func escapeSegments(s string) string {
	parts := strings.Split(s, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// valuesOf is chosen values as [Values].
func valuesOf(chosen map[string]string) Values {
	out := Values{}
	for k, v := range chosen {
		out[k] = []string{v}
	}
	return out
}

// Allows reports whether address is an https address at one of v's hosts, or at
// one values fill (a self-hosted server).
func (v Vendor) Allows(address string, values Values) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.User == nil && slices.Contains(v.hostsFor(values), u.Host)
}

// Sites are the hosts a step at one of v's pages may be worked on in a
// browser, at most limit: the page's own host first (one the engine built the
// page at, [Vendor.Allows]), then each of v's fixed hosts no parameter picks
// one of (Datadog's sites are one company's choice, so only its own is named).
func (v Vendor) Sites(host string, limit int) []string {
	if host == "" || limit < 1 {
		return nil
	}
	out := []string{host}
	for _, h := range v.Hosts {
		if len(out) == limit {
			break
		}
		if !slices.Contains(out, h) && !v.chosen(h) {
			out = append(out, h)
		}
	}
	return out
}

// chosen reports whether host is one of a set a parameter picks from.
func (v Vendor) chosen(host string) bool {
	for _, g := range v.Params {
		if slices.Contains(g.Hosts, host) {
			return true
		}
	}
	return false
}

// Set is vendors whose pages may be shown: [BuiltIn], or a company's ([Of]).
type Set []Vendor

// Vendor is the vendor of integration kind.
func (s Set) Vendor(kind string) (Vendor, bool) {
	i := slices.IndexFunc(s, func(v Vendor) bool { return v.Kind == kind })
	if i < 0 {
		return Vendor{}, false
	}
	return s[i], true
}

// Kinds are every integration of s, in its order.
func (s Set) Kinds() []string {
	out := make([]string, 0, len(s))
	for _, v := range s {
		out = append(out, v.Kind)
	}
	return out
}

// RootIDs are every root id of s, each once: home, which every built-in vendor
// holds, then the rest sorted.
func (s Set) RootIDs() []string {
	var out []string
	for _, v := range s {
		for _, r := range v.Roots {
			if r.ID != "home" && !slices.Contains(out, r.ID) {
				out = append(out, r.ID)
			}
		}
	}
	slices.Sort(out)
	return append([]string{"home"}, out...)
}

// PlaceIDs are every shortcut id of s, each once, sorted.
func (s Set) PlaceIDs() []string {
	var out []string
	for _, v := range s {
		for _, p := range v.Places {
			if !slices.Contains(out, p.ID) {
				out = append(out, p.ID)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Built are v's home and every shortcut the company's values fill, one per
// value of a shortcut's Which: what the company's places route answers.
func (v Vendor) Built(values Values) []Link {
	var out []Link
	if home, err := v.Resolve(Target{Root: v.Home().ID}, merged(v.Values(nil, nil), values)); err == nil {
		out = append(out, home)
	}
	for _, p := range v.Places {
		r, _ := v.Root(p.Root)
		if r.ID == v.Home().ID && p.Tail == "" {
			continue // the home, which is there
		}
		if r.Which == "" {
			if l, err := v.Resolve(Target{Place: p.ID}, values); err == nil {
				out = append(out, l)
			}
			continue
		}
		for _, w := range values[r.Which] {
			if l, err := v.Resolve(Target{Place: p.ID, Which: w}, values); err == nil {
				out = append(out, l)
			}
		}
	}
	return out
}

// merged is defaults with the company's own values over them.
func merged(defaults, values Values) Values {
	out := Values{}
	for k, v := range defaults {
		out[k] = v
	}
	for k, v := range values {
		if len(v) > 0 {
			out[k] = slices.Clone(v)
		}
	}
	return out
}

// Merged is defaults with the company's own values over them, as a home
// that takes a default (Datadog's site) is built.
func Merged(defaults, values Values) Values { return merged(defaults, values) }

// AtlasValue is the value of param that the atlas entry keyed key holds: the
// key's segment after the param's prefix (the vendor's other values filled),
// up to a `#`, as the entry spells it; false where key is under no such prefix.
func (v Vendor) AtlasValue(param string, values Values, key string) (string, bool) {
	g := v.Params[param]
	if g.Atlas == "" {
		return "", false
	}
	ok := true
	prefix := placeholder().ReplaceAllStringFunc(g.Atlas, func(m string) string {
		name := m[1 : len(m)-1]
		have := values[name]
		if len(have) != 1 || v.Params[name].check(have[0]) != nil {
			ok = false
			return ""
		}
		return have[0]
	})
	if !ok || len(key) <= len(prefix) || !strings.EqualFold(key[:len(prefix)], prefix) {
		return "", false
	}
	value, _, _ := strings.Cut(key[len(prefix):], "#")
	if g.AtlasOwner {
		owner := strings.TrimSuffix(key[:len(prefix)], "/")
		value = owner[strings.LastIndex(owner, "/")+1:] + "/" + value
	}
	return value, g.check(value) == nil
}
