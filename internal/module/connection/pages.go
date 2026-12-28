package connection

import (
	"slices"
	"strings"
)

// PageValues is what the company holds for the pages its module names, by the place
// each value stands in (`company.account`, `args.zone`). on are the connection's own
// entries on the atlas, which a page may be one for each of.
//
// A PLACE WITHOUT A VALUE IS LEFT OUT, and the pages that take it with it: a link is
// offered where it opens something.
func (c *Connection) PageValues(read Lookup, on OnAtlas) map[string][]string {
	out := map[string][]string{}
	for i := range c.Module.Pages {
		p := &c.Module.Pages[i]
		if g := p.Arg; g != nil {
			held := slices.Concat(c.named(read, g.Setting), on[g.Atlas])
			slices.Sort(held)
			if held = slices.Compact(held); len(held) > 0 {
				out["args."+g.Name] = held
			}
		}
		for _, place := range p.Places() {
			if half, _, _ := strings.Cut(place, "."); half == "args" || out[place] != nil {
				continue
			}
			v, ok, err := c.Text(read, "", place)
			if err != nil || !ok || v == "" {
				continue
			}
			if place == p.Server(c.Module) {
				// A PAGE IS OPENED OVER HTTPS, whatever the engine itself reaches
				// the server over.
				if v, ok = strings.CutPrefix(v, "https://"); !ok {
					continue
				}
				v = strings.TrimSuffix(v, "/")
			}
			out[place] = []string{v}
		}
	}
	return out
}

// PagesOnAtlas reports whether a page of the module is one for each of something on
// the atlas.
func (c *Connection) PagesOnAtlas() bool {
	for _, p := range c.Module.Pages {
		if p.Arg != nil && p.Arg.Atlas != "" {
			return true
		}
	}
	return false
}
