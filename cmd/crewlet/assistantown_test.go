package main

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// THE ENGINE'S OWN ADDRESSES REACH ASK CREWLET WHOLE: the person's, the public
// listener's and the artifact origin's template, so browser_open opens none
// of them. Mutation: leave one out of the wiring, and this fails.
func TestAskCrewletIsGivenEveryAddressTheEngineIsReachedAt(t *testing.T) {
	t.Parallel()
	api := config.API{ExternalURL: "https://crewlet.example.com/",
		Public:    config.APIPublic{Port: 8443, ExternalURL: "https://hooks.example.org"},
		Artifacts: config.APIArtifacts{Port: 8444, ExternalURL: "https://{artifact}.art.example.net"}}
	got := assistantOwnURLs(api)
	for _, want := range []string{"https://crewlet.example.com", "https://hooks.example.org",
		"https://{artifact}.art.example.net"} {
		if !slices.Contains(got, want) {
			t.Errorf("Ask Crewlet's own addresses = %q, want %q among them", got, want)
		}
	}
}
