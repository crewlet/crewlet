package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// bootstrapWithKeys writes a Tier A naming a store and a keyring.
//
// The material is derived from the id rather than random, so a SECOND
// bootstrap listing the same ids in a different order still opens what the
// first one sealed.
func bootstrapWithKeys(t *testing.T, dir string, keys ...string) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "node:\n  id: cli-test\nstore:\n  path: %s\n%s",
		filepath.Join(dir, "index.db"), fixtureStream(dir))
	if len(keys) > 0 {
		fmt.Fprintf(&b, "secrets:\n  active_key_id: %s\n  keys:\n", keys[0])
		for _, id := range keys {
			material := make([]byte, 32)
			copy(material, id)
			fmt.Fprintf(&b, "    - id: %s\n      material: %q\n",
				id, base64.StdEncoding.EncodeToString(material))
		}
	}
	path := filepath.Join(dir, "config-"+strings.Join(keys, "-")+".yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write bootstrap: %v", err)
	}
	return path
}

// AN IMPORT ON A NODE THAT NEVER RAN MAKES THE FLEET'S FIRST KEY, which seals what it stores and every later import, whatever key
// the file has in use by then. A command that stores nothing makes none, and neither does one that can't open the key there is.
func TestAnImportMakesTheFirstKeyAndLaterCommandsGoByIt(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	cfg := bootstrapWithKeys(t, dir, "k1")
	if _, errs, err := configCmd(t, cfg, "revisions"); err != nil {
		t.Fatalf("revisions on a node that never ran: %v (%s)", err, errs)
	}
	if has := keysKept(t, dir); len(has) != 0 {
		t.Errorf("a command that stores nothing made %+v", has)
	}
	if _, errs, err := configCmd(t, cfg, "import", companyFile(t, dir, "company.yaml", nil)); err != nil {
		t.Fatalf("import: %v (%s)", err, errs)
	}
	has := keysKept(t, dir)
	if len(has) != 1 || has[0].Use != 0 {
		t.Fatalf("after an import the node keeps %+v, want one key that is in no use yet", has)
	}

	rotated := bootstrapWithKeys(t, dir, "k2", "k1")
	edited := companyFile(t, dir, "edited.yaml", func(doc string) string {
		return strings.Replace(doc, "name: Nimbus", "name: Nimbus Two", 1)
	})
	for _, step := range []struct{ cfg, imports string }{{cfg, ""}, {rotated, edited}} {
		if step.imports != "" {
			if _, errs, err := configCmd(t, step.cfg, "import", step.imports); err != nil {
				t.Fatalf("import with another key in use in the file: %v (%s)", err, errs)
			}
		}
		if under, seals := companySealedUnder(t, step.cfg); under != has[0].ID || seals != has[0].ID {
			t.Errorf("the company is sealed under %q and the next would be under %q, want both under the fleet's key %s",
				under, seals, has[0].ID)
		}
	}

	_, _, err := configCmd(t, bootstrapWithKeys(t, dir, "k2"), "import", companyFile(t, dir, "third.yaml", nil))
	if !errors.Is(err, fleetkeys.ErrShut) || !strings.Contains(err.Error(), "k1") {
		t.Errorf("import without the key that opens the fleet's = %v, want it refused, naming k1", err)
	}
	if now := keysKept(t, dir); len(now) != 1 || now[0].ID != has[0].ID {
		t.Errorf("the node keeps %+v now, want the one key alone", now)
	}
}

// keysKept is what the node whose store is in dir keeps of the fleet's keys.
func keysKept(t *testing.T, dir string) []coord.FleetKey {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(dir, "index.db"), store.Options{})
	defer func() { _ = db.Close() }()
	has, err := fleetkeys.NewCopy(db).FleetKeys(t.Context())
	if err != nil {
		t.Fatalf("read the node's keys: %v", err)
	}
	return has
}

// plantPlaintextRevision stores the fixture company's settings as an UNSEALED
// revision this node boots on, directly in the store that cfg names in dir.
//
// No command writes one — every node holds a keyring and every write path
// seals — so a plaintext revision is one something else wrote into the store,
// and a test reaches that state the same way: by a write that did not seal.
func plantPlaintextRevision(t *testing.T, dir, cfg string) string {
	t.Helper()
	company, err := config.LoadCompany(t.Context(), companyFile(t, dir, "company.yaml", nil), nil, nil)
	if err != nil {
		t.Fatalf("load the fixture company: %v", err)
	}
	document, err := json.Marshal(company)
	if err != nil {
		t.Fatalf("encode the fixture company: %v", err)
	}
	return plantPlaintext(t, cfg, document)
}

// plantPlaintext stores document UNSEALED as the revision that the node of cfg
// boots on — an offline offer built on nothing — and returns its id. See
// [plantPlaintextRevision] for why a test has to plant one. The node keeps a key
// of the fleet's, as every one that ever stored a revision does.
func plantPlaintext(t *testing.T, cfg string, document []byte) string {
	t.Helper()
	if secrets.Sealed(document) {
		t.Fatal("the planted revision is sealed, so no case using it is about plaintext")
	}
	cs, closeStore, err := openConfigStore(t.Context(), cfg, "")
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer closeStore()
	if _, err = cs.seal(t.Context(), document); err != nil {
		t.Fatalf("have the node make its key: %v", err)
	}
	id, err := cs.configs.Offer(t.Context(), store.Offer{}, store.Revision{
		Source: "file", CreatedBy: "not-a-node", CreatedByKind: iam.ActorSystem,
		Summary: "written without a seal", Payload: document,
	})
	if err != nil {
		t.Fatalf("plant the plaintext revision: %v", err)
	}
	return id
}

// A PLAINTEXT REVISION IS REFUSED BY WHOEVER READS IT, and the refusal names
// the import that brings its document back sealed: nothing vouches for who wrote
// a plaintext payload.
//
// AND THE IMPORT IT NAMES WORKS. The import opened the company it knows to ask
// whether the file already matched it, and met the same refusal — naming
// itself — so the remedy every reader gave was a loop. The document imported
// here is byte for byte the planted one, so an import that compared against
// the plaintext rather than replacing it would write nothing either.
func TestAPlaintextRevisionIsRefusedNamingTheImport(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	keyed := bootstrapWithKeys(t, dir, "k1")
	plantPlaintextRevision(t, dir, keyed)

	_, _, err := configCmd(t, keyed, "show")
	if !errors.Is(err, secrets.ErrUnsealedWithKey) {
		t.Fatalf("show of a plaintext revision = %v, want ErrUnsealedWithKey", err)
	}
	if !strings.Contains(err.Error(), "crewlet config import") {
		t.Errorf("the refusal does not name the command that fixes it: %v", err)
	}

	if _, errs, err := configCmd(t, keyed, "import",
		companyFile(t, dir, "company.yaml", nil)); err != nil {
		t.Fatalf("the import every refusal names was refused: %v (%s)", err, errs)
	}
	if under, seals := companySealedUnder(t, keyed); under == "" || under != seals {
		t.Errorf("the imported revision is sealed under %q, want the fleet's key %s", under, seals)
	}
	if _, errs, err := configCmd(t, keyed, "show"); err != nil {
		t.Errorf("show after the import: %v (%s)", err, errs)
	}
}

// A CONFIG SEALED IN A FORM THIS BUILD DOES NOT READ IS NEVER REPLACED, by an
// import or anything else, and no command calls it unsealed.
//
// A newer build's seal (a successor's `enc:v2:`) is wrapped as this build's is,
// and commands took a seal they could not parse for none at all: the import,
// which replaces an unsealed revision reading nothing from it, replaced the
// newer build's document. Each now refuses it, naming the build that sealed it,
// and nothing is stored.
//
// Mutation: answer a seal secrets cannot parse as ErrUnsealedWithKey, and the
// import replaces it.
func TestAConfigSealedInAFormThisBuildDoesNotReadIsNeverReplaced(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	keyed := bootstrapWithKeys(t, dir, "k1")
	newer := plantPlaintext(t, keyed,
		[]byte(`{"__encrypted__":"enc:v2:k2:QUJDREVGR0hJSktMTU5PUA=="}`))

	for _, args := range [][]string{
		{"show"}, {"import", companyFile(t, dir, "company.yaml", nil)},
	} {
		_, _, err := configCmd(t, keyed, args...)
		if !errors.Is(err, secrets.ErrUnknownEnvelope) ||
			errors.Is(err, secrets.ErrUnsealedWithKey) {
			t.Errorf("%s over a newer build's seal = %v, want it refused as a seal "+
				"this build does not read, never as an unsealed revision", args[0], err)
			continue
		}
		for _, says := range []string{newer, "newer build", "run the build that sealed it"} {
			if !strings.Contains(err.Error(), says) {
				t.Errorf("%s: the refusal does not say %q: %v", args[0], says, err)
			}
		}
	}
	if got := bootRevisionID(t, keyed); got != newer {
		t.Errorf("this node boots on %s, want the newer build's %s untouched", got, newer)
	}
}

// WITHOUT A KEYRING EVERY CONFIG COMMAND SAYS HOW TO GET ONE, rather than
// failing on a nil cipher somewhere further in — `import` included, which
// used to store a plaintext revision on a node with no keyring and is now
// refused like the rest, because every node holds one.
func TestEveryConfigCommandWithoutAKeyringNamesTheRemedy(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	plain := bootstrapWithKeys(t, dir)
	for _, args := range [][]string{
		{"import", companyFile(t, dir, "company.yaml", nil)}, {"show"},
	} {
		_, _, err := configCmd(t, plain, args...)
		if err == nil {
			t.Fatalf("%s ran with no keyring", args[0])
		}
		for _, says := range []string{"secrets.keys", "keygen"} {
			if !strings.Contains(err.Error(), says) {
				t.Errorf("%s: the refusal does not say %q: %v", args[0], says, err)
			}
		}
	}
	if _, statErr := os.Stat(filepath.Join(dir, "index.db")); statErr == nil {
		t.Error("a command refused for its keyring still created the store")
	}
}

// companySealedUnder is the key that the company this node knows is sealed under, through the commands' own resolution of it
// ([revisionOrKnown]), and the one that they seal with.
func companySealedUnder(t *testing.T, cfg string) (under, seals string) {
	t.Helper()
	cs, closeStore, err := openConfigStore(t.Context(), cfg, "")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer closeStore()
	rev, err := revisionOrKnown(t.Context(), cs, "")
	if err != nil {
		t.Fatalf("the company this node knows: %v", err)
	}
	under, _ = secrets.EnvelopeKeyIDOf(rev.Payload)
	return under, cs.cipher.ActiveKeyID()
}
