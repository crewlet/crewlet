package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/vaultkeyring/vaultkeyringtest"
)

// vaultBootstrap writes a Tier A naming a store in dir whose keyring is
// [fixtureKey], kept wrapped in v.
func vaultBootstrap(t *testing.T, dir string, v *vaultkeyringtest.Vault) string {
	t.Helper()
	wrapped := filepath.Join(dir, "keyring")
	if err := os.Mkdir(wrapped, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wrapped, "fixture"), []byte(v.Wrap(t, fixtureKey)), 0o600); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("node:\n  id: cli-test\nstore:\n  path: %s\n", filepath.Join(dir, "index.db")) +
		fixtureStream(dir) + fmt.Sprintf("secrets:\n  active_key_id: fixture\n  vault:\n"+
		"    address: %s\n    ca_file: %s\n    auth_mount: %s\n    role: %s\n"+
		"    token_file: %s\n    transit_key: %s\n    wrapped_dir: %s\n",
		v.URL, v.CAFile, v.Mount, v.Role, v.TokenFile(t), v.TransitKey, wrapped)
	path := filepath.Join(dir, "vault.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A command that opens the store unwraps the keyring once, and the fleet's key
// that it makes is sealed under it: what it stored opens under the same key held
// in the file, since the keyring has one shape whichever source holds it.
// Validation reaches nothing.
func TestAKeyringKeptInVaultOpensTheStoreItSeals(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	cfg := vaultBootstrap(t, dir, v)
	company := companyFile(t, dir, "company.yaml", nil)

	out, errs, err := configCmd(t, cfg, "import", company)
	if err != nil || importedUnder(out) == "" {
		t.Fatalf("import under a Vault keyring: %v %q (%s)", err, out, errs)
	}
	if logins, decrypts, unhandled := v.Calls(); logins != 1 || decrypts != 1 || len(unhandled) != 0 {
		t.Errorf("the import made %d logins, %d decrypts and %v, want one of each and nothing else",
			logins, decrypts, unhandled)
	}
	// The same node, its keyring held in the file instead.
	plain := bootstrapForStore(t, dir)
	if shown, _, err := configCmd(t, plain, "show"); err != nil || !strings.Contains(shown, "Nimbus") {
		t.Fatalf("the file-held keyring does not open what the Vault one sealed: %v %q", err, shown)
	}

	var vout, verr bytes.Buffer
	if err := run([]string{"validate", "-config", cfg, "-company", company}, &vout, &verr); err != nil {
		t.Fatalf("validate: %v (%s)", err, verr.String())
	}
	if logins, _, _ := v.Calls(); logins != 1 {
		t.Errorf("validate logged in to Vault (%d logins in all), and it must reach nothing", logins)
	}
}

// A keyring that does not open is a node that does not start: the run ends
// naming the role, before anything touches the store.
func TestARunWhoseVaultKeyringDoesNotOpenStartsNothing(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	cfg := vaultBootstrap(t, dir, v)
	v.Role = "company-a-engine-revoked"

	var out, errs bytes.Buffer
	err := run([]string{"engine", "-config", cfg}, &out, &errs)
	if err == nil || !strings.Contains(err.Error(), `"company-a-engine"`) {
		t.Fatalf("a refused login answered %v, want the run refused naming its role", err)
	}
	if strings.Contains(err.Error(), v.JWT) {
		t.Errorf("the refusal carries the service account token: %v", err)
	}
	if logins, decrypts, _ := v.Calls(); logins != 1 || decrypts != 0 {
		t.Errorf("Vault saw %d logins and %d decrypts, want the one refused login", logins, decrypts)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "index.db")); !os.IsNotExist(statErr) {
		t.Errorf("the refused run reached the store: %v", statErr)
	}
}
