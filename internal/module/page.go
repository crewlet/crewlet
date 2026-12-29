package module

import (
	"regexp"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Page is one page of the vendor's own that a person can be shown the way to: an
// entry of `pages`. The engine builds its address, from what this file wrote and
// what the company named, and sends nothing there itself.
type Page struct {
	Name string

	// Label is the page in the vendor's words, outermost first, under the
	// module's title.
	Label []Template

	// URL is its address. A place in its host is held to what `hosts` holds one to.
	URL Template

	// Arg is what somebody picks one of, where the page is one for each of a
	// thing the company has: its zones, its projects. Nil for a page there is
	// one of.
	Arg *ProbeArg

	// Paths is whether a path may follow the address, and Except what one may
	// not lead through, beside what the engine refuses at every vendor. A `*`
	// stands for any one part.
	Paths  bool
	Except []string
}

// Host is the host of the page's address as the file wrote it.
func (p *Page) Host() string { return hostOf(p.URL) }

// PageHosts are the hosts of d's pages, each once.
func (d *Definition) PageHosts() []Host {
	var out []Host
	for i := range d.Pages {
		h, err := parseTemplate(d.Pages[i].Host())
		if err == nil && !slices.ContainsFunc(out, func(o Host) bool { return o.String() == h.String() }) {
			out = append(out, Host{Template: h})
		}
	}
	return out
}

// MessageHost is where links to a chat's messages go, and nothing for a file without them.
func (d *Definition) MessageHost() []Host {
	if d.Jobs.Chat == nil || d.Jobs.Chat.Messages.IsZero() {
		return nil
	}
	h, err := parseTemplate(hostOf(d.Jobs.Chat.Messages))
	if err != nil {
		return nil
	}
	return []Host{{Template: h}}
}

// Server is the url setting the address begins with, whose answer is a host with the
// path it is under, and empty for a page whose host the file wrote or a choice fills.
func (p *Page) Server(d *Definition) string {
	own, err := parseTemplate(p.Host())
	place, alone := own.Only()
	if s, _ := d.Find(place); err != nil || !alone || s == nil || s.Kind != SettingURL {
		return ""
	}
	return place
}

// Places is every place the page names, a repeat included.
func (p *Page) Places() []string {
	out := p.URL.Places()
	for _, l := range p.Label {
		out = append(out, l.Places()...)
	}
	return out
}

const (
	maxPages  = 32
	maxCrumbs = 4
	maxExcept = 24
)

// paging is one page, held until the settings are known.
type paging struct {
	at   at
	page Page
	arg  at
}

func (a at) page(name string) Page {
	p := Page{Name: name}
	held := paging{at: a}
	s := spot{half: companyHalf, optional: true, args: func(name string) *Arg {
		if p.Arg == nil || p.Arg.Name != name {
			return nil
		}
		return &Arg{Name: name, Kind: ArgText}
	}}
	var label, address *at
	a.object(keys{
		"label": func(v at) { label = &v },
		"url":   func(v at) { address = &v },
		"args": func(v at) {
			v.named(1, func(name string, v at) {
				g := v.pageArg(name)
				p.Arg, held.arg = &g, v
			})
		},
		"paths": func(v at) { p.Paths = v.flag() },
		"except": func(v at) {
			v.list(maxExcept, func(v at) {
				if e := v.phrase(maxLabel); e != "" && !exceptPath().MatchString(e) {
					v.fail("must be parts of a path such as settings/*/export, without a slash at either end")
				} else if e != "" {
					p.Except = append(p.Except, e)
				}
			})
		},
	}, "label", "url")
	if p.Except != nil && !p.Paths {
		a.fail("has except, and no path may follow it: write paths: true, or leave out except")
	}
	// AFTER ITS ARGUMENT, wherever the file has that.
	if label != nil {
		label.oneOrMore(maxCrumbs, func(v at) { p.Label = append(p.Label, v.crumb(s)) })
	}
	if address != nil {
		p.URL = address.pageAddress(s)
	}
	held.page = p
	a.r.pages = append(a.r.pages, held)
	return p
}

// exceptPath is parts of a path, each as an address has it or a `*`.
var exceptPath = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:\*|[A-Za-z0-9._~-]+)(?:/(?:\*|[A-Za-z0-9._~-]+))*$`)
})

// crumb is one part of a page's label.
func (a at) crumb(s spot) Template {
	t := a.template(maxLabel, s)
	if strings.ContainsFunc(t.String(), Unseen) {
		a.fail("holds a character nobody can see")
	}
	a.plain(t)
	return t
}

// pageAddress reads a page's address, whose host is held to what an entry of
// `hosts` is. It need not be one of them: no request goes there.
func (a at) pageAddress(s spot) Template {
	t := a.address(s)
	host := hostOf(t)
	if host == "" {
		return t
	}
	a.plain(t)
	if strings.ContainsAny(t.String(), " \t\n\\@") {
		a.fail("holds a character an address has only escaped")
	}
	if before, _, query := strings.Cut(t.String(), "?"); query && strings.HasSuffix(before, host) {
		a.fail("needs a / between the host and the ?")
	}
	own, err := parseTemplate(host)
	if err != nil || !isHost(own) {
		a.fail("must have a host alone in front, such as app.example.com, or one url setting")
		return t
	}
	_, only := own.Only()
	hostHalf := companyHalf
	if s.brought {
		hostHalf = s.half
	}
	in := at{r: a.r, node: &yaml.Node{Kind: yaml.ScalarNode, Value: host, Line: a.node.Line}, path: a.path}
	for _, place := range own.Places() {
		a.r.uses = append(a.r.uses, use{at: in, place: place, only: only, spot: spot{half: hostHalf, host: true, brought: s.brought, optional: true}})
	}
	return t
}

// plain refuses a brace that is meant as itself: the engine hands a page on as the
// file wrote it, and there every brace is a place's.
func (a at) plain(t Template) {
	if strings.Contains(t.String(), "{{") || strings.Contains(t.String(), "}}") {
		a.fail("has a brace that is meant as itself, which no page has")
	}
}

// pageArg is what a page is one for each of: only what the company has.
func (a at) pageArg(name string) ProbeArg {
	g := ProbeArg{Name: name}
	a.object(keys{"from": func(v at) { v.from(&g) }}, "from")
	return g
}

// settlePages holds each page to what is the company's own, and the first to being
// one that can always be shown.
func (r *reader) settlePages(d *Definition, values map[half]map[string]*held) {
	lists := map[string]list{}
	for i, p := range r.pages {
		if g := p.page.Arg; g != nil {
			if !slices.Contains(p.page.URL.Places(), "args."+g.Name) {
				p.arg.fail("is asked for, and the address does not use it")
			}
			r.settleFrom(d, *g, p.arg, "page", lists, values)
		}
		// WHERE SOMEBODY LANDS when another page can't be opened, as for a person
		// who may not read the settings the others are filled from.
		if own, err := parseTemplate(p.page.Host()); i == 0 && err == nil && len(p.page.Places()) > len(own.Places()) {
			p.at.fail("is the first, which is shown where another can't be, so nothing but its host may be filled in")
		}
	}
}
