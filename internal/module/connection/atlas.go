package connection

import (
	"errors"
	"strings"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
)

// AtlasAccount is the account a connection is on the company's atlas.
type AtlasAccount struct {
	Vendor atlas.Vendor

	// Name is the vendor's own name for it, empty where the settings hold none.
	Name string

	// Called is what its entry goes by: its name, or the connection's own where it has
	// none and the module's stands for another connection already, so that a second
	// connection is a second account. Empty is the vendor alone.
	Called string

	// Title is how a person tells it from the module's other connections.
	Title string
	Does  []atlas.Capability
}

// Key is the key of the account's entry. A NAME THAT IS NO KEY, as a team's with a space in
// it, is one with a hyphen for what does not fit. One that looks like a credential stays
// as it is, for the atlas to refuse.
func (a AtlasAccount) Key() string {
	called := strings.TrimSpace(a.Called)
	key := string(a.Vendor) + "/" + called
	if _, err := atlas.NewRef(atlas.KindAccount, key); errors.Is(err, atlas.ErrInvalid) {
		called = org.Slugify(called)
		key = string(a.Vendor) + "/" + called
	}
	if called == "" {
		return string(a.Vendor)
	}
	return key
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
		out.Called = c.Name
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
	if out.Name != "" {
		out.Called = out.Name
	}
	return out
}
