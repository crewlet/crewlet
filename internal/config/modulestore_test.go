package config

import "testing"

func TestTheModuleStoreIsAnAddressOrNone(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{"": DefaultModuleStore, "none": NoModuleStore,
		"registry.acme.example/copies/store": "registry.acme.example/copies/store"} {
		m := NodeModules{Store: value}
		if err := m.validate(field("modules")); err != nil || m.StoreAddress() != want {
			t.Errorf("%q reads %q (%v), want %q", value, m.StoreAddress(), err, want)
		}
	}
	for _, bad := range []string{"https://ghcr.io/crewlet/store", "store", "None"} {
		err := (NodeModules{Store: bad}).validate(field("modules"))
		if found := Problems(err); len(found) != 1 || found[0].Path != "modules.store" {
			t.Errorf("%q is taken: %v", bad, err)
		}
	}
}
