package main

import (
	"bytes"
	"encoding/base64"
	"errors"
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

// A command that opens the store unwraps the keyring once and seals under
// it, and what it sealed opens under the same key held in the file: the
// keyring has one shape whichever source holds it. Validation reaches nothing.
func TestAKeyringKeptInVaultOpensTheStoreItSeals(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	cfg := vaultBootstrap(t, dir, v)
	company := companyFile(t, dir, "company.yaml", nil)

	out, errs, err := configCmd(t, cfg, "import", company)
	if err != nil || !strings.Contains(out, "sealed under fixture") {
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
	err := run([]string{"run", "-config", cfg}, &out, &errs)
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

// withHandoff adds a handoff file to the Tier A vaultBootstrap wrote, and
// returns its path.
func withHandoff(t *testing.T, cfg string) string {
	t.Helper()
	handoff := filepath.Join(t.TempDir(), "token")
	f, err := os.OpenFile(cfg, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintf(f, "    handoff_file: %s\n", handoff); err != nil {
		t.Fatal(err)
	}
	return handoff
}

// vault-login hands the next start a token and prints none; the start takes
// it and logs in no more itself.
func TestVaultLoginHandsOneStartItsToken(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	cfg := vaultBootstrap(t, dir, v)
	handoff := withHandoff(t, cfg)

	var out, errs bytes.Buffer
	if err := run([]string{"secrets", "vault-login", "-config", cfg}, &out, &errs); err != nil {
		t.Fatalf("vault-login: %v (%s)", err, errs.String())
	}
	if !strings.Contains(out.String(), handoff) || !strings.Contains(out.String(), v.Role) {
		t.Errorf("vault-login said %q, want where it handed the token over and the role", out.String())
	}
	for _, token := range append(v.Tokens(), v.JWT) {
		if strings.Contains(out.String()+errs.String(), token) {
			t.Errorf("vault-login printed a token")
		}
	}

	company := companyFile(t, dir, "company.yaml", nil)
	if got, errText, err := configCmd(t, cfg, "import", company); err != nil || !strings.Contains(got, "sealed under fixture") {
		t.Fatalf("import with the handed-over token: %v %q (%s)", err, got, errText)
	}
	if _, err := os.Stat(handoff); !os.IsNotExist(err) {
		t.Errorf("the token outlasts the command that took it: %v", err)
	}
	if logins, decrypts, _ := v.Calls(); logins != 1 || decrypts != 1 {
		t.Errorf("Vault saw %d logins and %d decrypts, want vault-login's login and the import's decrypt", logins, decrypts)
	}
}

// A run that finds no handed-over token asks Vault nothing and exits with the
// status a pod's restart rule logs in again on, before touching the store. Its
// keyring is new to this process, which holds one it opened for its life.
func TestARunWithNoHandedOverTokenAsksForALogin(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	cfg := vaultBootstrap(t, dir, v)
	withHandoff(t, cfg)

	var out, errs bytes.Buffer
	err := run([]string{"run", "-config", cfg}, &out, &errs)
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != exitHandoffSpent || !strings.Contains(err.Error(), "vault-login") {
		t.Fatalf("a run with no handed-over token answered %v, want status %d naming vault-login", err, exitHandoffSpent)
	}
	if logins, decrypts, _ := v.Calls(); logins != 0 || decrypts != 0 {
		t.Errorf("the refused run asked Vault (%d logins, %d decrypts)", logins, decrypts)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "index.db")); !os.IsNotExist(statErr) {
		t.Errorf("the refused run reached the store: %v", statErr)
	}
}

// vault-login refuses a Tier A with no handoff file, naming the field, and
// logs in nowhere.
func TestVaultLoginNeedsAHandoffFile(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	cfg := vaultBootstrap(t, dir, v)
	var out, errs bytes.Buffer
	err := run([]string{"secrets", "vault-login", "-config", cfg}, &out, &errs)
	if err == nil || !strings.Contains(err.Error(), "secrets.vault.handoff_file") {
		t.Fatalf("vault-login without a handoff file answered %v, want a refusal naming it", err)
	}
	withHandoff(t, cfg)
	if err := run([]string{"secrets", "vault-login", "-config", cfg, "extra"}, &out, &errs); err == nil ||
		!strings.Contains(err.Error(), "no positional arguments") {
		t.Errorf("vault-login with a stray argument answered %v, want a refusal", err)
	}
	if logins, _, _ := v.Calls(); logins != 0 {
		t.Errorf("the refused vault-login logged in %d times", logins)
	}
}

// vault-check proves a keyring moved into Vault opens to the keys of the one it
// replaces, printing none; one that unwraps to another key ends with the
// verdict's own status, told apart from a check that could not run.
func TestVaultCheckProvesAWrappedKeyringBeforeItReplacesOne(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	next := vaultBootstrap(t, dir, v)
	held := bootstrapForStore(t, dir)

	var out, errs bytes.Buffer
	if err := run([]string{"secrets", "vault-check", "-config", next, "-against", held}, &out, &errs); err != nil {
		t.Fatalf("vault-check of the same keyring: %v (%s)", err, errs.String())
	}
	if !strings.Contains(out.String(), "the engine can start from it") || !strings.Contains(out.String(), v.Role) {
		t.Errorf("vault-check said %q, want the role and that the engine can start from it", out.String())
	}
	for _, secret := range append(v.Tokens(), v.JWT, base64.StdEncoding.EncodeToString(fixtureKey)) {
		if strings.Contains(out.String()+errs.String(), secret) {
			t.Errorf("vault-check printed a token or the key")
		}
	}

	other := bytes.Repeat([]byte{7}, 32)
	if err := os.WriteFile(filepath.Join(dir, "keyring", "fixture"), []byte(v.Wrap(t, other)), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"secrets", "vault-check", "-config", next, "-against", held}, &out, &errs)
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != exitKeyringDiffers || !strings.Contains(err.Error(), `"fixture"`) {
		t.Fatalf("a wrapped keyring holding another key answered %v, want status %d naming the entry", err, exitKeyringDiffers)
	}

	if err := run([]string{"secrets", "vault-check", "-config", next}, &out, &errs); err == nil ||
		!strings.Contains(err.Error(), "-against") {
		t.Errorf("vault-check without -against answered %v, want a refusal naming it", err)
	}
	if err := run([]string{"secrets", "vault-check", "-config", next, "-against", held, "extra"}, &out, &errs); err == nil ||
		!strings.Contains(err.Error(), "no positional arguments") {
		t.Errorf("vault-check with a stray argument answered %v, want a refusal", err)
	}
}

// A check that cannot log in is no verdict: it fails with the status of any
// failure, so whoever runs it tries again rather than give the keyring up.
// Its keyring is one this process never opened, which it would hold.
func TestVaultCheckThatCannotLogInGivesNoVerdict(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	v := vaultkeyringtest.New(t)
	next := vaultBootstrap(t, dir, v)
	held := bootstrapForStore(t, dir)
	v.Role = "company-a-engine-revoked"

	var out, errs bytes.Buffer
	err := run([]string{"secrets", "vault-check", "-config", next, "-against", held}, &out, &errs)
	var exit *exitError
	if err == nil || errors.As(err, &exit) || !strings.Contains(err.Error(), "company-a-engine") {
		t.Fatalf("a check whose login is refused answered %v, want a failure naming the role and no verdict", err)
	}
}
