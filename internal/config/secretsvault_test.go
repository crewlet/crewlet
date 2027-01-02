package config

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/vaultkeyring/vaultkeyringtest"
)

// vaultKeyring is a secrets block kept in v, its entries written to a
// directory as a mounted Secret holds them.
func vaultKeyring(t *testing.T, v *vaultkeyringtest.Vault, active string, keys map[string][]byte) Secrets {
	t.Helper()
	dir := t.TempDir()
	for id, key := range keys {
		if err := os.WriteFile(filepath.Join(dir, id), []byte(v.Wrap(t, key)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Secrets{ActiveKeyID: active, Vault: &SecretsVault{
		Address: v.URL, CAFile: v.CAFile, AuthMount: v.Mount, Role: v.Role, TokenFile: v.TokenFile(t),
		TransitKey: v.TransitKey, WrappedDir: dir,
	}}
}

// A node may hold its keyring wrapped in Vault in place of keys: Tier A
// validates with no key material in it.
func TestATierAWithAVaultKeyringValidatesWithoutKeys(t *testing.T) {
	t.Parallel()
	b := serving()
	b.Secrets = Secrets{ActiveKeyID: "key-1", Vault: &SecretsVault{
		Address: "https://vault.example.com:8200", AuthMount: "kubernetes", Role: "crewlet-engine",
		TokenFile: "/var/run/secrets/vault/token", TransitKey: "crewlet", WrappedDir: "/etc/crewlet/keyring",
	}}
	if err := b.Validate(); err != nil {
		t.Fatalf("a Tier A whose keyring is in Vault is refused: %v", err)
	}
	if b.Secrets.Vault.TransitMountOrDefault() != "transit" {
		t.Errorf("an unset transit_mount is %q, want Vault's default", b.Secrets.Vault.TransitMountOrDefault())
	}
}

// Each refusal names the field to change.
func TestAVaultKeyringIsRefusedWhereItCannotOpen(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, want string
		edit       func(*Secrets)
	}{
		{"keys beside vault", "secrets.vault", func(s *Secrets) {
			s.Keys = []SecretKey{{ID: "key-1", Material: base64.StdEncoding.EncodeToString(make([]byte, 32))}}
		}},
		{"no active key", "secrets.active_key_id", func(s *Secrets) { s.ActiveKeyID = "" }},
		{"plain http off loopback", "secrets.vault.address", func(s *Secrets) { s.Vault.Address = "http://vault.example.com:8200" }},
		{"credentials in the address", "secrets.vault.address", func(s *Secrets) { s.Vault.Address = "https://u:p@vault.example.com" }},
		{"auth/ in the mount", "secrets.vault.auth_mount", func(s *Secrets) { s.Vault.AuthMount = "auth/kubernetes" }},
		{"a mount that climbs", "secrets.vault.auth_mount", func(s *Secrets) { s.Vault.AuthMount = "cell-a/../sys" }},
		{"a dot-dot transit key", "secrets.vault.transit_key", func(s *Secrets) { s.Vault.TransitKey = ".." }},
		{"no role", "secrets.vault.role", func(s *Secrets) { s.Vault.Role = "" }},
		{"no token file", "secrets.vault.token_file", func(s *Secrets) { s.Vault.TokenFile = "" }},
		{"a key name with a slash", "secrets.vault.transit_key", func(s *Secrets) { s.Vault.TransitKey = "a/b" }},
		{"no wrapped entries", "secrets.vault.wrapped_dir", func(s *Secrets) { s.Vault.WrappedDir = "" }},
		{"a role past the bound", "secrets.vault.role", func(s *Secrets) {
			s.Vault.Role = strings.Repeat("r", MaxVaultNameBytes+1)
		}},
		{"a transit key past the bound", "secrets.vault.transit_key", func(s *Secrets) {
			s.Vault.TransitKey = strings.Repeat("k", MaxVaultNameBytes+1)
		}},
	} {
		b := serving()
		b.Secrets = Secrets{ActiveKeyID: "key-1", Vault: &SecretsVault{
			Address: "http://127.0.0.1:8200", AuthMount: "cell-a", Role: "engine",
			TokenFile: "/token", TransitKey: "company-a", WrappedDir: "/keyring",
		}}
		c.edit(&b.Secrets)
		err := b.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: answered %v, want a refusal naming %s", c.name, err, c.want)
		}
	}
}

// Unwrapped, the keyring has the shape a file-held one has, so everything
// downstream reads it as today, and the engine's own validation of the loaded
// Tier A still passes. A second call asks Vault nothing.
func TestUnwrapLeavesTheKeyringInTodaysShape(t *testing.T) {
	t.Parallel()
	v := vaultkeyringtest.New(t)
	one, two := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	b := serving()
	b.Secrets = vaultKeyring(t, v, "key-2", map[string][]byte{"key-1": one, "key-2": two})
	vaultSource := new(*b.Secrets.Vault)
	if !b.Secrets.FromVault() {
		t.Error("keys that are still in Vault aren't said to be kept there")
	}

	if err := b.Secrets.OpenFromVault(t.Context()); err != nil {
		t.Fatalf("unwrap: %v", err)
	}
	if b.Secrets.Vault != nil {
		t.Error("the Vault source is still set once its keys are held")
	}
	// Once they are opened too: no file may hold them.
	if written := new(serving()).Secrets; !b.Secrets.FromVault() || written.FromVault() {
		t.Errorf("kept in Vault: %v once they are opened, and %v of a file's own", b.Secrets.FromVault(), written.FromVault())
	}
	ring, err := b.Secrets.Keyring()
	if err != nil {
		t.Fatalf("the unwrapped keyring does not decode: %v", err)
	}
	if ring.ActiveID != "key-2" || !bytes.Equal(ring.Keys["key-1"], one) || !bytes.Equal(ring.Keys["key-2"], two) {
		t.Errorf("unwrapped %v active %s, want both keys and key-2 active", ring.Keys, ring.ActiveID)
	}
	if err := b.Validate(); err != nil {
		t.Errorf("the loaded Tier A no longer validates once unwrapped: %v", err)
	}
	// Tier A loaded again in this process, as `crewlet run` reads its store
	// before the engine starts: the same keyring, and no second login.
	again := Secrets{ActiveKeyID: "key-2", Vault: &SecretsVault{}}
	*again.Vault = *vaultSource
	if err := again.OpenFromVault(t.Context()); err != nil {
		t.Fatalf("a second load: %v", err)
	}
	if !slices.Equal(again.Keys, b.Secrets.Keys) {
		t.Errorf("a second load opened %v, want %v", again.Keys, b.Secrets.Keys)
	}
	if logins, decrypts, _ := v.Calls(); logins != 1 || decrypts != 2 {
		t.Errorf("Vault saw %d logins and %d decrypts, want one login and one decrypt per entry", logins, decrypts)
	}
}

// A keyring that does not open leaves no keyring: every reader refuses, as a
// node with none is refused, and no error carries key material.
func TestUnwrapFailsClosed(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{3}, 32)
	short := bytes.Repeat([]byte{4}, 16)
	for _, c := range []struct {
		name, want string
		logins     int
		edit       func(*Secrets)
		keys       map[string][]byte
	}{
		{"the role is refused", "company-a-engine", 1, func(s *Secrets) { s.Vault.TokenFile = writeFile(t, "another.jwt") },
			map[string][]byte{"key-1": key}},
		{"the active key is not wrapped", "secrets.active_key_id", 0, func(s *Secrets) { s.ActiveKeyID = "key-9" },
			map[string][]byte{"key-1": key}},
		{"an entry is not a 32-byte key", `entry "key-1"`, 1, func(*Secrets) {},
			map[string][]byte{"key-1": short}},
	} {
		v := vaultkeyringtest.New(t)
		s := vaultKeyring(t, v, "key-1", c.keys)
		c.edit(&s)
		err := s.OpenFromVault(t.Context())
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: answered %v, want a refusal naming %s", c.name, err, c.want)
			continue
		}
		for _, k := range [][]byte{key, short} {
			if strings.Contains(err.Error(), base64.StdEncoding.EncodeToString(k)) {
				t.Errorf("%s: the refusal carries key material: %v", c.name, err)
			}
		}
		if len(s.Keys) != 0 || s.Vault == nil {
			t.Errorf("%s: a failed unwrap left keys %d and the Vault source %v; want none and the source as it was",
				c.name, len(s.Keys), s.Vault)
		}
		refusesEveryRead(t, c.name, &s)
		if logins, _, _ := v.Calls(); logins != c.logins {
			t.Errorf("%s: Vault saw %d logins, want %d", c.name, logins, c.logins)
		}
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// refusesEveryRead holds each reader of the keyring's material to refusing
// one still wrapped in Vault.
func refusesEveryRead(t *testing.T, name string, s *Secrets) {
	t.Helper()
	if _, err := s.Keyring(); err == nil {
		t.Errorf("%s: Keyring decodes a keyring still in Vault", name)
	}
	if m, err := s.BrokerMaterial(); err == nil {
		t.Errorf("%s: BrokerMaterial answers %d keys of a keyring still in Vault", name, len(m.Keys))
	}
}

// A caller that never unwrapped is refused by every reader, naming
// secrets.vault, rather than handed an empty keyring.
func TestEveryReaderRefusesAKeyringStillInVault(t *testing.T) {
	t.Parallel()
	s := Secrets{ActiveKeyID: "key-1", Vault: &SecretsVault{
		Address: "https://vault.example.com", AuthMount: "cell-a", Role: "engine",
		TokenFile: "/token", TransitKey: "company-a", WrappedDir: "/keyring",
	}}
	refusesEveryRead(t, "never unwrapped", &s)
	if _, err := s.BrokerMaterial(); err == nil || !strings.Contains(err.Error(), "secrets.vault") {
		t.Errorf("the refusal does not name secrets.vault: %v", err)
	}
}
