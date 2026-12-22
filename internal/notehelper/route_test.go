package main

import (
	"errors"
	"testing"
)

// AN ERROR NAMES A ROUTE, NEVER ITS ADDRESS, whose path holds the run's token: as
// it is, and as a bridge's JSON writes it.
//
// Mutation: look for the address as it is alone.
func TestAnErrorNamesARouteAndNeverItsAddress(t *testing.T) {
	t.Parallel()
	const address = "https://bridge.example.com/run/tok-1/notes"
	err := errors.New(`answered {"at":"https:\/\/bridge.example.com\/run\/tok-1\/notes"} for ` + address)
	const want = `answered {"at":"the notes route"} for the notes route`
	if got := scrubURL(err, address, "the notes route").Error(); got != want {
		t.Errorf("an error reads %q, want %q", got, want)
	}
	r := &route{url: address, name: "the notes route"}
	if got := r.scrub("polling", err).Error(); got != "polling the notes route: "+want {
		t.Errorf("a route's error reads %q", got)
	}
}
