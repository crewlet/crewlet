package engine

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
)

// A Tier A whose keyring is still wrapped in Vault reaches no record seal and
// no restore's key check: each refuses, naming secrets.vault, instead of
// running on an empty keyring.
func TestTheEngineRefusesAKeyringStillInVault(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	b.Secrets = config.Secrets{ActiveKeyID: "key-1", Vault: &config.SecretsVault{
		Address: "https://vault.example.com", AuthMount: "cell-a", Role: "engine",
		TokenFile: "/token", TransitKey: "company-a", WrappedDir: "/keyring",
	}}
	if _, err := keysIn(&b); err == nil || !strings.Contains(err.Error(), "secrets.vault") {
		t.Errorf("keysIn = %v, want a refusal naming secrets.vault", err)
	}
	m := backup.Manifest{Keys: []backup.KeyRef{{ID: "key-1"}}}
	if err := keysHeld(&b, m); err == nil || !strings.Contains(err.Error(), "secrets.vault") {
		t.Errorf("a restore's key check answered %v, want a refusal naming secrets.vault", err)
	}
}
