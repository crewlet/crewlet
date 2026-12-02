package boxproto_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/boxproto"
)

// THE SERVICE'S ADDRESS CARRIES THE ENGINE'S TOKEN AND EVERY RUN'S
// CREDENTIALS, so plain http is admitted to a loopback IP or exactly localhost
// alone: a name under localhost may resolve anywhere, and a proxy takes it.
func TestABoxServiceIsReachedOverTLSOffThisHost(t *testing.T) {
	t.Parallel()
	for raw, ok := range map[string]bool{
		"https://boxes.example.com":       true,
		"https://boxes.example.com/api/":  true,
		"http://127.0.0.1:8080":           true,
		"http://[::1]:8080":               true,
		"http://localhost:8080":           true,
		"http://LOCALHOST:8080":           true,
		"http://127.1.2.3:8080":           true,
		"http://boxes.localhost:8080":     false,
		"http://a.b.localhost":            false,
		"http://boxes.example.com":        false,
		"boxes.example.com":               false,
		"ftp://boxes.example.com":         false,
		"https://boxes.example.com/?a=b":  false,
		"https://user@boxes.example.com/": false,
	} {
		if _, err := boxproto.ServiceURL(raw); (err == nil) != ok {
			t.Errorf("ServiceURL(%q) = %v, want admitted %v", raw, err, ok)
		}
	}
}

// A REFUSED ADDRESS IS NAMED WITHOUT ITS PASSWORD: the error reaches logs and a
// person's screen.
func TestARefusedServiceURLKeepsItsPasswordOut(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"http://user:hunter2@boxes.example.com", "https://user:hunter2@boxes.example.com/"} {
		_, err := boxproto.ServiceURL(raw)
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("ServiceURL(%q) = %v, want a refusal that names no password", raw, err)
		}
	}
}

// A PATH FILLS EACH WILDCARD IN ORDER, as it is and, for the wire, escaped once.
func TestAPathFillsItsWildcardsInOrder(t *testing.T) {
	t.Parallel()
	if got := boxproto.Path(boxproto.RouteJob, "b/1", "j 2"); got != "/v1/boxes/b/1/jobs/j 2" {
		t.Errorf("Path = %q", got)
	}
	if got := boxproto.EscapedPath(boxproto.RouteJob, "b/1", "j 2"); got != "/v1/boxes/b%2F1/jobs/j%202" {
		t.Errorf("EscapedPath = %q", got)
	}
}

// A SEGMENT HOLDING BRACES IS NEVER TAKEN FOR A WILDCARD: each wildcard is
// found in the route's own text, left to right. Mutation: search the filled
// path for the next brace, and the job lands inside the box id.
func TestASegmentHoldingBracesStaysItsOwn(t *testing.T) {
	t.Parallel()
	if got := boxproto.Path(boxproto.RouteJob, "a{x}", "j1"); got != "/v1/boxes/a{x}/jobs/j1" {
		t.Errorf("Path = %q", got)
	}
	if got := boxproto.EscapedPath(boxproto.RouteJob, "a{x}", "j1"); got != "/v1/boxes/a%7Bx%7D/jobs/j1" {
		t.Errorf("EscapedPath = %q", got)
	}
}
