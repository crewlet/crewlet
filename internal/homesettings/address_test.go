package homesettings_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/homesettings"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// THE ADDRESS A RUN IS GIVEN HAS THE FORM A RUN'S IS KNOWN BY: the bridge's own route and a token as the engine signs one.
//
// Mutations, each red: know another route, or another beginning of the token.
func TestTheAddressOfARunsBridgeHasItsForm(t *testing.T) {
	signer, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: "crewlet.mcp.v1", Lifelong: true, Material: runtoken.OneKey("k1", "a fleet's key")})
	if err != nil {
		t.Fatal(err)
	}
	token, err := signer.MintLifelong("run-1")
	if err != nil {
		t.Fatal(err)
	}
	run, _ := homesettings.For("codex", "/home/box")
	now := "model = \"mine\"\n[mcp_servers.crewlet]\nurl = \"http://10.0.0.7:8000" + mcpbridge.PathPrefix + token + "\"\n"
	left, err := run.Leave(homesettings.Text{Bytes: []byte(now), Exists: true}, homesettings.Text{}, nil)
	if err != nil || string(left.Bytes) != "model = \"mine\"\n" {
		t.Errorf("it left %q, %v, want the person's own alone", left.Bytes, err)
	}
}
