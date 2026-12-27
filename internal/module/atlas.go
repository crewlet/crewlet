package module

import (
	"cmp"
	"slices"

	"github.com/crewlet/crewlet/internal/atlas"
)

// Atlas is what a connection is on the company's atlas, the map of what it runs
// on: one account, read from the settings alone. The zero value, a definition
// without `atlas`, is an account under the module's own name.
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
}

func (a at) atlas() Atlas {
	var out Atlas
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
	})
	return out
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
