package outside

import (
	"cmp"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
)

// Of are the vendors whose pages c's people may be shown: this build's own, then
// one for each connection to a module whose file names pages, and for each module
// and product nobody connected yet ([config.Company.Offered]).
//
// A MODULE'S PAGE IS HELD TO WHAT A BUILT-IN ONE IS: its file wrote the address,
// the engine fills it from the company's own values, and a model may add a path
// where the file says one may follow, never one of [everywhere].
func Of(c *config.Company) Set {
	out := slices.Clone(BuiltIn())
	if c == nil {
		return out
	}
	names := slices.Concat(slices.Collect(maps.Keys(c.Modules)), c.Offered(), c.Connections())
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		// Of a name nobody connected yet it is what the module or product of that name would be.
		of := c.ConnectionOf(name)
		if d, ok := c.Definition(of); ok && len(d.Pages) > 0 {
			out = append(out, vendorOf(name, module.ConnectionName(d.Title, of, name), d))
		}
	}
	return out
}

// everywhere are the paths no page of a module's may lead through: signing in and
// out, consent, installing and downloading.
var everywhere = []string{
	"login", "log-in", "logout", "log-out", "signin", "sign-in", "sign_in", "signout", "sign-out", "sign_out",
	"signup", "sign-up", "sign_up", "register", "registration", "registrations", "sessions/new", "join",
	"oauth", "oauth2", "sso", "saml", "authorize", "consent", "redirect", "install", "installations",
	"download", "downloads", "raw", "zipball", "tarball", "attachments", "uploads",
}

// vendorOf is the connection called name as a vendor, title what people read for it.
func vendorOf(name, title string, d *module.Definition) Vendor {
	defaults := Values{}
	v := Vendor{Kind: name, Names: []string{d.Title}, Params: map[string]Param{}, Deny: everywhere,
		Values: func(*config.Company, func(string) string) Values { return maps.Clone(defaults) }}
	for i := range d.Pages {
		p := &d.Pages[i]
		label := []string{title}
		for _, l := range p.Label {
			label = append(label, l.String())
		}
		address, host := p.URL.String(), p.Host()
		if !strings.HasPrefix(address, "https://") {
			address = "https://" + address // one url setting in front, which is kept without its scheme
		}
		root := Root{ID: p.Name, Label: label, URL: address, Tail: p.Paths, Deny: p.Except}
		if p.Arg != nil {
			root.Which = "args." + p.Arg.Name
		}
		v.Roots = append(v.Roots, root)
		v.Places = append(v.Places, Place{ID: p.Name, Root: p.Name, Label: label})
		filled := placeholder().FindAllStringSubmatch(host, -1)
		if into := &v.Hosts; len(filled) == 0 && !slices.Contains(*into, host) {
			*into = append(*into, host)
		} else if len(filled) > 0 && !slices.Contains(v.HostsOf, host) {
			v.HostsOf = append(v.HostsOf, host)
		}
		for _, place := range filled {
			if first, ok := firstOf(d, place[1]); ok {
				defaults[place[1]] = []string{first}
			}
		}
		for _, param := range ParamsOf(root) {
			v.Params[param] = grammarOf(d, p, param)
		}
	}
	return v
}

// firstOf is what a choice in a host stands for where nobody may read which was
// taken: its default, or its first answer.
func firstOf(d *module.Definition, place string) (string, bool) {
	v, ok, err := d.Value(place, func(of string) (any, bool, error) {
		s, _ := d.Find(of)
		if s == nil || s.Kind != module.SettingChoice {
			return nil, false, nil
		}
		return cmp.Or(s.Default, s.Options[0].Value), true, nil
	})
	s, text := v.(string)
	return s, ok && text && err == nil
}

// anyText and server are the grammars of a value whose setting has no shape: a line
// of words, and a server's host with the path it is under.
var (
	anyText = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[^\pC\\]{1,300}$`) })
	server  = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~-]+)*$`)
	})
)

// grammarOf is what the value at a place of p is held to.
func grammarOf(d *module.Definition, p *module.Page, place string) Param {
	if place == p.Server(d) {
		return Param{Pattern: server()}
	}
	if p.Arg != nil && place == "args."+p.Arg.Name {
		if p.Arg.Atlas != "" {
			return Param{Pattern: anyText()}
		}
		place = "company." + p.Arg.Setting
	}
	switch s, _ := d.Find(place); {
	case s != nil && s.Kind == module.SettingChoice:
		return Param{Pattern: answers(d, s, place)}
	case s != nil && s.Shape != nil:
		return Param{Pattern: s.Shape.Pattern}
	}
	return Param{Pattern: anyText()}
}

// answers are what a place of the choice s may hold.
func answers(d *module.Definition, s *module.Setting, place string) *regexp.Regexp {
	var of []string
	for _, o := range s.Options {
		v, ok, err := d.Value(place, func(string) (any, bool, error) { return o.Value, true, nil })
		if text, is := v.(string); is && ok && err == nil {
			of = append(of, regexp.QuoteMeta(text))
		}
	}
	return regexp.MustCompile(`^(?:` + strings.Join(of, "|") + `)$`)
}
