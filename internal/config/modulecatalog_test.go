package config

import "testing"

func TestTheModuleCatalogIsAnAddressOrNone(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{"": DefaultModuleCatalog, "none": NoModuleCatalog,
		"registry.acme.example/copies/catalog": "registry.acme.example/copies/catalog"} {
		m := NodeModules{Catalog: value}
		if err := m.validate(field("modules")); err != nil || m.CatalogAddress() != want {
			t.Errorf("%q reads %q (%v), want %q", value, m.CatalogAddress(), err, want)
		}
	}
	for _, bad := range []string{"https://ghcr.io/crewlet/catalog", "catalog", "None"} {
		err := (NodeModules{Catalog: bad}).validate(field("modules"))
		if found := Problems(err); len(found) != 1 || found[0].Path != "modules.catalog" {
			t.Errorf("%q is taken: %v", bad, err)
		}
	}
}
