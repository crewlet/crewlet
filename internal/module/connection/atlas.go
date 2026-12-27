package connection

import (
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/module"
)

// AtlasAccount is the account a connection is on the company's atlas.
type AtlasAccount struct {
	Vendor atlas.Vendor

	// Name is the vendor's own name for it, empty where the settings hold none.
	Name string

	// Title is how a person tells it from the module's other connections.
	Title string
	Does  []atlas.Capability
}

// AtlasAccount is what the settings alone say of the account the connection is.
//
// NOTHING IS LOOKED UP, no variable and no secret: the atlas shows it to people
// who may read neither, and a definition names no secret here. So an account
// whose name stands in a variable has none, as a built-in integration's has none.
func (c *Connection) AtlasAccount() AtlasAccount {
	d := c.Module
	out := AtlasAccount{Vendor: d.AtlasVendor(), Title: d.Title, Does: d.Atlas.Does}
	if c.Name != c.Installed {
		out.Title += " (" + c.Name + ")"
	}
	if d.Atlas.Account.IsZero() {
		return out
	}
	unset := func(string) (string, bool) { return "", false }
	name, ok, err := d.Atlas.Account.Text(func(place string) (any, bool, error) {
		return d.Value(place, module.Values(func(place string) (any, bool, error) {
			v, ok := c.stored(unset, "", place)
			return v, ok, nil
		}))
	})
	if ok && err == nil {
		out.Name = name
	}
	return out
}
