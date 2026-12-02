package assistant

import "testing"

// THE DEPLOYMENT'S OWN HOSTS ARE ITS ADDRESSES' HOSTS, and every host an
// origin per artifact is served on: an artifact template names its host by
// the suffix after the placeholder, so any artifact's host is own and the
// parent domain, a lookalike and another site are not. Mutation: read the
// template as one host, or match the suffix without its leading label, and
// this fails.
func TestTheDeploymentsOwnHostsIncludeEveryArtifactHost(t *testing.T) {
	t.Parallel()
	own, dropped := ownHostsOf([]string{"https://crewlet.example.com", "",
		"https://{artifact}-art.files.example.net:8443", " https://Hooks.Example.org/ ",
		"crewlet.example.com", "https://{artifact}"})
	if len(dropped) != 2 || dropped[0] != "crewlet.example.com" || dropped[1] != "https://{artifact}" {
		t.Errorf("the addresses naming no host = %q, want the two set without one", dropped)
	}
	for host, want := range map[string]bool{
		"crewlet.example.com":                true,
		"hooks.example.org":                  true,
		"k3j2abcdefgh-art.files.example.net": true,
		"x-art.files.example.net":            true,
		"-art.files.example.net":             false,
		"files.example.net":                  false,
		"k3j2abcdefgh.files.example.net":     false,
		"art.files.example.net.evil.com":     false,
		"example.com":                        false,
	} {
		if got := own.has(host); got != want {
			t.Errorf("own host %q = %v, want %v", host, got, want)
		}
	}
}
