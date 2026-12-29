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

	// Needs is what the credential must be allowed for it, in the vendor's words,
	// and Optional says that a company need not allow it.
	Needs    string
	Optional bool

	// Does is what the vendor does for the company where the part has an entry.
	Does []atlas.Capability

	// Holds is what an answer may be about, and so what stays as it was where the
	// vendor refuses the part.
	Holds []AtlasHeld
}

// AtlasHeld is every claim about the entries of one kind, or one relation of
// the entries of the kinds in From, to those of the kinds in To or to any.
//
// Under narrows Kind to the entries whose key has it after the vendor
// (`cloudflare/workers/shop`): one kind is often several listings, each behind a
// permission of its own. `addr` is the hosts that only their address names. A pipeline
// has no vendor in its key, and there it is what its name begins with, before a colon
// (`github.com/acme/shop#workflow:ci.yml`), or the whole of it.
type AtlasHeld struct {
	Kind     atlas.Kind
	Under    string
	Relation atlas.Relation
	From     []atlas.Kind
	To       []atlas.Kind
}

// relates reports whether h names relation as one of an entry of kind from to one of
// kind to.
func (h AtlasHeld) relates(relation atlas.Relation, from, to atlas.Kind) bool {
	return h.Relation == relation && slices.Contains(h.From, from) && (len(h.To) == 0 || slices.Contains(h.To, to))
}

// has reports whether r is an entry of the kind h holds, where h holds it.
func (h AtlasHeld) has(r atlas.Ref) bool {
	if h.Kind != r.Kind || h.Under == "" {
		return h.Kind == r.Kind
	}
	if r.Kind == atlas.KindPipeline {
		_, name, _ := strings.Cut(r.Key, "#")
		begins, _, _ := strings.Cut(name, ":")
		return begins == h.Under
	}
	first, own, _ := strings.Cut(r.Key, "/")
	if r.Kind == atlas.KindHost && first == atlas.HostAddrPrefix {
		own = r.Key
	}
	return strings.HasPrefix(own, h.Under+"/")
}

// meets reports whether an entry or a relation can be both h's and o's.
func (h AtlasHeld) meets(o AtlasHeld) bool {
	if h.Kind != "" {
		return h.Kind == o.Kind && (h.Under == "" || o.Under == "" || h.Under == o.Under)
	}
	return h.Relation != "" && h.Relation == o.Relation &&
		slices.ContainsFunc(h.From, func(k atlas.Kind) bool { return slices.Contains(o.From, k) }) &&
		(len(h.To) == 0 || len(o.To) == 0 || slices.ContainsFunc(h.To, func(k atlas.Kind) bool { return slices.Contains(o.To, k) }))
}

// PartOf is the part c came from, and nil where none holds such a claim. A
// relation a part names is that part's, and any other claim that of the part its
// entry is.
func (a Atlas) PartOf(c atlas.Claim) *AtlasPart {
	holds := func(fits func(AtlasHeld) bool) *AtlasPart {
		if i := slices.IndexFunc(a.Parts, func(p AtlasPart) bool { return slices.ContainsFunc(p.Holds, fits) }); i >= 0 {
			return &a.Parts[i]
		}
		return nil
	}
	if relation := c.Facet.Relation; relation != "" {
		if p := holds(func(h AtlasHeld) bool { return h.relates(relation, c.Subject.Kind, c.Facet.Target.Entry.Kind) }); p != nil {
			return p
		}
	}
	return holds(func(h AtlasHeld) bool { return h.has(c.Subject) })
}

// Holds reports whether part p is one c came from, and so whether c stays while p is
// not read. What the vendor does for the company is said by every part that does it.
func (a Atlas) Holds(p *AtlasPart, c atlas.Claim) bool {
	if c.Subject.Kind == atlas.KindAccount && c.Facet.Fact == atlas.FactCapability {
		does := atlas.Capability(c.Value.Text)
		if slices.ContainsFunc(a.Parts, func(p AtlasPart) bool { return slices.Contains(p.Does, does) }) {
			return slices.Contains(p.Does, does)
		}
	}
	return a.PartOf(c) == p
}

// claims reports whether a part holds entries of kind k.
func (a Atlas) claims(k atlas.Kind) bool {
	return slices.ContainsFunc(a.Parts, func(p AtlasPart) bool {
		return slices.ContainsFunc(p.Holds, func(h AtlasHeld) bool { return h.Kind == k })
	})
}

const maxAtlasParts = 16

// partKinds are the kinds a program may tell of: what the engine declares itself is
// never a vendor's to say.
var partKinds = slices.DeleteFunc(slices.Clone(atlas.Kinds), func(k atlas.Kind) bool {
	return k == atlas.KindModel || k == atlas.KindToolServer
})

// sharedKinds are the kinds without a vendor in their key: what two vendors say of a
// name, an address, a service or a repository is said of one entry.
var sharedKinds = []atlas.Kind{
	atlas.KindDomain, atlas.KindHostname, atlas.KindEndpoint, atlas.KindService, atlas.KindRepository, atlas.KindPipeline,
}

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
		"does": func(v at) { out.Does = v.capabilities() },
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

func (a at) capabilities() []atlas.Capability {
	var out []atlas.Capability
	a.oneOrMore(len(atlas.Capabilities), func(v at) {
		does := oneOf(v, atlas.Capabilities)
		if does != "" && slices.Contains(out, does) {
			v.fail("is here twice")
		}
		out = append(out, does)
	})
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
		"does":     func(v at) { p.Does = v.capabilities() },
		"holds": func(v at) {
			v.oneOrMore(len(atlas.Kinds)+len(atlas.Relations), func(v at) {
				h := v.atlasHeld()
				all := Atlas{Parts: append(slices.Clone(before.Parts), p)}
				if (h.Kind != "" || h.Relation != "") && all.names(h) {
					v.fail("holds %s a second time: what is told of an entry comes from one part", cmp.Or(string(h.Kind), string(h.Relation)))
				}
				p.Holds = append(p.Holds, h)
			})
		},
	}, "by", "label", "needs", "holds")
	a.asks()
	return p
}

// names reports whether a part holds, by its name, something that h does.
func (a Atlas) names(h AtlasHeld) bool {
	return slices.ContainsFunc(a.Parts, func(p AtlasPart) bool { return slices.ContainsFunc(p.Holds, h.meets) })
}

func (a at) atlasHeld() AtlasHeld {
	var h AtlasHeld
	a.object(keys{
		"kind": func(v at) { h.Kind = oneOf(v, partKinds) },
		"under": func(v at) {
			h.Under = v.phrase(maxLabel)
			if _, err := atlas.NewRef(atlas.KindWorkload, "vendor/"+h.Under+"/name"); h.Under != "" && (err != nil || strings.Contains(h.Under, "/")) {
				v.fail("must be the part of a key after the vendor's name, or what a pipeline's name begins with: letters, digits and . _ ~ : + -")
			}
		},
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
	case h.Kind == atlas.KindPipeline && strings.Contains(h.Under, ":"):
		a.fail("has an under with a colon: it is what a pipeline's name begins with, before that")
	case h.Under != "" && h.Kind != atlas.KindPipeline &&
		(h.Kind == "" || h.Kind == atlas.KindAccount || slices.Contains(sharedKinds, h.Kind)):
		a.fail("has an under, which only a pipeline can have, and a kind with the vendor's name in its key")
	}
	return h
}

// Tells refuses an entry the module's program may say nothing of: one the engine
// names itself, and one whose key begins with another vendor's name. A bucket of
// Amazon S3's may have the key by which the engine names the one it keeps its own files in,
// s3/ and its name, so that the two are one entry. Names are unique only there, so a bucket
// anywhere else has its vendor's prefix.
func (d *Definition) Tells(r atlas.Ref) error {
	if _, engines := r.EngineNamed(); engines {
		return errors.New("an entry the engine names itself")
	}
	if slices.Contains(sharedKinds, r.Kind) {
		return nil
	}
	switch first, _, _ := strings.Cut(r.Key, "/"); {
	case first == string(d.AtlasVendor()), r.Kind == atlas.KindHost && first == atlas.HostAddrPrefix,
		r.Kind == atlas.KindBucket && first == atlas.ObjectsS3Prefix:
		return nil
	}
	return fmt.Errorf("an entry of another vendor's: its key has to begin with %s/", d.AtlasVendor())
}

// Called is what the vendor itself calls entry r, which is what a check's argument
// that is bound to the atlas may be: a key of the vendor's own without its name and,
// where one follows, the word for what it is (`acme/project/shop` is `shop`), and a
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
	if IsName(d.Name) && !d.AtlasVendor().Connectable() && d.Atlas.Vendor == "" {
		r.root.fail("is named %s, a name of the atlas's own: say whose account it is, as atlas.vendor", d.Name)
	}
}
