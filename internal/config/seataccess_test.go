package config_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// AN INTEGRATION IS CONNECTED BY ITS OWN BLOCK, and the engine sets agents'
// access up at each connected one it can: the access pass acts on no agent of
// one that is not. SSH's certificates are signed only while it is on and has an
// authority to sign them with.
//
// Mutation: answer for every kind, or for an SSH that is off, and a case here fails.
func TestOnlyAConnectedIntegrationHasSeatAccess(t *testing.T) {
	t.Parallel()
	authority := &config.SSHProvisioning{CertificateAuthority: "${SSH_AUTHORITY}"}
	for name, tc := range map[string]struct {
		in                     config.Integrations
		kind                   string
		connected, provisioned bool
	}{
		"ssh":                   {config.Integrations{SSH: &config.SSH{Enabled: true, Provisioning: authority}}, "ssh", true, true},
		"ssh turned off":        {config.Integrations{SSH: &config.SSH{Provisioning: authority}}, "ssh", true, false},
		"ssh with no authority": {config.Integrations{SSH: &config.SSH{Enabled: true}}, "ssh", true, false},
		"no ssh":                {config.Integrations{}, "ssh", false, false},
		"an app":                {config.Integrations{Connections: map[string]config.Connection{"desk": {}}}, "desk", true, true},
		"another app":           {config.Integrations{Connections: map[string]config.Connection{"desk": {}}}, "desk_eu", false, false},
	} {
		c := &config.Company{Integrations: tc.in}
		if got := c.SeatAccessConnected(tc.kind); got != tc.connected {
			t.Errorf("%s: connected = %v, want %v", name, got, tc.connected)
		}
		if got := c.SeatAccessProvisioned(tc.kind); got != tc.provisioned {
			t.Errorf("%s: set up by the engine = %v, want %v", name, got, tc.provisioned)
		}
	}
	var none *config.Company
	if none.SeatAccessConnected("ssh") || none.SeatAccessProvisioned("ssh") {
		t.Error("a node with no company has an integration")
	}
}
