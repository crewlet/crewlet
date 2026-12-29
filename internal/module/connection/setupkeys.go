package connection

import (
	"errors"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
)

// Setup is the form of a connection that the company does not have, since nobody has saved it.
type Setup struct {
	Connection string `json:"connection"`

	// Title is what it would be to, the module or its product, and Name what the
	// connection is called to a person: the two differ for one of another name than
	// its module's ([module.ConnectionName]).
	Title string `json:"title"`
	Name  string `json:"name"`
}

// SetupKeys is each of names that is a key a text to run carries ([module.Run.Key]) in the
// form of a connection the company does not have, and that form. The key is made as the form
// opens, so it is there before the company's document says anything of it, and
// [config.Company.VariablesRead] can't.
//
// THE NAME IS HELD AGAINST EVERY DEFINITION THERE IS, never read by its look alone: the
// connection may have any name, but only a module that is installed asks for such a key. Where
// this process has not read one, the error says which ([config.ErrModuleUnavailable]) beside
// what the others tell, and a name that is not found may yet be a key of that one.
func SetupKeys(c *config.Company, names []string) (map[string]Setup, error) {
	found := map[string]Setup{}
	if c == nil {
		return found, nil
	}
	var unread error
	for _, installed := range slices.Sorted(maps.Keys(c.Modules)) {
		d, read := c.Module(installed)
		if !read {
			unread = errors.Join(unread, config.ModuleUnavailable(installed, errors.New("this node has not read it")))
			continue
		}
		for _, of := range append([]*module.Definition{d}, d.Products...) {
			ref := module.Ref{Installed: installed}
			if of != d {
				ref.Product = of.Name
			}
			for _, s := range of.Runs() {
				for _, name := range names {
					connection, ours := ref.ConnectionAt(name, s.Run.Key)
					if _, made := c.Integrations.Connections[connection]; ours && !made {
						found[name] = Setup{Connection: connection, Title: of.Title,
							Name: module.ConnectionName(of.Title, ref, connection)}
					}
				}
			}
		}
	}
	return found, unread
}
