package engine

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/secrets"
)

// testBootstrap is [config.DefaultBootstrap] plus the one thing a runnable
// Tier A has that the defaults deliberately do not: a key, which opens the
// fleet's own and without which a node refuses to start. A default one would be
// a key that every deployment shares.
func testBootstrap(t testing.TB) config.Bootstrap {
	t.Helper()
	b := config.DefaultBootstrap()
	b.Secrets.ActiveKeyID = "test"
	b.Secrets.Keys = []config.SecretKey{{ID: "test", Material: keyMaterialOf(t)}}
	return b
}

// keysOfTests is the key in the files of each test's nodes, by the test's name.
var keysOfTests sync.Map

// keyMaterialOf is the key in the files of t's nodes, ONE A TEST with its subtests: a node that is started again has the file that it
// had, and the nodes of one fleet have a key in common. Tests that run beside each other have none in common. The minter is that of
// `crewlet secrets keygen`, so its size, randomness and encoding come from the production definition.
func keyMaterialOf(t testing.TB) string {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatalf("no randomness for the test's key: %v", err)
	}
	test, _, _ := strings.Cut(t.Name(), "/")
	material, _ := keysOfTests.LoadOrStore(test, secrets.EncodeKey(key))
	return material.(string)
}

// fleetKeysOn is the keys of the fleet whose store is records, as a node with b's file reads them: for an engine that a test builds
// by hand, and for what a peer of one has. Whoever asks first makes them.
func fleetKeysOn(t testing.TB, records fleetkeys.Records, b *config.Bootstrap) *fleetkeys.Keys {
	t.Helper()
	file, err := keysIn(b)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := fleetkeys.Open(t.Context(), fleetkeys.Config{Records: records, File: file, Node: "a-test",
		New: func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// sealsUnder is keys for an engine of which a test asks what it seals under, and no more.
type sealsUnder struct {
	fleetKeys
	ring secrets.Keyring
}

func (s sealsUnder) Sealing() keyring.Source[secrets.Keyring] { return s.ring }
