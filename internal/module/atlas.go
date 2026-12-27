package module

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/atlas"
)

// Atlas is what a connection is on the company's atlas, the map of what it runs
// on: one account, read from the settings alone, and what the module's program
// reads there. The zero value, a definition without `atlas`, is an account under
// the module's own name.
type Atlas struct {
	// Vendor is whose account it is, the first part of the entry's key: the
	// module's own name where it is left out. [Definition.AtlasVendor] is the one
	// to read.
	Vendor atlas.Vendor

	// Account is the vendor's own name for the account, from the settings. Two
	// connections with one account are one entry.
	Account Template

	// Does is what the vendor does for the company.
	Does []atlas.Capability

	// Parts are what the program reads there, and Owns the kinds of name among
	// them that are the company's own because the vendor says so: a check may
	// then ask a public address under one ([check.PublicHosts]).
	Parts []AtlasPart
	Owns  []atlas.Kind
}

// AtlasPart is one listing the program reads for the atlas, behind a permission of
// its own at the vendor.
type AtlasPart struct {
	Name  string
	Label string

	// Needs is what the company's credential must be allowed for it, in the
	// vendor's words, and Optional says that a company need not allow it.
	Needs    string
	Optional bool

	// Holds is what an answer may be about, and so what stays as it was where the
	// vendor refuses the part.
	Holds []AtlasHeld
}

// AtlasHeld is every claim about the entries of one kind, or one relation of
// the entries of the kinds in From, to those of the kinds in To or to any.
type AtlasHeld struct {
	Kind     atlas.Kind
	Relation atlas.Relation
	From     []atlas.Kind
	To       []atlas.Kind
}

// relates reports whether h names relation as one of an entry of kind from to one of
// kind to.
func (h AtlasHeld) relates(relation atlas.Relation, from, to atlas.Kind) bool {
	return h.Relation == relation && slices.Contains(h.From, from) && (len(h.To) == 0 || slices.Contains(h.To, to))
}

// meets reports whether h and o name one relation between the same two kinds.
func (h AtlasHeld) meets(o AtlasHeld) bool {
	return h.Relation != "" && h.Relation == o.Relation &&
		slices.ContainsFunc(h.From, func(k atlas.Kind) bool { return slices.Contains(o.From, k) }) &&
		(len(h.To) == 0 || len(o.To) == 0 || slices.ContainsFunc(h.To, func(k atlas.Kind) bool { return slices.Contains(o.To, k) }))
}

// PartOf is the part c came from, and nil where none holds such a claim. A
// relation a part names is that part's, and any other claim that of the part its
// entry's kind is.
func (a Atlas) PartOf(c atlas.Claim) *AtlasPart {
	return a.partOf(c.Subject.Kind, c.Facet.Relation, c.Facet.Target.Entry.Kind)
}

func (a Atlas) partOf(of atlas.Kind, relation atlas.Relation, to atlas.Kind) *AtlasPart {
	holds := func(fits func(AtlasHeld) bool) *AtlasPart {
		if i := slices.IndexFunc(a.Parts, func(p AtlasPart) bool { return slices.ContainsFunc(p.Holds, fits) }); i >= 0 {
			return &a.Parts[i]
		}
		return nil
	}
	if relation != "" {
		if p := holds(func(h AtlasHeld) bool { return h.relates(relation, of, to) }); p != nil {
			return p
		}
	}
	return holds(func(h AtlasHeld) bool { return h.Kind == of })
}

// claims reports whether a part holds the entries of kind k.
func (a Atlas) claims(k atlas.Kind) bool { return a.partOf(k, "", "") != nil }

const maxAtlasParts = 16

// partKinds are the kinds a program may tell of: what the engine declares itself is
// never a vendor's to say.
var partKinds = slices.DeleteFunc(slices.Clone(atlas.Kinds), func(k atlas.Kind) bool {
	return k == atlas.KindModel || k == atlas.KindToolServer
})

func (a at) atlas() Atlas {
	var out Atlas
	var owns *at
	a.object(keys{
		"vendor": func(v at) {
			out.Vendor = atlas.Vendor(v.phrase(MaxName))
			if out.Vendor != "" && !out.Vendor.Connectable() {
				v.fail("must be small letters, digits and single underscores, and none of the atlas's own: %s", atlas.ReservedVendors())
			}
		},
		"account": func(v at) {
			out.Account = v.template(maxLabel, spot{half: companyHalf, optional: true})
			v.r.account = v
		},
		"does": func(v at) {
			v.oneOrMore(len(atlas.Capabilities), func(v at) {
				does := oneOf(v, atlas.Capabilities)
				if does != "" && slices.Contains(out.Does, does) {
					v.fail("is here twice")
				}
				out.Does = append(out.Does, does)
			})
		},
		"parts": func(v at) {
			v.named(maxAtlasParts, func(name string, v at) { out.Parts = append(out.Parts, v.atlasPart(name, out)) })
		},
		"owns": func(v at) {
			owns = &v
			v.oneOrMore(len(ownable), func(v at) { out.Owns = append(out.Owns, oneOf(v, ownable)) })
		},
	})
	for _, k := range out.Owns {
		if k != "" && !out.claims(k) {
			owns.fail("has %s, and no part holds any", k)
		}
	}
	return out
}

// ownable are the kinds of name a vendor can say is the company's.
var ownable = []atlas.Kind{atlas.KindDomain, atlas.KindHostname}

// atlasPart reads one part. EVERY CLAIM IS ONE PART'S, so none may hold what
// another of before does: a part that is refused keeps its claims, and one that is
// read retires them.
func (a at) atlasPart(name string, before Atlas) AtlasPart {
	p := AtlasPart{Name: name}
	a.object(keys{
		"by":       func(v at) { oneOf(v, Bys) },
		"label":    func(v at) { p.Label = v.phrase(maxLabel) },
		"needs":    func(v at) { p.Needs = v.phrase(maxArgAbout) },
		"optional": func(v at) { p.Optional = v.flag() },
		"holds": func(v at) {
			v.oneOrMore(len(atlas.Kinds)+len(atlas.Relations), func(v at) {
				h := v.atlasHeld()
				all := Atlas{Parts: append(slices.Clone(before.Parts), p)}
				switch {
				case h.Kind != "" && all.claims(h.Kind):
					v.fail("holds %s a second time: what is told of an entry comes from one part", h.Kind)
				case h.Relation != "" && all.names(h):
					v.fail("holds %s a second time: what is told of an entry comes from one part", h.Relation)
				}
				p.Holds = append(p.Holds, h)
			})
		},
	}, "by", "label", "needs", "holds")
	a.asks()
	return p
}

// names reports whether a part holds, by its name, a relation that h does.
func (a Atlas) names(h AtlasHeld) bool {
	return slices.ContainsFunc(a.Parts, func(p AtlasPart) bool { return slices.ContainsFunc(p.Holds, h.meets) })
}

func (a at) atlasHeld() AtlasHeld {
	var h AtlasHeld
	a.object(keys{
		"kind":     func(v at) { h.Kind = oneOf(v, partKinds) },
		"relation": func(v at) { h.Relation = oneOf(v, atlas.Relations) },
		"from": func(v at) {
			v.oneOrMore(len(partKinds), func(v at) { h.From = append(h.From, oneOf(v, partKinds)) })
		},
		"to": func(v at) {
			v.oneOrMore(len(partKinds), func(v at) { h.To = append(h.To, oneOf(v, partKinds)) })
		},
	})
	switch {
	case len(a.pairs()) == 0:
		a.fail("needs a kind, or a relation and what it is from")
	case h.Kind != "" && (h.Relation != "" || h.From != nil || h.To != nil):
		a.fail("holds a kind, or a relation and what it is from, not both")
	case h.Kind == "" && ((h.Relation != "") != (h.From != nil) || h.To != nil && h.From == nil):
		a.fail("needs a relation together with what it is from")
	}
	return h
}

// Tells refuses an entry the module's program may say nothing of: one the engine
// names itself, and one whose key begins with another vendor's name. A name, an
// address, a service and a repository have no vendor in their key, and what two
// vendors say of one is one entry on the atlas.
func (d *Definition) Tells(r atlas.Ref) error {
	if _, engines := r.EngineNamed(); engines {
		return errors.New("an entry the engine names itself")
	}
	switch r.Kind {
	case atlas.KindDomain, atlas.KindHostname, atlas.KindEndpoint, atlas.KindService, atlas.KindRepository, atlas.KindPipeline:
		return nil
	}
	first, _, _ := strings.Cut(r.Key, "/")
	if first == string(d.AtlasVendor()) || r.Kind == atlas.KindHost && first == atlas.HostAddrPrefix {
		return nil
	}
	return fmt.Errorf("an entry of another vendor's: its key has to begin with %s/", d.AtlasVendor())
}

// Called is what the vendor itself calls entry r, which is what a check's argument
// that is bound to the atlas may be: a key of the vendor's own without its name and,
// where one follows, the word for what it is (`expo/project/shop` is `shop`), and a
// repository without its host.
func (d *Definition) Called(r atlas.Ref) string {
	if r.Kind == atlas.KindRepository {
		_, path, _ := strings.Cut(r.Key, "/")
		return path
	}
	own, ok := strings.CutPrefix(r.Key, string(d.AtlasVendor())+"/")
	if !ok {
		return r.Key
	}
	if _, rest, more := strings.Cut(own, "/"); more {
		return rest
	}
	return own
}

// AtlasVendor is whose account a connection of the module is.
func (d *Definition) AtlasVendor() atlas.Vendor {
	return cmp.Or(d.Atlas.Vendor, atlas.Vendor(d.Name))
}

// settleAtlas holds the account to settings: the atlas is read where nothing a
// vendor's answer brought is at hand.
func (r *reader) settleAtlas(d *Definition) {
	for _, place := range d.Atlas.Account.Places() {
		if _, keep := d.Find(place); keep != nil {
			r.account.fail("names {%s}, which the vendor's answer brings: the account is named by a setting", place)
		}
	}
	if d.Name != "" && !d.AtlasVendor().Connectable() && d.Atlas.Vendor == "" {
		r.root.fail("is named %s, a name of the atlas's own: say whose account it is, as atlas.vendor", d.Name)
	}
}
