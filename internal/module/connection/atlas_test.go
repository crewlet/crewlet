package connection_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// EVERY ACCOUNT IS ON THE ATLAS, whatever its vendor lets it be called.
func TestAnAccountIsKeyedByWhateverItIsCalled(t *testing.T) {
	t.Parallel()
	for called, want := range map[string]string{
		"":                "tracker",
		"acme":            "tracker/acme",
		"o/acme_1.eu:7":   "tracker/o/acme_1.eu:7",
		" Example Team ":  "tracker/example-team",
		"Ops (EU) & more": "tracker/ops-eu-more",
		"!":               "tracker",
	} {
		key := connection.AtlasAccount{Vendor: "tracker", Called: called}.Key()
		if _, err := atlas.NewRef(atlas.KindAccount, key); err != nil || key != want {
			t.Errorf("%q is keyed %q (%v), want %q", called, key, err, want)
		}
	}
}
