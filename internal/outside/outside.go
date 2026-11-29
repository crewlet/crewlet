// Package outside is the closed set of pages at each vendor an integration
// names: the console itself and the places people work in there. An
// integration's setup steps link these pages, and Ask Crewlet offers them as
// a card a person opens in a new tab.
//
// # An outside place is the engine's, never the model's
//
// A link a model writes may come from words it read (a task, a page, a
// message), so the assistant never writes one (ADR-0061). A place here is
// built by the engine alone: the vendor and the place are names from this
// closed set, every value an address takes is the company's own (its config,
// read by the engine, or a record the engine itself holds), held to a strict
// pattern and escaped, and the address built is held to https and the
// vendor's own hosts. A value a tool argument, a task or a page names is
// only ever matched against those values, never written into an address.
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
	"github.com/crewlet/crewlet/internal/words"
)

// Place is one page at a vendor.
type Place struct {
	// ID names the place within its vendor ("users").
	ID string
	// Label is the place in the vendor's own words, outermost first
	// ("Play Console", "Users and permissions"). A part may hold one of the
	// place's parameters ("{zone}"), filled with the value the address takes.
	Label []string
	// URL is the address, each `{param}` filled from one of the company's
	// values: a path segment or a query value, or the whole host where the
	// parameter's grammar is a closed set of the vendor's hosts.
	URL string
	// Which is the parameter a company may hold several values of, which
	// one of them a caller picks; "" for a place whose every parameter has
	// exactly one value.
	Which string
}

// Param is the grammar a parameter's value is held to: a pattern, or a
// closed set where the value names a host.
type Param struct {
	Pattern *regexp.Regexp
	// Hosts, where set, is the closed set the value is one of, and the
	// parameter fills an address's host.
	Hosts []string
	// Atlas, where set, reads the value from an atlas entry the engine holds:
	// the entry's key is Atlas, the vendor's other values filled, then the
	// value up to any `#` ("expo.dev/{account_name}/").
	Atlas string
}

// Vendor is one integration's places, the hosts they open, and where its
// values come from.
type Vendor struct {
	// Kind is the integration's kind ("google_play").
	Kind string
	// Hosts are every host a place may open.
	Hosts []string
	// Places are the vendor's places, its home first: a home takes nothing
	// but [Vendor.Values]' defaults, so it can always be offered.
	Places []Place
	// Params are the grammar of each parameter a place takes.
	Params map[string]Param
	// Values are the company's values of each parameter, read from c, each
	// passed through deref (a `${VAR}` resolved where the caller can). A nil
	// c answers only the defaults, such as Datadog's default site.
	Values func(c *config.Company, deref func(string) string) Values
}

// Values are a company's values of each parameter.
type Values map[string][]string

// Link is a place built for one company.
type Link struct {
	Kind  string
	Place string
	// Label is the place's words with its parameters filled.
	Label []string
	URL   string
	Host  string
	// Which is the value the caller picked, "" for none.
	Which string
}

// Errors a build answers.
var (
	ErrUnknown   = errors.New("outside: no such place")
	ErrNoValue   = errors.New("outside: the company holds no value for this place")
	ErrNotOne    = errors.New("outside: the value is not one the company holds")
	ErrRefused   = errors.New("outside: the address is not one of the vendor's")
	ErrAmbiguous = errors.New("outside: the company holds several values for this place")
)

// Home is v's home place.
func (v Vendor) Home() Place { return v.Places[0] }

// Place is the place of v named id.
func (v Vendor) Place(id string) (Place, bool) {
	i := slices.IndexFunc(v.Places, func(p Place) bool { return p.ID == id })
	if i < 0 {
		return Place{}, false
	}
	return v.Places[i], true
}

// IDs are v's place ids, in order.
func (v Vendor) IDs() []string {
	out := make([]string, 0, len(v.Places))
	for _, p := range v.Places {
		out = append(out, p.ID)
	}
	return out
}

// placeholder matches one `{param}` of a template, compiled at first use.
var placeholder = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{([a-z_]+)\}`) })

// ParamsOf are the parameters p's address and label take, in order, each once.
func ParamsOf(p Place) []string {
	var out []string
	for _, m := range placeholder().FindAllStringSubmatch(p.URL+" "+strings.Join(p.Label, " "), -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// Build is place id of v with the company's values, picking which where the
// place takes one of several. Every value is held to its parameter's
// grammar, the address to https and v's hosts.
func (v Vendor) Build(id string, values Values, which string) (Link, error) {
	p, ok := v.Place(id)
	if !ok {
		return Link{}, fmt.Errorf("%w: %s has no place %q; its places are %s", ErrUnknown, v.Kind,
			id, words.Or(v.IDs()))
	}
	chosen := map[string]string{}
	for _, param := range ParamsOf(p) {
		have := values[param]
		var value string
		switch {
		case param == p.Which && which != "":
			i := slices.IndexFunc(have, func(h string) bool { return strings.EqualFold(h, which) })
			if i < 0 {
				return Link{}, fmt.Errorf("%w: %q is not one of %s", ErrNotOne, which, words.Or(have))
			}
			value = have[i]
		case len(have) == 0:
			return Link{}, fmt.Errorf("%w: %s %s takes %s", ErrNoValue, v.Kind, id, param)
		case len(have) > 1:
			return Link{}, fmt.Errorf("%w: %s %s takes one %s of %s", ErrAmbiguous, v.Kind, id,
				param, words.Or(have))
		default:
			value = have[0]
		}
		if err := v.Params[param].check(value); err != nil {
			return Link{}, fmt.Errorf("%w: %s: %w", ErrRefused, param, err)
		}
		chosen[param] = value
	}
	address, err := v.fill(p.URL, chosen)
	if err != nil {
		return Link{}, err
	}
	label := make([]string, len(p.Label))
	for i, part := range p.Label {
		label[i] = placeholder().ReplaceAllStringFunc(part, func(m string) string {
			return chosen[m[1:len(m)-1]]
		})
	}
	u, _ := url.Parse(address)
	return Link{Kind: v.Kind, Place: id, Label: label, URL: address, Host: u.Host,
		Which: chosen[p.Which]}, nil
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

// fill is template with each parameter's value escaped for where it stands,
// held to https and v's hosts.
func (v Vendor) fill(template string, values map[string]string) (string, error) {
	scheme, rest, _ := strings.Cut(template, "://")
	host, tail, _ := strings.Cut(rest, "/")
	path, query, _ := strings.Cut(tail, "?")
	sub := func(s string, escape func(string) string) string {
		return placeholder().ReplaceAllStringFunc(s, func(m string) string {
			return escape(values[m[1:len(m)-1]])
		})
	}
	address := scheme + "://" + sub(host, func(s string) string { return s })
	if tail != "" || strings.HasSuffix(rest, "/") {
		address += "/" + sub(path, url.PathEscape)
	}
	if query != "" {
		address += "?" + sub(query, url.QueryEscape)
	}
	u, err := url.Parse(address)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w: %w", ErrRefused, err)
	case u.Scheme != "https" || u.User != nil || u.Fragment != "":
		return "", fmt.Errorf("%w: %s is not a plain https address", ErrRefused, address)
	case !slices.Contains(v.Hosts, u.Host):
		return "", fmt.Errorf("%w: %s is not one of %s", ErrRefused, u.Host, words.Or(v.Hosts))
	}
	return address, nil
}

// Allowed reports whether address is an https address at one of kind's hosts.
func Allowed(kind, address string) bool {
	v, ok := VendorOf(kind)
	if !ok {
		return false
	}
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.User == nil && slices.Contains(v.Hosts, u.Host)
}

// VendorOf is the vendor of integration kind.
func VendorOf(kind string) (Vendor, bool) {
	i := slices.IndexFunc(Vendors(), func(v Vendor) bool { return v.Kind == kind })
	if i < 0 {
		return Vendor{}, false
	}
	return Vendors()[i], true
}

// Kinds are every integration with places, in [Vendors]' order.
func Kinds() []string {
	out := make([]string, 0, len(Vendors()))
	for _, v := range Vendors() {
		out = append(out, v.Kind)
	}
	return out
}

// PlaceIDs are every place id any vendor holds, each once: home, which
// every vendor holds, then the rest sorted.
func PlaceIDs() []string {
	var out []string
	for _, v := range Vendors() {
		for _, p := range v.Places {
			if p.ID != "home" && !slices.Contains(out, p.ID) {
				out = append(out, p.ID)
			}
		}
	}
	slices.Sort(out)
	return append([]string{"home"}, out...)
}

// Built are every place of v the company's values fill, one per value of a
// place's Which, the home always: what the company's places route answers.
func (v Vendor) Built(values Values) []Link {
	var out []Link
	for _, p := range v.Places {
		if p.Which == "" {
			if l, err := v.Build(p.ID, values, ""); err == nil {
				out = append(out, l)
			}
			continue
		}
		for _, w := range values[p.Which] {
			if l, err := v.Build(p.ID, values, w); err == nil {
				out = append(out, l)
			}
		}
	}
	if len(out) == 0 || out[0].Place != v.Home().ID {
		if home, err := v.Build(v.Home().ID, v.Values(nil, nil), ""); err == nil {
			out = append([]Link{home}, out...)
		}
	}
	return out
}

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
	return value, g.check(value) == nil
}
